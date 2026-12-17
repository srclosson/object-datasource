package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
)

// The verb layer (docs/verbs-layer.md): a canonical question (verb) is
// synthesized into one full query in the target datasource's dialect, plus
// a DATA TYPE describing the result. Synthesis is deterministic code — same
// inputs, same query every time. Recipes are grounded on the estate's real
// series:
//
//	traces_span_metrics_calls_total{service_name}           (spanmetrics connector)
//	traces_service_graph_request_total{client, server}      (servicegraph connector)
//	traces_span_metrics_duration_milliseconds_bucket{le, service_name}
//
// Two contracts cross this file's boundary; nothing else does:
//   - canonical vocabulary in (verbs, semconv filters, canonical params)
//   - the result's data type out: which OTel signal class each frame IS and
//     how the receiver (panel, alert, agent) should render it. Frames carry
//     that typing via FrameMeta: Type (dataplane frame type),
//     PreferredVisualization, and Custom{otel_signal, verb}.

const (
	targetInfo          = "target_info"
	spanMetricsCalls    = "traces_span_metrics_calls_total"
	spanMetricsDuration = "traces_span_metrics_duration_milliseconds_bucket"
	serviceGraph        = "traces_service_graph_request_total"
	serviceGraphFailed  = "traces_service_graph_request_failed_total"
	serviceGraphLatency = "traces_service_graph_request_server_seconds_bucket"
)

// serviceResourceLabels are the target_info labels service.resource groups by.
var serviceResourceLabels = []string{
	"cluster", "k8s_namespace_name", "k8s_kind", "k8s_owner_name", "k8s_deployment_name",
	"k8s_statefulset_name", "k8s_daemonset_name", "k8s_pod_name", "service_version", "deployment_environment",
}

// Pipeline selectors, pinned on hydra 2026-12-14. The collector has three
// exporters: zipkin (to hydra's Jaeger), zipkin/medussa (another cluster's
// Jaeger, must NOT count) and clickhouse. PromQL =~ is fully anchored, so
// "zipkin" excludes "zipkin/medussa". Jaeger is v1, so spans stored come from
// jaeger_collector_spans_saved_by_svc_total. Observed then: exporter zipkin
// 640.75 spans/s, Jaeger saved 640.31, collector accepted
// (otelcol_receiver_accepted_spans, no _total) 638.36.
const (
	jaegerExporters = "zipkin"
	jaegerWritten   = "sum(rate(jaeger_collector_spans_saved_by_svc_total[5m]))"
)

// labelList guards a caller-supplied `by`: label names only, comma-separated,
// so the parameter can never smuggle PromQL into a recipe.
var labelList = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(,[a-zA-Z_][a-zA-Z0-9_]*)*$`)

// Data typing of a verb result: which OTel signal the frames belong to and
// how receivers should show them. "Derived" signals mean the frames were
// synthesized from another signal class (e.g. dependencyGraph is a metric
// view over traces).
type SignalType struct {
	// OTel signal classes the frames carry, in order of dominance.
	Signals []string `json:"signals,omitempty"`
	// DerivedFrom names the upstream signal(s) when the frames aggregate
	// another class (e.g. metrics derived FROM traces).
	DerivedFrom []string `json:"derivedFrom,omitempty"`
	// GrafanaType is the dataplane frame type (https://grafana.github.io/dataplane/contract/)
	GrafanaType data.FrameType `json:"-"`
	// Vis is the receiver's preferred visualization in Explore/panels
	Vis data.VisType `json:"-"`
}

// The verb catalog: every verb and aggregate metric synthesizeVerb answers.
// The query editor offers the same lists (src/types.ts VERBS, VERB_METRICS);
// TestVerbCatalogMatchesEditor keeps the two in step. The profile verbs
// (profiles.go) are dispatched before synthesizeVerb and aren't listed here.
var (
	knownVerbs   = []string{"services", "dependencyGraph", "aggregate", "logs"}
	knownMetrics = []string{
		"service.call.rate", "service.p95.latency", "service.latency.histogram",
		"service.resource", "service.call.resets", "service.call.samples", "service.call.raw",
		"pipeline.spanmetrics.spans", "pipeline.accepted.spans", "pipeline.exported.spans", "pipeline.written.spans",
		"dependency.call.rate", "dependency.error.rate", "dependency.p95.latency",
		"log.volume",
	}
)

// verbDialectOf maps a target datasource type to a verb dialect: the filter
// layer's dialectOf, plus pyroscope, which only the profile verbs read.
func verbDialectOf(dsType string) (string, error) {
	if d, ok := dialectOf(dsType); ok {
		return d, nil
	}
	if pyroscopeDialects[dsType] {
		return "pyroscope", nil
	}
	return "", fmt.Errorf(
		"the verb layer has no dialect for datasource type %q yet (known: prometheus, loki, pyroscope)", dsType)
}

// rangeFor is the duration string a count_over_time style verb looks back
// over: the query's whole time range.
func rangeFor(q backend.DataQuery) string {
	return durationStr(q.TimeRange.To.Sub(q.TimeRange.From))
}

// intervalFor is the duration string a rate-style verb samples at: the
// panel's computed interval, with a floor so tiny intervals don't rate to
// nothing.
func intervalFor(q backend.DataQuery) string {
	d := q.Interval
	if d <= 0 {
		d = time.Minute
	}
	// Spans arrive in bursts: a window under 5m makes rates spiky and gappy,
	// so the window is at least 5m whatever the step (it only smooths).
	if d < 5*time.Minute {
		d = 5 * time.Minute
	}
	return durationStr(d)
}

func durationStr(d time.Duration) string {
	return d.Truncate(time.Second).String()
}

// param1 returns the verb parameter as a single value
func param1(oq models.ObjectQuery, key string) (string, error) {
	v := oq.Params[key]
	if len(v) == 0 {
		return "", fmt.Errorf("verb %q needs a %q parameter", oq.Verb, key)
	}
	return v[0], nil
}

// synthesizeVerb builds one verb call: the target's query model plus the
// result's data type. The model is what /api/ds/query receives, with the
// fields Grafana owns (datasource, refId, interval, maxDataPoints) applied.
// Metadata decorates the result without any link. statusMapping is the
// datasource's fleet override, so verb filters compile like link filters.
func synthesizeVerb(oq models.ObjectQuery, q backend.DataQuery, statusMapping map[string]map[string]string) (model map[string]any, sig SignalType, meta models.Metadata, err error) {
	dialect, err := verbDialectOf(oq.Target.Type)
	if err != nil {
		return nil, SignalType{}, models.Metadata{}, err
	}
	var expr, legend string
	// The recipes read the compiled filters through filterSel; the first
	// compile failure is kept and fails the whole verb (checked below).
	var selErr error
	filterSel := func() string {
		frag, e := selector(oq, dialect, statusMapping)
		if e != nil && selErr == nil {
			selErr = e
		}
		return frag
	}
	metricParam, metricErr := param1(oq, "metric")
	// shape=series asks for a range query (one point per step) instead of
	// one instant value: sparklines and panels read the same recipe.
	series := first(oq.Params["shape"], "") == "series"

	switch {
	case oq.Verb == "services":
		// One labeled numeric series per service: callers (app-drilldown's
		// fleet query) read the service_name label off each number field, so
		// this stays numeric-multi rather than a table with a string column.
		// The value is the service's activity over the range — span calls,
		// or log lines — so each row says something about that service.
		var what string
		switch dialect {
		case "promql":
			expr = fmt.Sprintf("sum by (service_name) (increase(%s{%s}[%s]))",
				spanMetricsCalls, filterSel(), rangeFor(q))
			what = "Span calls per service over the range"
		case "loki":
			expr = fmt.Sprintf("sum by (service_name) (count_over_time({service_name=~\".+\"}%s[%s]))",
				filterSel(), rangeFor(q))
			what = "Log lines per service over the range"
		}
		ft := data.FrameTypeNumericMulti
		if series {
			ft = data.FrameTypeTimeSeriesMulti
		}
		sig = SignalType{
			Signals:     []string{"metrics"},
			GrafanaType: ft,
			Vis:         data.VisTypeTable,
		}
		// Named by the series' own label, not a fixed "services" that would
		// give every column the same name.
		meta = models.Metadata{DisplayName: "${__field.labels.service_name}", Unit: "short", Description: what}
	case oq.Verb == "dependencyGraph":
		if dialect != "promql" {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("dependencyGraph has no %q recipe yet", dialect)
		}
		// The servicegraph connector labels edges client/server; the verb
		// speaks canonical source/destination, so the recipe renames.
		expr = fmt.Sprintf(
			"label_replace(label_replace(sum by (client, server) (rate(%s{%s}[%s]))"+
				", \"source\", \"$1\", \"client\", \"(.*)\")"+
				", \"destination\", \"$1\", \"server\", \"(.*)\")",
			serviceGraph, filterSel(), intervalFor(q))
		sig = SignalType{
			Signals:     []string{"traces"},
			DerivedFrom: []string{"traces->metrics"},
			GrafanaType: data.FrameTypeTable,
			Vis:         data.VisTypeNodeGraph,
		}
		meta = models.Metadata{DisplayName: "service graph", Unit: "reqps"}
	case oq.Verb == "logs":
		if dialect != "loki" {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("logs has no %q recipe (it reads Loki)", dialect)
		}
		sel, err := logSelector(oq, statusMapping)
		if err != nil {
			return nil, SignalType{}, models.Metadata{}, err
		}
		limit := 500
		if v, perr := strconv.Atoi(first(oq.Params["limit"], "")); perr == nil && v > 0 {
			limit = min(v, 5000)
		}
		model = map[string]any{
			"datasource":    oq.Target,
			"refId":         "A",
			"expr":          sel,
			"queryType":     "range",
			"maxLines":      limit,
			"direction":     "backward",
			"intervalMs":    q.Interval.Milliseconds(),
			"maxDataPoints": q.MaxDataPoints,
		}
		sig = SignalType{Signals: []string{"logs"}, GrafanaType: data.FrameTypeLogLines, Vis: data.VisTypeLogs}
		return model, sig, models.Metadata{DisplayName: "logs"}, nil
	case oq.Verb == "aggregate" && metricParam == "log.volume":
		if dialect != "loki" {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("log.volume has no %q recipe (it reads Loki)", dialect)
		}
		by := first(oq.Params["by"], "log.level")
		if field, ok := strings.CutPrefix(by, parsedPrefix); ok {
			if !parsedField.MatchString(field) {
				return nil, SignalType{}, models.Metadata{}, fmt.Errorf("aggregate: %q is not a valid parsed field name", field)
			}
			if first(oq.Params["parser"], "") == "" {
				return nil, SignalType{}, models.Metadata{}, fmt.Errorf("aggregate: by %q needs a parser param (json, logfmt or pattern)", by)
			}
		} else if !canonicalKey.MatchString(by) {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("aggregate: %q is not a canonical key", by)
		}
		sel, err := logSelector(oq, statusMapping)
		if err != nil {
			return nil, SignalType{}, models.Metadata{}, err
		}
		// Series: lines per step. Instant (facet counts): lines over the range.
		window := rangeFor(q)
		if series {
			window = durationStr(max(q.Interval, time.Minute))
		}
		label := lokiLogLabel(by)
		expr = fmt.Sprintf("sum by (%s) (count_over_time(%s [%s]))", label, sel, window)
		legend = "{{" + label + "}}"
		meta = models.Metadata{DisplayName: "log lines", Unit: "short"}
		sig = SignalType{Signals: []string{"logs"}, DerivedFrom: []string{"logs->metrics"}, GrafanaType: data.FrameTypeTimeSeriesLong, Vis: data.VisTypeGraph}
	case oq.Verb == "aggregate":
		if dialect != "promql" {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("aggregate has no %q recipe yet", dialect)
		}
		if metricErr != nil {
			return nil, SignalType{}, models.Metadata{}, metricErr
		}
		by := first(oq.Params["by"], "service_name") // canonical: group by service
		if !labelList.MatchString(by) {
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf("aggregate: %q is not a label list", by)
		}
		// Dependency metrics: this service's outbound calls, from the
		// servicegraph connector (client → server), keyed by destination.
		source := escapeLiteral(first(oq.Params["source"], ""))
		toDestination := func(inner string) string {
			return fmt.Sprintf("label_replace(%s, \"destination\", \"$1\", \"server\", \"(.*)\")", inner)
		}
		// The metric dictionary (docs/verbs-layer.md §4a): canonical metric
		// → recipe per state of the world.
		switch metricParam {
		case "service.call.rate":
			expr = fmt.Sprintf("sum by (%s) (rate(%s{%s}[%s]))", by, spanMetricsCalls,
				filterSel(), intervalFor(q))
			meta = models.Metadata{DisplayName: "call rate", Unit: "reqps"}
		case "service.p95.latency":
			expr = fmt.Sprintf(
				"histogram_quantile(0.95, sum by (le, %s) (rate(%s{%s}[%s])))",
				by, spanMetricsDuration, filterSel(), intervalFor(q))
			meta = models.Metadata{DisplayName: "p95 latency", Unit: "ms"}
		case "service.latency.histogram":
			// Span counts per duration bucket over the whole range; always
			// one instant answer (buckets are cumulative, the caller diffs).
			expr = fmt.Sprintf("sum by (le) (increase(%s{%s}[%s]))",
				spanMetricsDuration, filterSel(), rangeFor(q))
			meta = models.Metadata{DisplayName: "spans per duration bucket", Unit: "short"}
			by, series = "le", false
		case "service.resource":
			// Where the service runs: one row per resource-attribute label
			// set on target_info, value = series count. Always instant;
			// absent labels come back empty.
			expr = fmt.Sprintf("count by (%s) (last_over_time(%s{%s}[%s]))",
				strings.Join(serviceResourceLabels, ", "), targetInfo,
				filterSel(), rangeFor(q))
			meta = models.Metadata{DisplayName: "service resources", Unit: "short"}
			by, series = strings.Join(serviceResourceLabels, ","), false
		case "service.call.resets":
			// Counter resets in the last hour: inflated or restarting writers.
			expr = fmt.Sprintf("max by (service_name) (resets(%s{%s}[1h]))", spanMetricsCalls, filterSel())
			meta = models.Metadata{DisplayName: "counter resets", Unit: "short"}
			by, series = "service_name", false
		case "service.call.samples":
			// Samples per minute on the busiest series (5m window / 5).
			expr = fmt.Sprintf("max by (service_name) (count_over_time(%s{%s}[5m])) / 5", spanMetricsCalls, filterSel())
			meta = models.Metadata{DisplayName: "samples per minute", Unit: "short"}
			by, series = "service_name", false
		case "service.call.raw":
			// Raw samples of every series of one service (a matrix).
			if !hasServiceName(oq) {
				return nil, SignalType{}, models.Metadata{}, fmt.Errorf("service.call.raw needs a service.name filter with op = and a non-empty value")
			}
			expr = fmt.Sprintf("%s{%s}[2m]", spanMetricsCalls, filterSel())
			meta = models.Metadata{DisplayName: "raw call samples", Unit: "short"}
			by, series = "", false
		case "pipeline.spanmetrics.spans":
			expr = fmt.Sprintf("sum(rate(%s[5m]))", spanMetricsCalls)
			meta = models.Metadata{DisplayName: "spanmetrics spans", Unit: "reqps"}
			by, series = "", false
		case "pipeline.accepted.spans":
			expr = "sum(rate(otelcol_receiver_accepted_spans[5m]))"
			meta = models.Metadata{DisplayName: "collector accepted spans", Unit: "reqps"}
			by, series = "", false
		case "pipeline.exported.spans":
			expr = fmt.Sprintf("sum(rate(otelcol_exporter_sent_spans{exporter=~%q}[5m]))", jaegerExporters)
			meta = models.Metadata{DisplayName: "spans exported to Jaeger", Unit: "reqps"}
			by, series = "", false
		case "pipeline.written.spans":
			expr = jaegerWritten
			meta = models.Metadata{DisplayName: "spans written by Jaeger", Unit: "reqps"}
			by, series = "", false
		case "dependency.call.rate", "dependency.error.rate", "dependency.p95.latency":
			if source == "" {
				return nil, SignalType{}, models.Metadata{}, fmt.Errorf("%s needs a %q parameter", metricParam, "source")
			}
			sel := fmt.Sprintf("client=\"%s\"", source)
			switch metricParam {
			case "dependency.call.rate":
				expr = toDestination(fmt.Sprintf("sum by (server) (rate(%s{%s}[%s]))", serviceGraph, sel, intervalFor(q)))
				meta = models.Metadata{DisplayName: "outbound call rate", Unit: "reqps"}
			case "dependency.error.rate":
				expr = toDestination(fmt.Sprintf("sum by (server) (rate(%s{%s}[%s]))", serviceGraphFailed, sel, intervalFor(q)))
				meta = models.Metadata{DisplayName: "outbound error rate", Unit: "reqps"}
			default:
				expr = toDestination(fmt.Sprintf(
					"1000 * histogram_quantile(0.95, sum by (le, server) (rate(%s{%s}[%s])))",
					serviceGraphLatency, sel, intervalFor(q)))
				meta = models.Metadata{DisplayName: "outbound p95 latency", Unit: "ms"}
			}
			by = "destination"
		default:
			return nil, SignalType{}, models.Metadata{}, fmt.Errorf(
				"metric %q is not in the verb dictionary yet (known: %s)", metricParam, strings.Join(knownMetrics, ", "))
		}
		if by != "" {
			legend = "{{" + strings.ReplaceAll(by, ",", "}} {{") + "}}"
		}
		sig = SignalType{
			Signals:     []string{"metrics"},
			DerivedFrom: []string{"traces->metrics"},
			GrafanaType: data.FrameTypeTimeSeriesLong,
			Vis:         data.VisTypeGraph,
		}
	default:
		return nil, SignalType{}, models.Metadata{}, fmt.Errorf(
			"unknown verb %q (known: %s)", oq.Verb, strings.Join(knownVerbs, ", "))
	}

	if selErr != nil {
		return nil, SignalType{}, models.Metadata{}, selErr
	}
	model = map[string]any{
		"datasource":    oq.Target,
		"refId":         "A",
		"expr":          expr,
		"queryType":     "instant",
		"instant":       true,
		"range":         false,
		"intervalMs":    q.Interval.Milliseconds(),
		"maxDataPoints": q.MaxDataPoints,
	}
	if series {
		model["queryType"], model["instant"], model["range"] = "range", false, true
	}
	if oq.Verb == "aggregate" && metricParam == "service.p95.latency" && first(oq.Params["exemplars"], "") == "true" {
		model["exemplar"] = true
	}
	if legend != "" {
		model["legendFormat"] = legend
	}
	return model, sig, meta, nil
}

// selector compiles the caller's canonical filters into one matcher
// fragment, reusing the filter layer's compiler — verbs and links share
// models.Filter, so they share the contract too. An empty filter list
// yields an empty fragment (used as {...} verbatim in recipes).
//
// A filter that fails to compile is an error: dropping it would widen the
// selector and answer a scoped question with a fleet-wide number.
func selector(oq models.ObjectQuery, dialect string, statusMapping map[string]map[string]string) (string, error) {
	if len(oq.Filters) == 0 {
		return "", nil
	}
	parts := make([]string, 0, len(oq.Filters))
	for _, f := range oq.Filters {
		m, _, err := compileFilter(dialect, f, statusMapping)
		if err != nil {
			return "", fmt.Errorf("filter %s: %w", f.Key, err)
		}
		parts = append(parts, m)
	}
	return strings.Join(parts, ", "), nil
}

func first(v models.VarValue, fallback string) string {
	if len(v) == 0 {
		return fallback
	}
	return v[0]
}

// canonicalKey guards a canonical attribute key used as a grouping (dots allowed).
var canonicalKey = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.]*$`)

// lokiLogLabels maps canonical log attributes onto this fleet's Loki labels:
// the collector's stream labels, and Loki's own detected_level.
var lokiLogLabels = map[string]string{
	"service.name":       "service_name",
	"log.level":          "log_level", // derived by levelPipeline
	"k8s.namespace.name": "namespace",
	"k8s.pod.name":       "pod",
	"k8s.container.name": "container",
	"log.iostream":       "stream",
}

func lokiLogLabel(key string) string {
	if field, ok := strings.CutPrefix(key, parsedPrefix); ok {
		return field
	}
	if l, ok := lokiLogLabels[key]; ok {
		return l
	}
	return dialectLabel(key)
}

// parsedPrefix marks a filter/grouping key that names a field produced by the
// query's parser stage; parsedField is the shape of that field name.
const parsedPrefix = "parsed:"

var parsedField = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// patternSlot finds the named <x> captures of a LogQL pattern.
var patternSlot = regexp.MustCompile(`<([a-zA-Z_][a-zA-Z0-9_]*)>`)

// strEscape escapes for a double-quoted LogQL string (backslash, quote,
// newline), matching the Infrastructure Drilldown's parsed.ts strEscape.
func strEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return strings.ReplaceAll(s, "\n", `\n`)
}

// parserStage compiles the parser/pattern params into the LogQL stage
// (matching parsed.ts parserStage); "" when no parser is asked for.
func parserStage(oq models.ObjectQuery) (string, error) {
	kind := first(oq.Params["parser"], "")
	const drop = " | drop __error__, __error_details__"
	pattern := first(oq.Params["pattern"], "")
	needCapture := func() error {
		for _, m := range patternSlot.FindAllStringSubmatch(pattern, -1) {
			if m[1] != "_" {
				return nil
			}
		}
		return fmt.Errorf("parser pattern needs a pattern param with at least one named capture such as <field>")
	}
	switch kind {
	case "":
		return "", nil
	case "json", "logfmt":
		if pattern == "" {
			return " | " + kind + drop, nil
		}
		if err := needCapture(); err != nil {
			return "", err
		}
		return " | " + kind + ` | pattern "` + strEscape(pattern) + `"` + drop, nil
	case "pattern":
		if err := needCapture(); err != nil {
			return "", err
		}
		return ` | pattern "` + strEscape(pattern) + `"` + drop, nil
	}
	return "", fmt.Errorf("parser %q is not one of json, logfmt, pattern", kind)
}

// levelPipeline derives one canonical level per line as label log_level:
// Loki's detected_level where it found one, else the JSON "level" field,
// with pino's numeric levels (10…60) named. Non-JSON lines keep their line
// (the parser's error labels are dropped) and fall back to "unknown".
const levelPipeline = ` | json lvl="level" | drop __error__, __error_details__ | label_format log_level=` +
	"`" + `{{ if and .detected_level (ne .detected_level "unknown") }}{{ .detected_level }}` +
	`{{ else if eq .lvl "10" }}trace{{ else if eq .lvl "20" }}debug{{ else if eq .lvl "30" }}info` +
	`{{ else if eq .lvl "40" }}warn{{ else if eq .lvl "50" }}error{{ else if eq .lvl "60" }}fatal` +
	`{{ else if .lvl }}{{ ToLower .lvl }}{{ else }}unknown{{ end }}` + "`"

// logSelector compiles the logs verbs' filters into one LogQL query:
// service.name selects the stream, every other key is a label filter after
// it (so it matches stream labels and structured metadata like
// detected_level alike), several = values of one key OR together, and the
// search parameter is a case-insensitive substring match on the line.
// status.code and trace.id compile exactly as on links (compileFilter): the
// fleet's statusMapping for the one, a line filter for the other.
func logSelector(oq models.ObjectQuery, statusMapping map[string]map[string]string) (string, error) {
	type group struct {
		key, op string
		values  []string
	}
	stage, err := parserStage(oq)
	if err != nil {
		return "", err
	}
	var groups []*group
	idx := map[string]*group{}
	for _, f := range oq.Filters {
		if field, ok := strings.CutPrefix(f.Key, parsedPrefix); ok {
			if !parsedField.MatchString(field) {
				return "", fmt.Errorf("filter %s: %q is not a valid parsed field name", f.Key, field)
			}
			if stage == "" {
				return "", fmt.Errorf("filter %s needs a parser param (json, logfmt or pattern)", f.Key)
			}
		}
		k := f.Key + "\x00" + f.Op
		if g, ok := idx[k]; ok && (f.Op == "=" || f.Op == "!=") {
			g.values = append(g.values, f.Value)
			continue
		}
		g := &group{key: f.Key, op: f.Op, values: []string{f.Value}}
		idx[k] = g
		groups = append(groups, g)
	}
	var stream, pipeline, lines []string
	for _, g := range groups {
		if g.key == "status.code" || g.key == "trace.id" || g.key == "trace_id" {
			for _, v := range g.values {
				m, isLine, err := compileFilter("loki", models.Filter{Key: g.key, Op: g.op, Value: v}, statusMapping)
				if err != nil {
					return "", fmt.Errorf("filter %s: %w", g.key, err)
				}
				if isLine {
					lines = append(lines, m)
				} else {
					pipeline = append(pipeline, m)
				}
			}
			continue
		}
		label := lokiLogLabel(g.key)
		var m string
		switch g.op {
		case "=", "!=":
			if len(g.values) == 1 {
				m = label + g.op + `"` + escapeLiteral(g.values[0]) + `"`
			} else {
				quoted := make([]string, len(g.values))
				for i, v := range g.values {
					quoted[i] = regexp.QuoteMeta(v)
				}
				op := "=~"
				if g.op == "!=" {
					op = "!~"
				}
				m = label + op + `"` + escapeLiteral("^("+strings.Join(quoted, "|")+")$") + `"`
			}
		case "=~", "!~":
			if _, err := regexp.Compile(g.values[0]); err != nil {
				return "", fmt.Errorf("filter %s: value is not a valid regex: %w", g.key, err)
			}
			m = label + g.op + `"` + escapeLiteral(g.values[0]) + `"`
		default:
			return "", fmt.Errorf("filter %s: unsupported operator %q", g.key, g.op)
		}
		if g.key == "service.name" && g.op == "=" && len(g.values) == 1 {
			stream = append(stream, m)
		} else {
			pipeline = append(pipeline, m)
		}
	}
	if len(stream) == 0 {
		return "", fmt.Errorf("logs verbs need one service.name = filter (the stream selector)")
	}
	sel := "{" + strings.Join(stream, ", ") + "}" + levelPipeline + stage
	for _, p := range pipeline {
		sel += " | " + p
	}
	for _, l := range lines {
		sel += " |" + l
	}
	if search := first(oq.Params["search"], ""); search != "" {
		sel += ` |~ "` + strEscape("(?i)"+regexp.QuoteMeta(search)) + `"`
	}
	for _, ex := range oq.Params["exclude"] {
		if ex != "" {
			sel += ` !~ "` + strEscape("(?i)"+regexp.QuoteMeta(ex)) + `"`
		}
	}
	return sel, nil
}

// hasServiceName reports whether the query pins one service: a service.name
// filter with op = and a non-empty value. != and the regex ops (and an empty
// value) match many services, which would make a raw matrix fleet-wide.
func hasServiceName(oq models.ObjectQuery) bool {
	for _, f := range oq.Filters {
		if f.Key == "service.name" && f.Op == "=" && f.Value != "" {
			return true
		}
	}
	return false
}
