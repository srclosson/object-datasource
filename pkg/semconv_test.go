package main

import (
	"strings"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
	"github.com/srclosson/object-datasource/semantic"
)

var testVocab = semantic.New(semantic.File{Semconv: "9.9.9", Attributes: map[string]semantic.Attribute{
	"http.request.method": {Type: "enum"},
	"http.method":         {Type: "string", Deprecated: &semantic.Deprecation{Reason: "renamed", RenamedTo: "http.request.method"}},
	"http.target":         {Type: "string", Deprecated: &semantic.Deprecation{Reason: "obsoleted", Note: "Split to url.path and url.query."}},
	"http.request.header": {Type: "template[string[]]", Deprecated: &semantic.Deprecation{Reason: "uncategorized"}},
}})

func noticeTexts(ns []data.Notice) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		if n.Severity != data.NoticeSeverityInfo {
			out[i] = "not info: "
		}
		out[i] += n.Text
	}
	return out
}

func TestSemconvNotices(t *testing.T) {
	oq := models.ObjectQuery{
		Filters: []models.Filter{
			{Key: "http.method", Op: "=", Value: "GET"},
			{Key: "http.method", Op: "!=", Value: "PUT"}, // one notice per key
			{Key: "http.request.method", Op: "=", Value: "GET"},
			{Key: "service.name", Op: "=", Value: "cart"},    // unknown to this vocabulary
			{Key: "parsed:http.method", Op: "=", Value: "x"}, // a parsed field, not canonical
		},
		Params: map[string]models.VarValue{"by": {"http.target, service_name"}},
	}
	got := noticeTexts(semconvNotices(testVocab, oq))
	want := []string{
		`"http.method" is deprecated in OpenTelemetry semantic conventions 9.9.9; it was renamed to "http.request.method"`,
		`"http.target" is deprecated in OpenTelemetry semantic conventions 9.9.9: Split to url.path and url.query.`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("notices:\n got %q\nwant %q", got, want)
	}
	// Template keys resolve through their template attribute
	got = noticeTexts(semconvNotices(testVocab, models.ObjectQuery{Filters: []models.Filter{{Key: "http.request.header.x-id", Op: "=", Value: "1"}}}))
	if len(got) != 1 || !strings.HasPrefix(got[0], `"http.request.header.x-id" is deprecated`) {
		t.Errorf("template notice: %q", got)
	}
	if ns := semconvNotices(testVocab, models.ObjectQuery{}); len(ns) != 0 {
		t.Errorf("no keys, want no notices: %v", ns)
	}
}

// The hand-written canonical-key tables must not use keys the pinned semantic
// conventions deprecate: a regeneration that deprecates one fails here.
func TestCanonicalTablesUseCurrentKeys(t *testing.T) {
	v := semantic.Pinned()
	for key := range lokiLogLabels {
		if a, ok := v.Attribute(key); ok && a.Deprecated != nil {
			t.Errorf("lokiLogLabels uses %q, deprecated in semconv %s (now %q)", key, v.Version(), v.CurrentAttribute(key))
		}
	}
	for _, key := range []string{"service.name", "status.code", "trace.id", "k8s.pod.name"} {
		if a, ok := v.Attribute(key); ok && a.Deprecated != nil {
			t.Errorf("filter layer special-cases %q, deprecated in semconv %s", key, v.Version())
		}
	}
}

// A verb query with a deprecated filter key comes back with the notice on its
// frames, once, also when the second run is served from the cache.
func TestQueryCarriesSemconvNotices(t *testing.T) {
	g := newFakeGrafana(t)
	ds := newTestDatasource(t, g.URL+"/", testToken, testLinks)
	query := `{"verb": "services", "target": {"uid": "prom", "type": "prometheus"},
		"filters": [{"key": "http.method", "op": "=", "value": "GET"}]}`
	for run := 1; run <= 2; run++ {
		res := runQuery(t, ds, "A", query)
		if res.Error != nil {
			t.Fatalf("run %d: %v", run, res.Error)
		}
		if len(res.Frames) == 0 || res.Frames[0].Meta == nil {
			t.Fatalf("run %d: no frames with meta", run)
		}
		var hits int
		for _, n := range res.Frames[0].Meta.Notices {
			if strings.Contains(n.Text, `"http.method" is deprecated`) && strings.Contains(n.Text, `"http.request.method"`) {
				hits++
			}
		}
		if hits != 1 {
			t.Errorf("run %d: want the http.method notice once, got %d in %+v", run, hits, res.Frames[0].Meta.Notices)
		}
	}
}
