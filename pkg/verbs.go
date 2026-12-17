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
	spanMetricsCalls    = "traces_span_metrics_calls_total"
	spanMetricsDuration = "traces_span_metrics_duration_milliseconds_bucket"
	serviceGraph        = "traces_service_graph_request_total"
	serviceGraphFailed  = "traces_service_graph_request_failed_total"
	serviceGraphLatency = "traces_service_graph_request_server_seconds_bucket"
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
// TestVerbCatalogMatchesEditor keeps the two in step.
var (
	knownVerbs   = []string{"services", "dependencyGraph", "aggregate", "logs"}
	knownMetrics = []string{
		"service.call.rate", "service.p95.latency", "service.latency.histogram",
		"dependency.call.rate", "dependency.error.rate", "dependency.p95.latency",
		"log.volume",
	}
)

// verbDialectOf maps a target datasource type to a verb dialect, through the
// filter layer's dialectOf.
func verbDialectOf(dsType string) (string, error) {
	if d, ok := dialectOf(dsType); ok {
		return d, nil
	}
	return "", fmt.Errorf(
		"the verb layer has no dialect for datasource type %q yet (known: prometheus, loki)", dsType)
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
				spanMetricsCalls, selector(oq, dialect, statusMapping), rangeFor(q))
			what = "Span calls per service over the range"
		case "loki":
			expr = fmt.Sprintf("sum by (service_name) (count_over_time({service_name=~\".+\"}%s[%s]))",
				selector(oq, dialect, statusMapping), rangeFor(q))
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
			serviceGraph, selector(oq, dialect, statusMapping), intervalFor(q))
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
		if !canonicalKey.MatchString(by) {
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
				selector(oq, dialect, statusMapping), intervalFor(q))
			meta = models.Metadata{DisplayName: "call rate", Unit: "reqps"}
		case "service.p95.latency":
			expr = fmt.Sprintf(
				"histogram_quantile(0.95, sum by (le, %s) (rate(%s{%s}[%s])))",
				by, spanMetricsDuration, selector(oq, dialect, statusMapping), intervalFor(q))
			meta = models.Metadata{DisplayName: "p95 latency", Unit: "ms"}
		case "service.latency.histogram":
			// Span counts per duration bucket over the whole range; always
			// one instant answer (buckets are cumulative, the caller diffs).
			expr = fmt.Sprintf("sum by (le) (increase(%s{%s}[%s]))",
				spanMetricsDuration, selector(oq, dialect, statusMapping), rangeFor(q))
			meta = models.Metadata{DisplayName: "spans per duration bucket", Unit: "short"}
			by, series = "le", false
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
		legend = "{{" + strings.ReplaceAll(by, ",", "}} {{") + "}}"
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
	if legend != "" {
		model["legendFormat"] = legend
	}
	return model, sig, meta, nil
}

// selector compiles the caller's canonical filters into one matcher
// fragment, reusing the filter layer's compiler — verbs and links share
// models.Filter, so they share the contract too. An empty filter list
// yields an empty fragment (used as {...} verbatim in recipes).
func selector(oq models.ObjectQuery, dialect string, statusMapping map[string]map[string]string) string {
	if len(oq.Filters) == 0 {
		return ""
	}
	parts := make([]string, 0, len(oq.Filters))
	for _, f := range oq.Filters {
		m, _, err := compileFilter(dialect, f, statusMapping)
		if err != nil {
			continue // verbs degrade quietly per the filter layer's rule
		}
		parts = append(parts, m)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ")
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
	if l, ok := lokiLogLabels[key]; ok {
		return l
	}
	return dialectLabel(key)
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
	var groups []*group
	idx := map[string]*group{}
	for _, f := range oq.Filters {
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
	sel := "{" + strings.Join(stream, ", ") + "}" + levelPipeline
	for _, p := range pipeline {
		sel += " | " + p
	}
	for _, l := range lines {
		sel += " |" + l
	}
	if search := first(oq.Params["search"], ""); search != "" {
		sel += ` |~ "` + escapeLiteral("(?i)"+regexp.QuoteMeta(search)) + `"`
	}
	return sel, nil
}
