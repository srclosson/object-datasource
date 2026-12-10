package main

import (
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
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
	model, sig, _, err := verbQuery("services", "metrics", "prometheus", nil, nil)
	if err != nil {
		t.Fatalf("services: %v", err)
	}
	expr, _ := model["expr"].(string)
	want := "count by (service_name) (count_over_time(traces_span_metrics_calls_total{}[1h0m0s]))"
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
