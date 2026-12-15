package main

import (
	"strings"
	"testing"

	"github.com/srclosson/object-datasource/pkg/models"
)

// Table-driven per the kubernetes-drilldown CONTRACTS convention: every
// canonical filter × dialect × operator is pinned as an exact expected string.
func TestCompileFilters(t *testing.T) {
	cases := []struct {
		name    string
		dsType  string
		filters []models.Filter
		want    string
		wantErr string
	}{
		{
			name:    "no filters compiles to nothing",
			dsType:  "prometheus",
			filters: nil,
			want:    "",
		},
		{
			name:    "unsupported dialect ignores filters",
			dsType:  "grafana-testdata-datasource",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "error"}},
			want:    "",
		},
		{
			name:    "errors only on prometheus",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "error"}},
			want:    `, span_status="2"`,
		},
		{
			name:    "not-errors on prometheus",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "status.code", Op: "!=", Value: "error"}},
			want:    `, span_status!="2"`,
		},
		{
			name:    "ok on prometheus",
			dsType:  "victoriametrics",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "ok"}},
			want:    `, span_status="1"`,
		},
		{
			name:    "unknown status value errors",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "wobbly"}},
			wantErr: `status.code value "wobbly" has no span_status mapping`,
		},
		{
			name:    "errors only on loki",
			dsType:  "loki",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "error"}},
			want:    `, severity_text=~"(?i)error"`,
		},
		{
			name:    "dotted keys underscore for promql",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "http.route", Op: "=", Value: "/api/v1/pay"}},
			want:    `, http_route="/api/v1/pay"`,
		},
		{
			name:    "dotted keys underscore for logql",
			dsType:  "loki",
			filters: []models.Filter{{Key: "service.name", Op: "=~", Value: "payments-.*"}},
			want:    `, service_name=~"payments-.*"`,
		},
		{
			name:    "literal values escape quotes and backslashes",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "env", Op: "=", Value: `bad"q\`}},
			want:    `, env="bad\"q\\"`,
		},
		{
			name:   "several filters join with a comma-space prefix",
			dsType: "prometheus",
			filters: []models.Filter{
				{Key: "status.code", Op: "=", Value: "error"},
				{Key: "http.route", Op: "=", Value: "/x"},
			},
			want: `, span_status="2", http_route="/x"`,
		},
		{
			name:    "regex op validates the value",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "http.route", Op: "=~", Value: "/["}},
			wantErr: "value is not a valid regex",
		},
		{
			name:    "unknown operator errors",
			dsType:  "prometheus",
			filters: []models.Filter{{Key: "env", Op: "=>", Value: "x"}},
			wantErr: `unsupported operator "=>"`,
		},
		{
			name:    "loki refuses non-error status for now",
			dsType:  "loki",
			filters: []models.Filter{{Key: "status.code", Op: "=", Value: "ok"}},
			wantErr: "has no severity mapping",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compileFilters(tc.dsType, tc.filters, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v (fragment %q)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLineFiltersRejectMixing(t *testing.T) {
	_, err := compileFilters("loki", []models.Filter{
		{Key: "status.level", Op: "=", Value: "x"},
		{Key: "trace.id", Op: "=", Value: "abc"},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "mix label matchers") {
		t.Fatalf("mixed fragments: got %q err %v", "", err)
	}
}

func TestTraceIdLineFilters(t *testing.T) {
	// Log records carry trace ids in content/metadata, not stream labels:
	// the canonical trace.id filter compiles to a line filter appended
	// after the stream selector (the drawer's span-correlated logs ride it).
	frag, err := compileFilters("loki", []models.Filter{{Key: "trace.id", Op: "=", Value: "abc123"}}, nil)
	if err != nil || frag != ` |= "abc123"` {
		t.Fatalf("trace.id '=': got %q err %v", frag, err)
	}
	frag, err = compileFilters("loki", []models.Filter{{Key: "trace_id", Op: "=", Value: `a"b`}}, nil)
	if err != nil || frag != ` |= "a\"b"` {
		t.Fatalf("trace_id alias + escaping: got %q err %v", frag, err)
	}
	frag, err = compileFilters("loki", []models.Filter{{Key: "trace.id", Op: "!", Value: "x"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "not mapped") {
		t.Fatalf("unsupported op: got %q err %v", frag, err)
	}
}

func TestFleetStatusOverrides(t *testing.T) {
	// The stephgen fleet's recorded facts: spanmetrics on VictoriaMetrics
	// labels status_code ("STATUS_CODE_ERROR"); Loki labels level ("ERROR").
	overrides := map[string]map[string]string{
		"promql": {"error": `status_code=~"(?i)(status_code_error|error)"`},
		"loki":   {"error": `level=~"ERROR"`},
	}
	frag, err := compileFilters("prometheus", []models.Filter{{Key: "status.code", Op: "=", Value: "error"}}, overrides)
	if err != nil || frag != `, status_code=~"(?i)(status_code_error|error)"` {
		t.Fatalf("promql override: got %q err %v", frag, err)
	}
	frag, err = compileFilters("prometheus", []models.Filter{{Key: "status.code", Op: "!=", Value: "error"}}, overrides)
	if err != nil || frag != `, status_code!=~"(?i)(status_code_error|error)"` {
		t.Fatalf("promql negated override: got %q err %v", frag, err)
	}
	frag, err = compileFilters("loki", []models.Filter{{Key: "status.code", Op: "=", Value: "error"}}, overrides)
	if err != nil || frag != `, level=~"ERROR"` {
		t.Fatalf("logql override: got %q err %v", frag, err)
	}
	// Without overrides the built-in contract mappings still apply.
	frag, err = compileFilters("prometheus", []models.Filter{{Key: "status.code", Op: "=", Value: "error"}}, nil)
	if err != nil || frag != `, span_status="2"` {
		t.Fatalf("built-in mapping: got %q err %v", frag, err)
	}
}

// The empty fragment starts with no comma, the non-empty one does, so link
// models can write {service="${service}"${__filters:raw}} — pinned here.
func TestFilterFragmentJoining(t *testing.T) {
	fragment, err := compileFilters("prometheus", []models.Filter{{Key: "http.route", Op: "=", Value: "/x"}}, nil)
	if err != nil || fragment[len(fragment)-1] == ',' {
		t.Fatalf("fragment must not end with a comma, got %q (err %v)", fragment, err)
	}
	empty, err := compileFilters("prometheus", nil, nil)
	if err != nil || empty != "" {
		t.Fatalf("empty filters must compile to exactly %q, got %q (err %v)", "", empty, err)
	}
}

func TestRequireFiltersMarker(t *testing.T) {
	if err := requireFiltersMarker(map[string]any{
		"expr": `sum by (http_route) (rate(traces_span_metrics_calls{service_name="${service}"${__filters:raw}}[${__interval}]))`,
	}); err != nil {
		t.Fatalf("marker present but reported missing: %v", err)
	}
	if err := requireFiltersMarker(map[string]any{
		"expr": `sum(rate(traces_span_metrics_calls{service_name="${service}"}[5m]))`,
	}); err == nil {
		t.Fatal("filters with nowhere to go must fail loudly")
	}
}

// End to end through interpolate: a link model with the marker picks up the
// compiled fragment exactly where the author put it.
func TestFiltersThroughInterpolate(t *testing.T) {
	model := map[string]any{
		"expr": `sum by (http_route) (rate(traces_span_metrics_calls{service_name="${service}"${__filters:raw}}[${__interval}]))`,
	}
	vars := map[string]models.VarValue{
		"service":   {"payments-api"},
		"__filters": {`, span_status="2"`},
	}
	interpolate(model, vars, "prometheus")
	want := `sum by (http_route) (rate(traces_span_metrics_calls{service_name="payments-api", span_status="2"}[${__interval}]))`
	if model["expr"] != want {
		t.Fatalf("interpolated expr:\n got %q\nwant %q", model["expr"], want)
	}
}

// Marker contract v2: the literal @@FILTERS@@ token survives provisioning,
// and the bridge resolves it to the compiled fragment after interpolation.
func TestTokenMarkerFlow(t *testing.T) {
	model := map[string]any{
		"expr": `sum(rate(traces_span_metrics_calls_total{service_name="service-recipes"@@FILTERS@@}[5m]))`,
	}
	if tokenMarker(model) != "@@FILTERS@@" {
		t.Fatal("token not found in model")
	}
	if tokenMarker(map[string]any{"expr": "no marker here"}) != "" {
		t.Fatal("token found where none exists")
	}
	frag, err := compileFilters("prometheus",
		[]models.Filter{{Key: "status.code", Op: "=", Value: "error"}},
		map[string]map[string]string{"promql": {"error": `status_code=~"(?i)(status_code_error|error)"`}})
	if err != nil {
		t.Fatal(err)
	}
	replaceToken(model, tokenMarker(model), frag)
	want := `sum(rate(traces_span_metrics_calls_total{service_name="service-recipes", status_code=~"(?i)(status_code_error|error)"}[5m]))`
	if model["expr"] != want {
		t.Fatalf("token replacement:\n got %q\nwant %q", model["expr"], want)
	}
	// An empty fragment leaves an empty matcher segment — the generator only
	// pairs the token with filterable ops, and empty matcher braces are
	// dropped by the caller-visible flow (traces_span_metrics_calls{} is
	// valid PromQL).
	replaceToken(model, "@@FILTERS@@", "")
	if strings.Contains(model["expr"].(string), "@@FILTERS@@") {
		t.Fatal("token survived an empty-fragment replacement")
	}
}

func jaegerTags(t *testing.T, model map[string]any) map[string]string {
	t.Helper()
	s, ok := model["tags"].(string)
	if !ok {
		t.Fatalf("tags is not a string: %#v", model["tags"])
	}
	out, err := parseJaegerTags(s)
	if err != nil {
		t.Fatalf("tags is not logfmt: %v (%s)", err, s)
	}
	return out
}

// Grafana's Jaeger datasource reads `tags` as logfmt (its Tags box); a JSON
// object is silently ignored and the search runs unfiltered.
func TestJaegerErrorStatusIsLogfmt(t *testing.T) {
	model := map[string]any{}
	if _, err := applyJaegerFilters(model, []models.Filter{{Key: "status.code", Op: "=", Value: "error"}}); err != nil {
		t.Fatal(err)
	}
	if model["tags"] != "error=true" {
		t.Errorf("tags = %q, want error=true", model["tags"])
	}
}

func TestJaegerTagsQuoting(t *testing.T) {
	model := map[string]any{}
	if _, err := applyJaegerFilters(model, []models.Filter{{Key: "http.route", Op: "=", Value: "/a b"}, {Key: "a.k", Op: "=", Value: "x"}}); err != nil {
		t.Fatal(err)
	}
	if model["tags"] != `a.k=x http.route="/a b"` {
		t.Errorf("tags = %q", model["tags"])
	}
}

func TestJaegerExistingLogfmtTagsMerge(t *testing.T) {
	model := map[string]any{"tags": `a=1 b="two words"`}
	if _, err := applyJaegerFilters(model, []models.Filter{{Key: "status.code", Op: "=", Value: "error"}}); err != nil {
		t.Fatal(err)
	}
	got := jaegerTags(t, model)
	if len(got) != 3 || got["a"] != "1" || got["b"] != "two words" || got["error"] != "true" {
		t.Errorf("tags = %v", got)
	}
}

func TestJaegerSpanName(t *testing.T) {
	model := map[string]any{}
	na, err := applyJaegerFilters(model, []models.Filter{{Key: "span.name", Op: "=", Value: "GET /x"}})
	if err != nil || len(na) != 0 {
		t.Fatalf("na=%v err=%v", na, err)
	}
	if model["operation"] != "GET /x" {
		t.Errorf("operation = %v", model["operation"])
	}
}

func TestJaegerErrorStatus(t *testing.T) {
	model := map[string]any{}
	na, err := applyJaegerFilters(model, []models.Filter{{Key: "status.code", Op: "=", Value: "error"}})
	if err != nil || len(na) != 0 {
		t.Fatalf("na=%v err=%v", na, err)
	}
	if got := jaegerTags(t, model); len(got) != 1 || got["error"] != "true" {
		t.Errorf("tags = %v", got)
	}
}

func TestJaegerTagsMerge(t *testing.T) {
	model := map[string]any{"tags": `{"a":"1"}`}
	na, err := applyJaegerFilters(model, []models.Filter{{Key: "http.route", Op: "=", Value: `/o"x`}})
	if err != nil || len(na) != 0 {
		t.Fatalf("na=%v err=%v", na, err)
	}
	got := jaegerTags(t, model)
	if len(got) != 2 || got["a"] != "1" || got["http.route"] != `/o"x` {
		t.Errorf("tags = %v", got)
	}
}

func TestJaegerTagsEscaping(t *testing.T) {
	model := map[string]any{}
	v := "a\\b\"c\nd"
	if _, err := applyJaegerFilters(model, []models.Filter{{Key: "a.k", Op: "=", Value: v}}); err != nil {
		t.Fatal(err)
	}
	if got := jaegerTags(t, model); got["a.k"] != v {
		t.Errorf("round trip = %q", got["a.k"])
	}
}

func TestJaegerLastDuplicateWins(t *testing.T) {
	model := map[string]any{}
	_, _ = applyJaegerFilters(model, []models.Filter{{Key: "a.k", Op: "=", Value: "1"}, {Key: "a.k", Op: "=", Value: "2"}})
	if got := jaegerTags(t, model); got["a.k"] != "2" {
		t.Errorf("tags = %v", got)
	}
}

func TestJaegerNotApplied(t *testing.T) {
	model := map[string]any{}
	fs := []models.Filter{{Key: "http.route", Op: "!=", Value: "/x"}, {Key: "span.name", Op: "=~", Value: "a.*"}}
	na, err := applyJaegerFilters(model, fs)
	if err != nil {
		t.Fatal(err)
	}
	if len(model) != 0 {
		t.Errorf("model changed: %v", model)
	}
	if len(na) != 2 || na[0] != fs[0] || na[1] != fs[1] {
		t.Errorf("notApplied = %v", na)
	}
}

func TestJaegerTraceIDIgnored(t *testing.T) {
	model := map[string]any{}
	na, err := applyJaegerFilters(model, []models.Filter{{Key: "trace.id", Op: "=", Value: "abc"}, {Key: "trace_id", Op: "=", Value: "abc"}})
	if err != nil || len(na) != 0 || len(model) != 0 {
		t.Errorf("na=%v err=%v model=%v", na, err, model)
	}
}

func TestJaegerStatusOk(t *testing.T) {
	model := map[string]any{}
	na, err := applyJaegerFilters(model, []models.Filter{{Key: "status.code", Op: "=", Value: "ok"}})
	if err != nil || len(na) != 1 || len(model) != 0 {
		t.Errorf("na=%v err=%v model=%v", na, err, model)
	}
}

func TestJaegerUnderscoredKeyNotApplied(t *testing.T) {
	model := map[string]any{}
	na, err := applyJaegerFilters(model, []models.Filter{
		{Key: "span_kind", Op: "=", Value: "SPAN_KIND_SERVER"},
		{Key: "http.route", Op: "=", Value: "/x"},
	})
	if err != nil || len(na) != 1 || na[0].Key != "span_kind" {
		t.Fatalf("na=%v err=%v", na, err)
	}
	if model["tags"] != `http.route=/x` {
		t.Errorf("tags = %v", model["tags"])
	}
	only := map[string]any{}
	na, err = applyJaegerFilters(only, []models.Filter{{Key: "span_kind", Op: "=", Value: "SPAN_KIND_SERVER"}})
	if err != nil || len(na) != 1 || len(only) != 0 {
		t.Errorf("na=%v err=%v model=%v", na, err, only)
	}
}
