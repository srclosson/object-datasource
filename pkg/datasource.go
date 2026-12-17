package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/instancemgmt"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
	"github.com/srclosson/object-datasource/semantic"
)

var (
	_ backend.QueryDataHandler      = (*Datasource)(nil)
	_ backend.CheckHealthHandler    = (*Datasource)(nil)
	_ instancemgmt.InstanceDisposer = (*Datasource)(nil)
)

// Datasource resolves queries that reference query links, and runs each link's query against
// its target datasource through Grafana's API
type Datasource struct {
	settings *models.Settings
	grafana  grafanaAPI
	lookups  lookupCache
	cache    *queryCache
	usage    *usageEmitter
}

// NewDatasource creates a datasource instance. Grafana creates a new one whenever the
// datasource's settings change.
func NewDatasource(_ context.Context, s backend.DataSourceInstanceSettings) (instancemgmt.Instance, error) {
	settings, err := models.LoadSettings(s)
	if err != nil {
		return nil, err
	}
	return &Datasource{
		settings: settings,
		grafana:  grafanaAPI{client: newHTTPClient(), settings: settings},
		cache:    &queryCache{store: newStore(settings.Cache)},
		usage:    newUsageEmitter(settings.UsageEventsLokiPush),
	}, nil
}

// Dispose is called before a new instance replaces this one
func (d *Datasource) Dispose() {
	_ = d.cache.store.Close()
}

// QueryData runs each query's link concurrently and returns the responses by RefID
func (d *Datasource) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	response := backend.NewQueryDataResponse()
	// Alert rules always get fresh data, and the target datasource is told the query is from one
	fromAlert := req.Headers[backend.FromAlertHeaderName] != ""
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, q := range req.Queries {
		wg.Add(1)
		go func(q backend.DataQuery) {
			defer wg.Done()
			res := d.query(ctx, req.PluginContext.OrgID, q, fromAlert)
			mu.Lock()
			response.Responses[q.RefID] = res
			mu.Unlock()
		}(q)
	}
	wg.Wait()
	return response, nil
}

func (d *Datasource) query(ctx context.Context, orgID int64, q backend.DataQuery, fromAlert bool) backend.DataResponse {
	var oq models.ObjectQuery
	if err := json.Unmarshal(q.JSON, &oq); err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, fmt.Sprintf("can't read the query: %v", err))
	}
	res := d.run(ctx, orgID, oq, q, fromAlert)
	appendNotices(res.Frames, semconvNotices(semantic.Pinned(), oq))
	return res
}

// run answers one parsed query: a verb, or a query link.
func (d *Datasource) run(ctx context.Context, orgID int64, oq models.ObjectQuery, q backend.DataQuery, fromAlert bool) backend.DataResponse {
	if oq.Verb != "" {
		return d.verbQuery(ctx, orgID, oq, q, fromAlert)
	}
	if oq.LinkID == "" && oq.Name == "" {
		return backend.ErrDataResponse(backend.StatusBadRequest, "no query link selected")
	}
	link, ok := d.settings.FindLink(oq.LinkID, oq.Name)
	if !ok {
		return backend.ErrDataResponse(backend.StatusBadRequest,
			fmt.Sprintf("query link %q no longer exists in the datasource settings", oq.Name))
	}
	model, err := innerQuery(link, q)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	// Marker contract v2: provisioning files expand every ${...} at pod
	// start, so generator-written ops carry the literal token @@FILTERS@@
	// (kept verbatim by provisioning); authored links may still use the
	// ${__filters:raw} variable. Both resolve to the compiled fragment under
	// the same loud rules; a compilable dialect given filters with neither
	// marker is rejected.
	// Jaeger is not a marker dialect: its filters merge into the search
	// query's own fields (below, after interpolation).
	isJaeger := link.Datasource().Type == "jaeger"
	fragment, err := compileFilters(link.Datasource().Type, oq.Filters, d.settings.StatusMapping)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	varMarker := requireFiltersMarker(model) == nil
	tokMarker := tokenMarker(model)
	if isJaeger {
		fragment = ""
	} else if len(oq.Filters) > 0 && !canCompileFilters(link.Datasource().Type) {
		fragment = "" // filters have no dialect here; the log below says so
		backend.Logger.Debug("Filters ignored: this target datasource type has no canonical-filter dialect yet",
			"link", link.Name, "datasourceType", link.Datasource().Type)
	} else if len(oq.Filters) > 0 && !varMarker && tokMarker == "" {
		return backend.ErrDataResponse(backend.StatusBadRequest,
			"the query carries canonical filters but the link's query has no @@FILTERS@@ or ${__filters:raw} marker to inject them into")
	}
	// Variable-marker path: ride interpolation, also sanitizing a marker that
	// would otherwise reach the target unresolved.
	vars := oq.Variables
	if varMarker {
		// Filters ride interpolation when present; otherwise the marker
		// resolves to "" so it never reaches the target unresolved.
		vars = mergeVars(vars, map[string]models.VarValue{"__filters": {fragment}})
	}
	interpolate(model, vars, link.Datasource().Type)
	if tokMarker != "" {
		replaceToken(model, tokMarker, fragment)
	}
	var jaegerNotApplied []models.Filter
	if isJaeger && len(oq.Filters) > 0 {
		jaegerNotApplied, err = applyJaegerFilters(model, oq.Filters)
		if err != nil {
			return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
		}
	}
	md := d.settings.MetadataFor(link)
	started := time.Now()
	res, err := d.cache.query(ctx, orgID, model, q.TimeRange, d.settings.CacheTTL(md), fromAlert,
		func(tr backend.TimeRange) (backend.DataResponse, error) {
			return d.grafana.query(ctx, orgID, model, tr, fromAlert)
		})
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
	}
	if d.settings.UsageEvents {
		// Usage telemetry: one structured line per operation run. The link's
		// tree path carries the service identity (folder + op), and
		// drilldowns and agents all go through this chokepoint, so usage can
		// be analyzed across every app that queries through the datasource.
		ev := map[string]any{
			"event":         "operation_run",
			"org_id":        orgID,
			"link":          link.Name,
			"target_type":   link.Datasource().Type,
			"range_from_ms": q.TimeRange.From.UnixMilli(),
			"range_to_ms":   q.TimeRange.To.UnixMilli(),
			"range_ms":      q.TimeRange.To.Sub(q.TimeRange.From).Milliseconds(),
			"latency_ms":    time.Since(started).Milliseconds(),
			"filtered":      len(oq.Filters) > 0,
			"from_alert":    fromAlert,
		}
		d.recordUsage(ev)
	}
	for _, f := range res.Frames {
		f.RefID = q.RefID
	}
	tables, errs := d.labelTables(ctx, orgID, md.LabelLookups, oq.Variables, q.TimeRange)
	decorate(res.Frames, link.Name, md, tables, errs)
	if len(jaegerNotApplied) > 0 {
		for _, f := range res.Frames {
			if f != nil {
				f.AppendNotices(data.Notice{Severity: data.NoticeSeverityInfo, Text: jaegerNotice(jaegerNotApplied)})
			}
		}
	}
	return res
}

// verbQuery answers one canonical question: the verb layer (docs/verbs-layer.md)
// synthesizes the target dialect's whole query, runs it through Grafana's API
// exactly like a link's query (same cache, same service account), and stamps
// the result's data type (which OTel signal, which visualization) on every frame.
func (d *Datasource) verbQuery(ctx context.Context, orgID int64, oq models.ObjectQuery, q backend.DataQuery, fromAlert bool) backend.DataResponse {
	if oq.Target.UID == "" {
		return backend.ErrDataResponse(backend.StatusBadRequest, "a verb query needs a target datasource")
	}
	if oq.Verb == "profile" || oq.Verb == "profileTypes" {
		return d.profileQuery(ctx, orgID, oq, q, fromAlert)
	}
	model, sig, md, err := synthesizeVerb(oq, q, d.settings.StatusMapping)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	started := time.Now()
	res, err := d.cache.query(ctx, orgID, model, q.TimeRange, d.settings.CacheTTL(models.Metadata{}), fromAlert,
		func(tr backend.TimeRange) (backend.DataResponse, error) {
			return d.grafana.query(ctx, orgID, model, tr, fromAlert)
		})
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
	}
	if d.settings.UsageEvents {
		ev := map[string]any{
			"event":       "verb_run",
			"org_id":      orgID,
			"verb":        oq.Verb,
			"params":      fmt.Sprintf("%v", oq.Params),
			"signal":      fmt.Sprintf("%v", sig.Signals),
			"target_type": oq.Target.Type,
			"latency_ms":  time.Since(started).Milliseconds(),
			"from_alert":  fromAlert,
		}
		d.recordUsage(ev)
	}
	for i, f := range res.Frames {
		f.RefID = q.RefID
		typed := *f
		typed.Meta = &data.FrameMeta{
			Type:                   sig.GrafanaType,
			PreferredVisualization: sig.Vis,
			Custom: map[string]any{
				"otel_signal":  strings.Join(sig.Signals, ","),
				"derived_from": strings.Join(sig.DerivedFrom, ","),
				"verb":         oq.Verb,
			},
		}
		decorate(data.Frames{&typed}, oq.Verb+"() "+oq.Target.UID, md, nil, nil)
		res.Frames[i] = &typed
	}
	return res
}

// recordUsage writes one usage event: the structured log line and the pushed
// event carry the same map, so they can't disagree.
func (d *Datasource) recordUsage(ev map[string]any) {
	keys := make([]string, 0, len(ev))
	for k := range ev {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	kv := make([]any, 0, 2*len(keys))
	for _, k := range keys {
		kv = append(kv, k, ev[k])
	}
	backend.Logger.Info("usage event", kv...)
	d.usage.emit(ev)
}

// innerQuery is the link's query as the target datasource expects it, with the fields
// Grafana's query API owns taken from the outer query
func innerQuery(link models.QueryLink, q backend.DataQuery) (map[string]any, error) {
	model := map[string]any{}
	if len(link.Query) > 0 {
		if err := json.Unmarshal(link.Query, &model); err != nil {
			return nil, fmt.Errorf("can't read query link %q: %w", link.Name, err)
		}
	}
	ds := link.Datasource()
	if ds.UID == "" {
		return nil, fmt.Errorf("query link %q has no datasource", link.Name)
	}
	model["datasource"] = ds
	// The same for every panel, so panels running the same link share cache entries; the
	// frames get the panel's own refId afterwards
	model["refId"] = "A"
	model["intervalMs"] = q.Interval.Milliseconds()
	model["maxDataPoints"] = q.MaxDataPoints
	return model, nil
}

// CheckHealth checks that the plugin can authenticate to Grafana's API and read the
// datasource each query link targets
func (d *Datasource) CheckHealth(ctx context.Context, req *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	orgID := req.PluginContext.OrgID
	fail := func(msg string) (*backend.CheckHealthResult, error) {
		return &backend.CheckHealthResult{Status: backend.HealthStatusError, Message: msg}, nil
	}

	status, raw, err := d.grafana.do(ctx, orgID, http.MethodGet, "/api/datasources", nil)
	if err != nil {
		return fail(err.Error())
	}
	if status != http.StatusOK {
		return fail(apiError(status, raw).Error())
	}

	// Every datasource the links and label lookups query, with what to call it in a message
	type target struct {
		what string
		ds   models.DataSourceRef
	}
	var targets []target
	for _, link := range d.settings.QueryLinks {
		targets = append(targets, target{fmt.Sprintf("query link %q", link.Name), link.Datasource()})
		for i, l := range link.Metadata.LabelLookups {
			targets = append(targets, target{fmt.Sprintf("label lookup %d of %q", i+1, link.Name), l.Datasource()})
		}
	}
	for path, md := range d.settings.Folders {
		for i, l := range md.LabelLookups {
			targets = append(targets, target{fmt.Sprintf("label lookup %d of folder %q", i+1, path), l.Datasource()})
		}
	}

	for _, t := range targets {
		if t.ds.UID == "" {
			return fail(t.what + " has no datasource")
		}
		status, raw, err := d.grafana.do(ctx, orgID, http.MethodGet, "/api/datasources/uid/"+url.PathEscape(t.ds.UID), nil)
		if err != nil {
			return fail(err.Error())
		}
		if status == http.StatusNotFound {
			return fail(fmt.Sprintf("%s targets a datasource that doesn't exist (uid %s)", t.what, t.ds.UID))
		}
		if status != http.StatusOK {
			return fail(fmt.Sprintf("%s: %v", t.what, apiError(status, raw)))
		}
	}

	cache := "query cache off"
	if ttl := d.settings.CacheTTL(models.Metadata{}); ttl > 0 {
		if err := d.cache.store.Ping(ctx); err != nil {
			return fail(fmt.Sprintf("query cache (%s): %v", d.cache.store.Describe(), err))
		}
		cache = fmt.Sprintf("query cache %s, %s by default", d.cache.store.Describe(), ttl)
	}
	return &backend.CheckHealthResult{
		Status: backend.HealthStatusOk,
		Message: fmt.Sprintf("Connected to Grafana's API; %d query link(s) can reach their datasources; %s",
			len(d.settings.QueryLinks), cache),
	}, nil
}
