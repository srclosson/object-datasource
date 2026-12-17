package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
)

func verbQuery(verb string, uid, dsType string, params map[string]models.VarValue, filters []models.Filter) (map[string]any, SignalType, models.Metadata, error) {
	oq := models.ObjectQuery{Verb: verb, Target: models.DataSourceRef{UID: uid, Type: dsType}, Params: params, Filters: filters}
	q := backend.DataQuery{
		TimeRange: backend.TimeRange{From: time.Now().Add(-time.Hour), To: time.Now()},
		Interval:  time.Minute,
	}
	return synthesizeVerb(oq, q, nil)
}

func TestSynthesizeServicesPromQL(t *testing.T) {
	model, sig, md, err := verbQuery("services", "metrics", "prometheus", nil, nil)
	if err != nil {
		t.Fatalf("services: %v", err)
	}
	expr, _ := model["expr"].(string)
	want := "sum by (service_name) (increase(traces_span_metrics_calls_total{}[1h0m0s]))"
	if expr != want {
		t.Errorf("unexpected expr:\n got %s\nwant %s", expr, want)
	}
	wantDS := model["datasource"].(models.DataSourceRef)
	if wantDS.UID != "metrics" {
		t.Errorf("datasource not propagated: %v", model["datasource"])
	}
	if len(sig.Signals) != 1 || sig.Signals[0] != "metrics" {
		t.Errorf("signal typing missing: %v", sig.Signals)
	}
	if sig.Vis != "table" {
		t.Errorf("preferred visualization should be table: %v", sig.Vis)
	}
	// app-drilldown reads service_name off labeled number fields: the frames
	// must stay numeric series, not a table with a string column.
	if sig.GrafanaType != data.FrameTypeNumericMulti {
		t.Errorf("services frames should be numeric-multi: %v", sig.GrafanaType)
	}
	if md.DisplayName != "${__field.labels.service_name}" {
		t.Errorf("each series should be named by its service: %q", md.DisplayName)
	}
}

// Decorated services frames: every column is named by its own service, and
// the service_name label app-drilldown reads survives decoration.
func TestServicesDisplayNamePerSeries(t *testing.T) {
	_, _, md, err := verbQuery("services", "metrics", "prometheus", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var frames data.Frames
	for _, svc := range []string{"cart", "checkout"} {
		frames = append(frames, data.NewFrame("",
			data.NewField("Time", nil, []time.Time{time.Unix(0, 0)}),
			data.NewField("Value", data.Labels{"service_name": svc}, []float64{1})))
	}
	decorate(frames, "services() metrics", md, nil, nil)
	for i, svc := range []string{"cart", "checkout"} {
		f := frames[i].Fields[1]
		if got := f.Config.DisplayNameFromDS; got != svc {
			t.Errorf("frame %d display name = %q, want %q", i, got, svc)
		}
		if f.Labels["service_name"] != svc {
			t.Errorf("frame %d lost its service_name label: %v", i, f.Labels)
		}
	}
}

func TestSynthesizeServicesLoki(t *testing.T) {
	_, sig, _, err := verbQuery("services", "logs", "loki", nil, nil)
	if err != nil {
		t.Fatalf("services/loki: %v", err)
	}
	if sig.Vis != "table" {
		t.Errorf("expected table: %v", sig.Vis)
	}
}

func TestSynthesizeDependencyGraphRenamesEdges(t *testing.T) {
	model, sig, _, err := verbQuery("dependencyGraph", "metrics", "prometheus", nil, nil)
	if err != nil {
		t.Fatalf("dependencyGraph: %v", err)
	}
	expr, _ := model["expr"].(string)
	for _, want := range []string{"label_replace", "source", "destination", "traces_service_graph_request_total"} {
		if !strings.Contains(expr, want) {
			t.Errorf("expr missing %q: %s", want, expr)
		}
	}
	if len(sig.Signals) != 1 || sig.Signals[0] != "traces" {
		t.Errorf("dependency graph answers the traces signal: %v", sig.Signals)
	}
	if sig.Vis != "nodeGraph" {
		t.Errorf("expected nodeGraph visualization: %v", sig.Vis)
	}
}

func TestSynthesizeAggregateRoundTrip(t *testing.T) {
	model, sig, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.call.rate"}}, nil)
	if err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	expr, _ := model["expr"].(string)
	if !strings.Contains(expr, "sum by (service_name) (rate(traces_span_metrics_calls_total") {
		t.Errorf("unexpected expr: %s", expr)
	}
	if sig.GrafanaType != "timeseries-long" {
		t.Errorf("aggregate is a long time series: %v", sig.GrafanaType)
	}
}

func TestSynthesizeAggregateUnknownMetricErrs(t *testing.T) {
	_, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"node.heat"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "not in the verb dictionary") {
		t.Errorf("expected dictionary error, got: %v", err)
	}
}

func TestSynthesizeUnknownVerbErrs(t *testing.T) {
	_, _, _, err := verbQuery("teleport", "metrics", "prometheus", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "unknown verb") {
		t.Errorf("expected unknown verb error, got: %v", err)
	}
}

func TestSynthesizeNoDialectForJaegerYet(t *testing.T) {
	_, _, _, err := verbQuery("services", "traces", "jaeger", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no dialect for datasource type") {
		t.Errorf("expected dialect error, got: %v", err)
	}
}

func TestSynthesizeFiltersCompileIntoSelector(t *testing.T) {
	model, _, _, err := verbQuery("services", "metrics", "prometheus", nil, []models.Filter{
		{Key: "deployment.environment", Op: "=", Value: "prod"},
	})
	if err != nil {
		t.Fatalf("services with filters: %v", err)
	}
	expr, _ := model["expr"].(string)
	if !strings.Contains(expr, "deployment_environment=\"prod\"") {
		t.Errorf("canonical filter not compiled into the selector: %s", expr)
	}
}

// Verb filters compile with the fleet's statusMapping, exactly like link
// filters: without it status.code=error falls back to the built-in
// span_status matcher, which matches nothing on a status_code-enum fleet.
func TestVerbFiltersUseStatusMapping(t *testing.T) {
	oq := models.ObjectQuery{
		Verb:    "aggregate",
		Target:  models.DataSourceRef{UID: "metrics", Type: "prometheus"},
		Params:  map[string]models.VarValue{"metric": {"service.call.rate"}},
		Filters: []models.Filter{{Key: "status.code", Op: "=", Value: "error"}},
	}
	q := backend.DataQuery{TimeRange: backend.TimeRange{From: time.Now().Add(-time.Hour), To: time.Now()}, Interval: time.Minute}
	overrides := map[string]map[string]string{"promql": {"error": `status_code="STATUS_CODE_ERROR"`}}
	model, _, _, err := synthesizeVerb(oq, q, overrides)
	if err != nil {
		t.Fatalf("aggregate: %v", err)
	}
	if expr, _ := model["expr"].(string); !strings.Contains(expr, `status_code="STATUS_CODE_ERROR"`) {
		t.Errorf("verb ignored the fleet status mapping: %s", expr)
	}
}

func TestAggregateSeriesShapeIsRangeQuery(t *testing.T) {
	model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.call.rate"}, "shape": {"series"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if model["queryType"] != "range" || model["range"] != true || model["instant"] != false {
		t.Errorf("shape=series should be a range query: %v %v %v", model["queryType"], model["range"], model["instant"])
	}
	inst, _, _, _ := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.call.rate"}}, nil)
	if inst["queryType"] != "instant" || inst["instant"] != true {
		t.Errorf("default stays instant: %v", inst["queryType"])
	}
}

func TestAggregateP95AppliesFilters(t *testing.T) {
	model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.p95.latency"}},
		[]models.Filter{{Key: "service.name", Op: "=", Value: "cart"}})
	if err != nil {
		t.Fatal(err)
	}
	if expr := model["expr"].(string); !strings.Contains(expr, `traces_span_metrics_duration_milliseconds_bucket{service_name="cart"}`) {
		t.Errorf("p95 should carry the filter: %s", expr)
	}
}

func TestAggregateLatencyHistogramIsInstantByLe(t *testing.T) {
	model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.latency.histogram"}, "shape": {"series"}},
		[]models.Filter{{Key: "service.name", Op: "=", Value: "cart"}})
	if err != nil {
		t.Fatal(err)
	}
	expr := model["expr"].(string)
	if !strings.Contains(expr, "sum by (le) (increase(traces_span_metrics_duration_milliseconds_bucket{service_name=\"cart\"}[1h0m0s]))") {
		t.Errorf("unexpected histogram expr: %s", expr)
	}
	if model["instant"] != true {
		t.Errorf("histogram is always instant")
	}
}

func TestAggregateDependencyMetrics(t *testing.T) {
	for metric, want := range map[string]string{
		"dependency.call.rate":   "traces_service_graph_request_total{client=\"a\\\"b\"}",
		"dependency.error.rate":  "traces_service_graph_request_failed_total{client=",
		"dependency.p95.latency": "1000 * histogram_quantile(0.95, sum by (le, server) (rate(traces_service_graph_request_server_seconds_bucket{client=",
	} {
		model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
			map[string]models.VarValue{"metric": {metric}, "source": {`a"b`}}, nil)
		if err != nil {
			t.Fatalf("%s: %v", metric, err)
		}
		expr := model["expr"].(string)
		if !strings.Contains(expr, want) || !strings.Contains(expr, `"destination"`) {
			t.Errorf("%s: unexpected expr %s", metric, expr)
		}
		if model["legendFormat"] != "{{destination}}" {
			t.Errorf("%s: legend %v", metric, model["legendFormat"])
		}
	}
	if _, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"dependency.call.rate"}}, nil); err == nil {
		t.Errorf("dependency metrics need a source")
	}
}

func TestAggregateRejectsNonLabelBy(t *testing.T) {
	_, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.call.rate"}, "by": {"x) or vector(1"}}, nil)
	if err == nil {
		t.Errorf("by must be a label list")
	}
}

func TestLogsVerbBuildsLogQL(t *testing.T) {
	model, sig, _, err := verbQuery("logs", "loki", "loki",
		map[string]models.VarValue{"search": {`a.b"c`}, "limit": {"9999"}},
		[]models.Filter{
			{Key: "service.name", Op: "=", Value: "harbor"},
			{Key: "log.level", Op: "=", Value: "error"},
			{Key: "log.level", Op: "=", Value: "warn"},
			{Key: "k8s.pod.name", Op: "!=", Value: "p-1"},
		})
	if err != nil {
		t.Fatal(err)
	}
	want := `{service_name="harbor"}` + levelPipeline + ` | log_level=~"^(error|warn)$" | pod!="p-1" |~ "(?i)a\\.b\"c"`
	if model["expr"] != want {
		t.Errorf("logs expr:\n got %s\nwant %s", model["expr"], want)
	}
	if model["maxLines"] != 5000 || model["direction"] != "backward" || model["queryType"] != "range" {
		t.Errorf("logs model: %v", model)
	}
	if sig.Vis != "logs" {
		t.Errorf("logs vis: %v", sig.Vis)
	}
	if _, _, _, err := verbQuery("logs", "loki", "loki", nil, nil); err == nil {
		t.Errorf("logs without a service should fail")
	}
	if _, _, _, err := verbQuery("logs", "metrics", "prometheus", nil, []models.Filter{{Key: "service.name", Op: "=", Value: "x"}}); err == nil {
		t.Errorf("logs reads Loki only")
	}
}

func TestLogVolumeSeriesAndFacetCounts(t *testing.T) {
	svc := []models.Filter{{Key: "service.name", Op: "=", Value: "harbor"}}
	model, _, _, err := verbQuery("aggregate", "loki", "loki",
		map[string]models.VarValue{"metric": {"log.volume"}, "shape": {"series"}}, svc)
	if err != nil {
		t.Fatal(err)
	}
	if model["expr"] != `sum by (log_level) (count_over_time({service_name="harbor"}`+levelPipeline+` [1m0s]))` || model["queryType"] != "range" {
		t.Errorf("volume series: %v %v", model["expr"], model["queryType"])
	}
	facet, _, _, err := verbQuery("aggregate", "loki", "loki",
		map[string]models.VarValue{"metric": {"log.volume"}, "by": {"k8s.namespace.name"}}, svc)
	if err != nil {
		t.Fatal(err)
	}
	if facet["expr"] != `sum by (namespace) (count_over_time({service_name="harbor"}`+levelPipeline+` [1h0m0s]))` || facet["instant"] != true {
		t.Errorf("facet counts: %v", facet["expr"])
	}
	if _, _, _, err := verbQuery("aggregate", "loki", "loki",
		map[string]models.VarValue{"metric": {"log.volume"}, "by": {"x) or ("}}, svc); err == nil {
		t.Errorf("by must be a canonical key")
	}
}

func TestLevelPipelineNamesPinoLevels(t *testing.T) {
	for _, want := range []string{`json lvl="level"`, `drop __error__, __error_details__`, `eq .lvl "30" }}info`, `eq .lvl "50" }}error`, `ne .detected_level "unknown"`} {
		if !strings.Contains(levelPipeline, want) {
			t.Errorf("level pipeline lacks %s", want)
		}
	}
}

// The editor's verb, metric and target-type lists are hand copies of the
// backend's (src/types.ts): this fails when one side gains an entry the
// other lacks, so the editor can't silently fall behind again.
func TestVerbCatalogMatchesEditor(t *testing.T) {
	src, err := os.ReadFile("../src/types.ts")
	if err != nil {
		t.Fatal(err)
	}
	listOf := func(name string) map[string]bool {
		m := regexp.MustCompile(`(?s)export const ` + name + `[^=]*=\s*\[(.*?)\];`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("src/types.ts has no %s list", name)
		}
		// Option lists ({ value, label }) contribute their values; plain lists every string.
		item := regexp.MustCompile(`'([^']+)'`)
		if strings.Contains(string(m[1]), "value:") {
			item = regexp.MustCompile(`value: '([^']+)'`)
		}
		out := map[string]bool{}
		for _, q := range item.FindAllSubmatch(m[1], -1) {
			out[string(q[1])] = true
		}
		return out
	}
	check := func(name string, editor map[string]bool, backend []string) {
		be := map[string]bool{}
		for _, v := range backend {
			be[v] = true
			if !editor[v] {
				t.Errorf("%s: backend has %q, the editor doesn't", name, v)
			}
		}
		for v := range editor {
			if !be[v] {
				t.Errorf("%s: the editor offers %q, the backend doesn't", name, v)
			}
		}
	}
	check("VERBS", listOf("VERBS"), knownVerbs)
	check("VERB_METRICS", listOf("VERB_METRICS"), knownMetrics)
	var types []string
	for k := range promqlDialects {
		types = append(types, k)
	}
	for k := range lokiDialects {
		types = append(types, k)
	}
	check("VERB_TARGET_TYPES", listOf("VERB_TARGET_TYPES"), types)
}

// Every catalog entry is one synthesizeVerb actually answers.
func TestVerbCatalogSynthesizes(t *testing.T) {
	svc := []models.Filter{{Key: "service.name", Op: "=", Value: "cart"}}
	for _, v := range knownVerbs {
		dsType := "prometheus"
		if v == "logs" {
			dsType = "loki"
		}
		params := map[string]models.VarValue{"metric": {"service.call.rate"}}
		if _, _, _, err := verbQuery(v, "x", dsType, params, svc); err != nil {
			t.Errorf("verb %s: %v", v, err)
		}
	}
	for _, m := range knownMetrics {
		dsType := "prometheus"
		if m == "log.volume" {
			dsType = "loki"
		}
		params := map[string]models.VarValue{"metric": {m}, "source": {"cart"}}
		if _, _, _, err := verbQuery("aggregate", "x", dsType, params, svc); err != nil {
			t.Errorf("metric %s: %v", m, err)
		}
	}
}

// The logs verbs compile status.code and trace.id like links do: the fleet's
// statusMapping (or the built-in severity matcher), and a line filter.
func TestLogSelectorStatusAndTraceID(t *testing.T) {
	oq := models.ObjectQuery{Filters: []models.Filter{
		{Key: "service.name", Op: "=", Value: "cart"},
		{Key: "status.code", Op: "=", Value: "error"},
		{Key: "trace.id", Op: "=", Value: "abc123"},
	}}
	mapping := map[string]map[string]string{"loki": {"error": `level="error"`}}
	sel, err := logSelector(oq, mapping)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sel, "status_code") {
		t.Errorf("status.code leaked through as a literal label: %s", sel)
	}
	if !strings.Contains(sel, `| level="error"`) {
		t.Errorf("status.code should use the fleet's statusMapping: %s", sel)
	}
	if !strings.HasSuffix(sel, ` |= "abc123"`) {
		t.Errorf("trace.id should be a line filter: %s", sel)
	}
	wantLink, _, _ := compileFilter("loki", models.Filter{Key: "status.code", Op: "=", Value: "error"}, nil)
	sel, err = logSelector(oq, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sel, "| "+wantLink) {
		t.Errorf("without a mapping, status.code should match the link compiler's %q: %s", wantLink, sel)
	}
}
