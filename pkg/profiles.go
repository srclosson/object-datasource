package main

import (
	"context"
	"encoding/json"
	"fmt"

	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
)

// Profile verbs (docs/verbs-layer.md): profileTypes and profile read the
// Grafana Pyroscope datasource. Canonical names in, canonical names out.

// pyroscopeLabels maps canonical keys to Pyroscope labels; other keys can't
// select profiles and are reported back as ignored, never dropped silently.
var pyroscopeLabels = map[string]string{
	"service.name":       "service_name",
	"k8s.namespace.name": "namespace",
	"span.name":          "span_name",
}

// profileSelector compiles canonical filters into a Pyroscope label
// selector, service_name first. A label other than service_name compiles
// only when the service's profiles carry it (present); otherwise, like a key
// with no Pyroscope label, it comes back among the keys not applied.
func profileSelector(filters []models.Filter, present map[string]bool) (string, []string, error) {
	var svc string
	parts := []string{}
	ignored := []string{}
	for _, f := range filters {
		label, ok := pyroscopeLabels[f.Key]
		switch f.Op {
		case "=", "!=", "=~", "!~":
		default:
			ok = false
		}
		if !ok || (label != "service_name" && !present[label]) {
			ignored = append(ignored, f.Key)
			continue
		}
		m := label + f.Op + `"` + escapeLiteral(f.Value) + `"`
		if f.Key == "service.name" && f.Op == "=" && svc == "" {
			svc = m
			continue
		}
		parts = append(parts, m)
	}
	if svc == "" {
		return "", nil, fmt.Errorf("profile verbs need a service.name = <service> filter")
	}
	return "{" + strings.Join(append([]string{svc}, parts...), ",") + "}", ignored, nil
}

// profileTypesFrame lists the canonical types behind the available ids,
// in display order, each once.
func profileTypesFrame(available []string) *data.Frame {
	have := map[string]bool{}
	for _, id := range available {
		if c, ok := canonicalProfileType(id); ok {
			have[c] = true
		}
	}
	types, labels := []string{}, []string{}
	for _, c := range profileTypeOrder {
		if have[c] {
			types = append(types, c)
			labels = append(labels, profileTypeLabel(c))
		}
	}
	return data.NewFrame("profileTypes", data.NewField("type", nil, types), data.NewField("label", nil, labels))
}

// labelValues asks the Pyroscope datasource for one label's values among
// the series the selector matches in the range.
func (d *Datasource) labelValues(ctx context.Context, orgID int64, target models.DataSourceRef, label, selector string, tr backend.TimeRange) ([]string, error) {
	q := url.Values{}
	q.Set("label", label)
	q.Set("query", selector)
	q.Set("start", strconv.FormatInt(tr.From.UnixMilli(), 10))
	q.Set("end", strconv.FormatInt(tr.To.UnixMilli(), 10))
	raw, err := d.grafana.resource(ctx, orgID, target.UID, "labelValues", q)
	if err != nil {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		var wrapped struct {
			Names []string `json:"names"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			return nil, fmt.Errorf("can't read the %s values Pyroscope returned: %w", label, err)
		}
		ids = wrapped.Names
	}
	return ids, nil
}

// profileTypeIDFor resolves the profile verb's canonical type param to
// the available Pyroscope id.
func profileTypeIDFor(oq models.ObjectQuery, available []string) (string, error) {
	canonical, err := param1(oq, "type")
	if err != nil {
		return "", err
	}
	id, ok := pickProfileTypeID(canonical, available)
	if !ok {
		return "", fmt.Errorf("this service has no %q profile in the window", canonical)
	}
	return id, nil
}

// profileModel is the Pyroscope datasource query for one profile: its
// flame graph and its series over the window ("both"). Span ids, when
// given, narrow it to those spans' samples (span profiles).
func profileModel(oq models.ObjectQuery, q backend.DataQuery, typeID, selector string) map[string]any {
	m := map[string]any{
		"datasource":    oq.Target,
		"refId":         "A",
		"queryType":     "both",
		"profileTypeId": typeID,
		"labelSelector": selector,
		"groupBy":       []string{},
		"maxNodes":      16384,
		"intervalMs":    q.Interval.Milliseconds(),
		"maxDataPoints": q.MaxDataPoints,
	}
	if spans := oq.Params["spans"]; len(spans) > 0 {
		m["spanSelector"] = []string(spans)
	}
	return m
}

// profileQuery answers the profile verbs.
func (d *Datasource) profileQuery(ctx context.Context, orgID int64, oq models.ObjectQuery, q backend.DataQuery, fromAlert bool) backend.DataResponse {
	if !pyroscopeDialects[oq.Target.Type] {
		return backend.ErrDataResponse(backend.StatusBadRequest,
			fmt.Sprintf("%s reads Pyroscope; datasource type %q has no profile recipe", oq.Verb, oq.Target.Type))
	}
	service, _, err := profileSelector(oq.Filters, nil)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	// Which optional labels this service's profiles carry: namespace only
	// with k8s discovery, span_name only with span profiles.
	present := map[string]bool{}
	for _, f := range oq.Filters {
		label, ok := pyroscopeLabels[f.Key]
		if !ok || label == "service_name" || present[label] {
			continue
		}
		values, err := d.labelValues(ctx, orgID, oq.Target, label, service, q.TimeRange)
		if err != nil {
			return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
		}
		present[label] = len(values) > 0
	}
	selector, ignored, err := profileSelector(oq.Filters, present)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	ids, err := d.labelValues(ctx, orgID, oq.Target, "__profile_type__", selector, q.TimeRange)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
	}
	var frames data.Frames
	switch oq.Verb {
	case "profileTypes":
		frames = data.Frames{profileTypesFrame(ids)}
	case "profile":
		typeID, err := profileTypeIDFor(oq, ids)
		if err != nil {
			return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
		}
		model := profileModel(oq, q, typeID, selector)
		res, err := d.cache.query(ctx, orgID, model, q.TimeRange, d.settings.CacheTTL(models.Metadata{}), fromAlert,
			func(tr backend.TimeRange) (backend.DataResponse, error) {
				return d.grafana.query(ctx, orgID, model, tr, fromAlert)
			})
		if err != nil {
			return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
		}
		if res.Error != nil {
			return res
		}
		frames = res.Frames
	default:
		return backend.ErrDataResponse(backend.StatusBadRequest, fmt.Sprintf("unknown profile verb %q", oq.Verb))
	}
	return backend.DataResponse{Frames: stampProfileFrames(frames, oq, q.RefID, ignored)}
}

// stampProfileFrames gives profile frames the verb metadata other verbs
// carry, plus the filter keys the selector could not honour.
func stampProfileFrames(frames data.Frames, oq models.ObjectQuery, refID string, ignored []string) data.Frames {
	for _, f := range frames {
		f.RefID = refID
		if f.Meta == nil {
			f.Meta = &data.FrameMeta{}
		}
		custom, _ := f.Meta.Custom.(map[string]any)
		if custom == nil {
			custom = map[string]any{}
		}
		custom["otel_signal"] = "profiles"
		custom["verb"] = oq.Verb
		custom["ignoredFilters"] = ignored
		f.Meta.Custom = custom
	}
	return frames
}
