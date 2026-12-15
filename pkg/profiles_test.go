package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/srclosson/object-datasource/pkg/models"
)

func TestProfileSelector(t *testing.T) {
	f := func(k, v string) models.Filter { return models.Filter{Key: k, Op: "=", Value: v} }
	all := map[string]bool{"namespace": true, "span_name": true}
	cases := []struct {
		name    string
		in      []models.Filter
		present map[string]bool
		sel     string
		ignored []string
	}{
		{"service only", []models.Filter{f("service.name", "cart")}, all, `{service_name="cart"}`, []string{}},
		{"with namespace", []models.Filter{f("service.name", "cart"), f("k8s.namespace.name", "shop")}, all, `{service_name="cart",namespace="shop"}`, []string{}},
		{"unsupported keys reported", []models.Filter{f("service.name", "cart"), f("status.code", "error"), f("http.route", "/x")}, all, `{service_name="cart"}`, []string{"status.code", "http.route"}},
		{"span name", []models.Filter{f("service.name", "cart"), f("span.name", "GET /x")}, all, `{service_name="cart",span_name="GET /x"}`, []string{}},
		// Labels the service's profiles don't carry are reported, never
		// compiled: a selector on a missing label matches nothing.
		{"no namespace label", []models.Filter{f("service.name", "cart"), f("k8s.namespace.name", "shop")}, map[string]bool{}, `{service_name="cart"}`, []string{"k8s.namespace.name"}},
		{"no span profiles", []models.Filter{f("service.name", "cart"), f("span.name", "GET /x")}, map[string]bool{"namespace": true}, `{service_name="cart"}`, []string{"span.name"}},
	}
	for _, c := range cases {
		sel, ignored, err := profileSelector(c.in, c.present)
		if err != nil || sel != c.sel || !reflect.DeepEqual(ignored, c.ignored) {
			t.Errorf("%s: profileSelector = %q, %v, %v; want %q, %v", c.name, sel, ignored, err, c.sel, c.ignored)
		}
	}
	if _, _, err := profileSelector([]models.Filter{f("k8s.namespace.name", "shop")}, all); err == nil {
		t.Error("profileSelector without service.name: want an error")
	}
}

func TestProfileTypesFrame(t *testing.T) {
	fr := profileTypesFrame([]string{
		"memory:alloc_space:bytes:space:bytes",
		"process_cpu:cpu:nanoseconds:cpu:nanoseconds",
		"mutex:contentions:count:mutex:count",
	})
	if fr.Rows() != 2 {
		t.Fatalf("rows = %d; want 2", fr.Rows())
	}
	got := [][2]string{}
	for i := 0; i < fr.Rows(); i++ {
		got = append(got, [2]string{fr.Fields[0].At(i).(string), fr.Fields[1].At(i).(string)})
	}
	want := [][2]string{{"cpu", "CPU"}, {"alloc_space", "Allocated memory"}}
	if !reflect.DeepEqual(got, want) || fr.Fields[0].Name != "type" || fr.Fields[1].Name != "label" {
		t.Errorf("profileTypesFrame = %v (fields %s,%s); want %v (type,label)", got, fr.Fields[0].Name, fr.Fields[1].Name, want)
	}
}

func TestProfileModel(t *testing.T) {
	cpu := "process_cpu:cpu:nanoseconds:cpu:nanoseconds"
	target := models.DataSourceRef{UID: "pyro", Type: "grafana-pyroscope-datasource"}
	oq := models.ObjectQuery{Verb: "profile", Target: target, Params: map[string]models.VarValue{"type": {"cpu"}}}
	q := backend.DataQuery{Interval: 15 * time.Second, MaxDataPoints: 300}
	m := profileModel(oq, q, cpu, `{service_name="cart"}`)
	want := map[string]any{
		"datasource": target, "refId": "A", "queryType": "both", "profileTypeId": cpu,
		"labelSelector": `{service_name="cart"}`, "groupBy": []string{}, "maxNodes": 16384,
		"intervalMs": int64(15000), "maxDataPoints": int64(300),
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("profileModel = %#v; want %#v", m, want)
	}
	oq.Params["spans"] = models.VarValue{"a", "b"}
	if got := profileModel(oq, q, cpu, `{service_name="cart"}`)["spanSelector"]; !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("spanSelector = %#v; want [a b]", got)
	}
}

func TestProfileTypeIDFor(t *testing.T) {
	cpu := "process_cpu:cpu:nanoseconds:cpu:nanoseconds"
	oq := models.ObjectQuery{Verb: "profile", Params: map[string]models.VarValue{"type": {"cpu"}}}
	if id, err := profileTypeIDFor(oq, []string{cpu}); err != nil || id != cpu {
		t.Errorf("profileTypeIDFor = %q, %v; want %q", id, err, cpu)
	}
	if _, err := profileTypeIDFor(oq, []string{"memory:alloc_space:bytes:space:bytes"}); err == nil || err.Error() != `this service has no "cpu" profile in the window` {
		t.Errorf("unknown type: err = %v", err)
	}
	oq.Params = nil
	if _, err := profileTypeIDFor(oq, []string{cpu}); err == nil || !strings.Contains(err.Error(), "type") {
		t.Errorf("missing type: err = %v; want one naming the type param", err)
	}
}
