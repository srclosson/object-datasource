package main

import (
	"strings"
	"testing"

	"github.com/srclosson/object-datasource/pkg/models"
)

const wantResourceLabels = "cluster, k8s_namespace_name, k8s_kind, k8s_owner_name, k8s_deployment_name, " +
	"k8s_statefulset_name, k8s_daemonset_name, k8s_pod_name, service_version, deployment_environment"

// service.resource reads target_info (593 series on hydra, 169 without a
// cluster): one instant row per label set, value = series count.
func TestSynthesizeServiceResource(t *testing.T) {
	model, sig, meta, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.resource"}},
		[]models.Filter{{Key: "service.name", Op: "=", Value: "cart"}})
	if err != nil {
		t.Fatalf("service.resource: %v", err)
	}
	want := "count by (" + wantResourceLabels + ") (last_over_time(target_info{service_name=\"cart\"}[1h0m0s]))"
	if got, _ := model["expr"].(string); got != want {
		t.Errorf("unexpected expr:\n got %s\nwant %s", got, want)
	}
	if model["queryType"] != "instant" || model["instant"] != true || model["range"] != false {
		t.Errorf("must be an instant query: %v", model)
	}
	if meta.Unit != "short" {
		t.Errorf("unit short, got %q", meta.Unit)
	}
	if len(sig.Signals) != 1 || sig.Signals[0] != "metrics" {
		t.Errorf("signals: %v", sig.Signals)
	}
	if _, ok := model["legendFormat"]; !ok {
		t.Errorf("legend wanted so frames name their labels")
	}
}

// shape=series must not turn it into a range query: the rows are label sets.
func TestServiceResourceIgnoresSeriesShape(t *testing.T) {
	model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"service.resource"}, "shape": {"series"}, "by": {"service_name"}},
		[]models.Filter{{Key: "service.name", Op: "=", Value: "cart"}})
	if err != nil {
		t.Fatal(err)
	}
	if model["queryType"] != "instant" {
		t.Errorf("series shape must be ignored: %v", model["queryType"])
	}
	if e, _ := model["expr"].(string); !strings.Contains(e, "count by (cluster,") {
		t.Errorf("caller's by must not override the label list: %s", e)
	}
}

func TestDictionaryErrorListsServiceResource(t *testing.T) {
	_, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {"node.heat"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "service.resource") {
		t.Errorf("known list should name service.resource: %v", err)
	}
}

func trustQuery(t *testing.T, metric string, filters []models.Filter) (map[string]any, error) {
	t.Helper()
	model, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
		map[string]models.VarValue{"metric": {metric}}, filters)
	return model, err
}

func TestSynthesizeTrustMetrics(t *testing.T) {
	cart := []models.Filter{{Key: "service.name", Op: "=", Value: "cart"}}
	cases := []struct {
		metric  string
		filters []models.Filter
		want    string
	}{
		{"service.call.resets", cart, `max by (service_name) (resets(traces_span_metrics_calls_total{service_name="cart"}[1h]))`},
		{"service.call.resets", nil, `max by (service_name) (resets(traces_span_metrics_calls_total{}[1h]))`},
		{"service.call.samples", cart, `max by (service_name) (count_over_time(traces_span_metrics_calls_total{service_name="cart"}[5m])) / 5`},
		{"service.call.raw", cart, `traces_span_metrics_calls_total{service_name="cart"}[2m]`},
		{"pipeline.spanmetrics.spans", nil, `sum(rate(traces_span_metrics_calls_total[5m]))`},
		{"pipeline.accepted.spans", nil, `sum(rate(otelcol_receiver_accepted_spans[5m]))`},
		{"pipeline.exported.spans", nil, `sum(rate(otelcol_exporter_sent_spans{exporter=~"zipkin"}[5m]))`},
		{"pipeline.written.spans", nil, `sum(rate(jaeger_collector_spans_saved_by_svc_total[5m]))`},
	}
	for _, c := range cases {
		model, err := trustQuery(t, c.metric, c.filters)
		if err != nil {
			t.Fatalf("%s: %v", c.metric, err)
		}
		if got, _ := model["expr"].(string); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.metric, got, c.want)
		}
		if model["queryType"] != "instant" || model["instant"] != true || model["range"] != false {
			t.Errorf("%s must be instant: %v", c.metric, model)
		}
		if l, _ := model["legendFormat"].(string); strings.Contains(l, "{{}}") {
			t.Errorf("%s: empty label in legend %q", c.metric, l)
		}
	}
}

// PromQL =~ is fully anchored, so "zipkin" does not match "zipkin/medussa",
// which exports to another cluster's Jaeger and must not be counted.
func TestJaegerExportersPinned(t *testing.T) {
	if jaegerExporters != "zipkin" {
		t.Errorf("jaegerExporters must be the bare anchored name zipkin, got %q", jaegerExporters)
	}
	model, _ := trustQuery(t, "pipeline.exported.spans", nil)
	if e, _ := model["expr"].(string); strings.Contains(e, "medussa") || strings.Contains(e, ".*") {
		t.Errorf("must not match zipkin/medussa: %s", e)
	}
}

func TestCallRawNeedsService(t *testing.T) {
	_, err := trustQuery(t, "service.call.raw", nil)
	if err == nil || err.Error() != callRawNeedsService {
		t.Errorf("unexpected error: %v", err)
	}
}

const callRawNeedsService = "service.call.raw needs a service.name filter with op = and a non-empty value"

// A raw matrix of "every service but cart" or of a regex is fleet-wide: only
// an exact, non-empty service.name = <name> bounds it.
func TestCallRawGuardRequiresExactName(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    models.Filter
		ok   bool
	}{
		{"not-equal refused", models.Filter{Key: "service.name", Op: "!=", Value: "cart"}, false},
		{"regex refused", models.Filter{Key: "service.name", Op: "=~", Value: ".*"}, false},
		{"not-regex refused", models.Filter{Key: "service.name", Op: "!~", Value: "cart"}, false},
		{"empty value refused", models.Filter{Key: "service.name", Op: "=", Value: ""}, false},
		{"other key refused", models.Filter{Key: "k8s.namespace.name", Op: "=", Value: "x"}, false},
		{"equals a name allowed", models.Filter{Key: "service.name", Op: "=", Value: "cart"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := trustQuery(t, "service.call.raw", []models.Filter{tc.f})
			if tc.ok && err != nil {
				t.Errorf("want allowed, got %v", err)
			}
			if !tc.ok && (err == nil || err.Error() != callRawNeedsService) {
				t.Errorf("want %q, got %v", callRawNeedsService, err)
			}
		})
	}
}

// A filter that cannot compile must fail the query: dropping it would widen
// the selector (a fleet-wide answer to a scoped question).
func TestVerbFilterThatFailsToCompileIsAnError(t *testing.T) {
	for _, f := range []models.Filter{
		{Key: "service.name", Op: "=~", Value: "(unclosed"},
		{Key: "service.name", Op: "like", Value: "cart"},
	} {
		_, _, _, err := verbQuery("aggregate", "metrics", "prometheus",
			map[string]models.VarValue{"metric": {"service.call.resets"}}, []models.Filter{f})
		if err == nil {
			t.Errorf("filter %+v: want an error, got none", f)
		}
	}
}

func TestTrustMetricsEscapeServiceName(t *testing.T) {
	f := []models.Filter{{Key: "service.name", Op: "=", Value: `a"b\c.d`}}
	for _, m := range []string{"service.resource", "service.call.resets"} {
		model, err := trustQuery(t, m, f)
		if err != nil {
			t.Fatalf("%s: %v", m, err)
		}
		if e, _ := model["expr"].(string); !strings.Contains(e, `service_name="a\"b\\c.d"`) {
			t.Errorf("%s: service name not escaped: %s", m, e)
		}
	}
}

func TestDictionaryErrorListsTrustMetrics(t *testing.T) {
	_, err := trustQuery(t, "node.heat", nil)
	if err == nil || !strings.Contains(err.Error(), "service.call.resets") || !strings.Contains(err.Error(), "pipeline.written.spans") {
		t.Errorf("known list should name trust metrics: %v", err)
	}
}
