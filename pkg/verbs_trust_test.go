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
