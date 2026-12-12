package main

import (
	"reflect"
	"testing"

	"github.com/srclosson/object-datasource/pkg/models"
)

func TestProfileSelector(t *testing.T) {
	f := func(k, v string) models.Filter { return models.Filter{Key: k, Op: "=", Value: v} }
	cases := []struct {
		name    string
		in      []models.Filter
		sel     string
		ignored []string
	}{
		{"service only", []models.Filter{f("service.name", "cart")}, `{service_name="cart"}`, []string{}},
		{"with namespace", []models.Filter{f("service.name", "cart"), f("k8s.namespace.name", "shop")}, `{service_name="cart",namespace="shop"}`, []string{}},
		{"unsupported keys reported", []models.Filter{f("service.name", "cart"), f("status.code", "error"), f("http.route", "/x")}, `{service_name="cart"}`, []string{"status.code", "http.route"}},
		{"span name", []models.Filter{f("service.name", "cart"), f("span.name", "GET /x")}, `{service_name="cart",span_name="GET /x"}`, []string{}},
	}
	for _, c := range cases {
		sel, ignored, err := profileSelector(c.in)
		if err != nil || sel != c.sel || !reflect.DeepEqual(ignored, c.ignored) {
			t.Errorf("%s: profileSelector = %q, %v, %v; want %q, %v", c.name, sel, ignored, err, c.sel, c.ignored)
		}
	}
	if _, _, err := profileSelector([]models.Filter{f("k8s.namespace.name", "shop")}); err == nil {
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
