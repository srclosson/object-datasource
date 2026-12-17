package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/srclosson/object-datasource/semantic"
)

// A small model in the registry's shapes: an enum, a template, a deprecated
// rename, an obsoleted key, an old free-text deprecation, a non-registry group
// (skipped), and metrics with refs and an inline attribute.
var fixture = map[string][]byte{
	"model/http/registry.yaml": []byte(`
groups:
  - id: registry.http
    type: attribute_group
    brief: HTTP.
    attributes:
      - id: http.request.method
        stability: stable
        brief: >
          HTTP request
          method.
        type:
          members:
            - id: get
              value: "GET"
            - id: other
              value: "_OTHER"
      - id: http.request.header
        stability: stable
        type: template[string[]]
        brief: Request headers.
      - id: http.response.status_code
        stability: stable
        type: int
        brief: Status code.
`),
	"model/http/deprecated/registry-deprecated.yaml": []byte(`
groups:
  - id: registry.http.deprecated
    type: attribute_group
    brief: Deprecated HTTP.
    attributes:
      - id: http.method
        type: string
        brief: Deprecated.
        deprecated:
          reason: renamed
          renamed_to: http.request.method
      - id: http.target
        type: string
        brief: Deprecated.
        deprecated:
          reason: obsoleted
          note: Split to url.path and url.query.
      - id: http.old
        type: string
        brief: Deprecated.
        deprecated: "Use something else."
`),
	"model/http/spans.yaml": []byte(`
groups:
  - id: span.http.client
    type: span
    brief: Not a registry group.
    attributes:
      - ref: http.request.method
  - id: attributes.http.common
    type: attribute_group
    brief: Not a registry group either.
    attributes:
      - id: http.inline.only
        type: string
        brief: Skipped.
`),
	"model/system/metrics.yaml": []byte(`
groups:
  - id: metric.system.cpu.utilization
    type: metric
    metric_name: system.cpu.utilization
    stability: development
    brief: "CPU utilization."
    instrument: gauge
    unit: "1"
    attributes:
      - ref: cpu.mode
      - ref: cpu.logical_number
      - ref: cpu.mode
  - id: metric.cpu.utilization
    type: metric
    metric_name: cpu.utilization
    brief: "Deprecated."
    instrument: gauge
    unit: "1"
    deprecated:
      reason: renamed
      renamed_to: system.cpu.utilization
`),
	"model/manifest.yaml": []byte("name: semconv\n"),
}

func TestParseModel(t *testing.T) {
	attrs, metrics, err := parseModel(fixture)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]semantic.Attribute{
		"http.request.method":       {Type: "enum", Brief: "HTTP request method.", Stability: "stable", Members: []string{"GET", "_OTHER"}},
		"http.request.header":       {Type: "template[string[]]", Brief: "Request headers.", Stability: "stable"},
		"http.response.status_code": {Type: "int", Brief: "Status code.", Stability: "stable"},
		"http.method": {Type: "string", Brief: "Deprecated.",
			Deprecated: &semantic.Deprecation{Reason: "renamed", RenamedTo: "http.request.method"}},
		"http.target": {Type: "string", Brief: "Deprecated.",
			Deprecated: &semantic.Deprecation{Reason: "obsoleted", Note: "Split to url.path and url.query."}},
		"http.old": {Type: "string", Brief: "Deprecated.",
			Deprecated: &semantic.Deprecation{Reason: "uncategorized", Note: "Use something else."}},
	}
	if !reflect.DeepEqual(attrs, want) {
		t.Errorf("attributes:\n got %+v\nwant %+v", attrs, want)
	}
	wantMetrics := map[string]semantic.Metric{
		"system.cpu.utilization": {Instrument: "gauge", Unit: "1", Brief: "CPU utilization.", Stability: "development",
			Attributes: []string{"cpu.logical_number", "cpu.mode"}},
		"cpu.utilization": {Instrument: "gauge", Unit: "1", Brief: "Deprecated.",
			Deprecated: &semantic.Deprecation{Reason: "renamed", RenamedTo: "system.cpu.utilization"}},
	}
	if !reflect.DeepEqual(metrics, wantMetrics) {
		t.Errorf("metrics:\n got %+v\nwant %+v", metrics, wantMetrics)
	}
}

func TestParseModelRejectsDuplicates(t *testing.T) {
	files := map[string][]byte{
		"model/a.yaml": []byte("groups:\n  - id: registry.a\n    type: attribute_group\n    attributes:\n      - id: k\n        type: string\n"),
		"model/b.yaml": []byte("groups:\n  - id: registry.b\n    type: attribute_group\n    attributes:\n      - id: k\n        type: string\n"),
	}
	if _, _, err := parseModel(files); err == nil || !strings.Contains(err.Error(), "already defined") {
		t.Errorf("want a duplicate error, got %v", err)
	}
	if _, _, err := parseModel(map[string][]byte{"model/manifest.yaml": []byte("name: x\n")}); err == nil {
		t.Error("want an error for a model with no registry attributes")
	}
}

func TestModelFiles(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{
		"semantic-conventions-1.46.0/model/http/registry.yaml": "groups: []\n",
		"semantic-conventions-1.46.0/docs/http.yaml":           "not model\n",
		"semantic-conventions-1.46.0/model/README.md":          "not yaml\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	files, err := modelFiles(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || string(files["model/http/registry.yaml"]) != "groups: []\n" {
		t.Errorf("files = %v", files)
	}
}

func TestCheckPin(t *testing.T) {
	out := filepath.Join(t.TempDir(), "semconv.json")
	if err := checkPin(out, "1.46.0", "aaa"); err != nil {
		t.Errorf("no previous file: %v", err)
	}
	if err := os.WriteFile(out, []byte(`{"semconv":"1.46.0","sha256":"aaa"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkPin(out, "1.46.0", "aaa"); err != nil {
		t.Errorf("same hash: %v", err)
	}
	if err := checkPin(out, "1.46.0", "bbb"); err == nil {
		t.Error("same version, different hash: want an error")
	}
	if err := checkPin(out, "1.47.0", "bbb"); err != nil {
		t.Errorf("a new version may have a new hash: %v", err)
	}
}
