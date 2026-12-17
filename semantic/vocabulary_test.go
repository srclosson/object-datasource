package semantic

import (
	"slices"
	"testing"
)

// The embedded vocabulary loads and holds what the verb layer relies on.
func TestPinnedVocabulary(t *testing.T) {
	v := Pinned()
	if v.Version() != "1.46.0" {
		t.Errorf("version = %q", v.Version())
	}
	m, ok := v.Attribute("http.request.method")
	if !ok || m.Type != "enum" || m.Stability != "stable" || !slices.Contains(m.Members, "GET") {
		t.Errorf("http.request.method = %+v, %v", m, ok)
	}
	if a, ok := v.Attribute("service.name"); !ok || a.Deprecated != nil {
		t.Errorf("service.name = %+v, %v", a, ok)
	}
	cpu, ok := v.Metric("system.cpu.utilization")
	if !ok || cpu.Instrument != "gauge" || cpu.Unit != "1" || !slices.Contains(cpu.Attributes, "cpu.mode") {
		t.Errorf("system.cpu.utilization = %+v, %v", cpu, ok)
	}
}

func TestPinnedRenames(t *testing.T) {
	v := Pinned()
	for old, want := range map[string]string{
		"http.method":         "http.request.method",
		"http.status_code":    "http.response.status_code",
		"http.request.method": "http.request.method", // current: unchanged
		"not.a.semconv.key":   "not.a.semconv.key",   // unknown: unchanged
		"http.target":         "http.target",         // obsoleted without a replacement
	} {
		if got := v.CurrentAttribute(old); got != want {
			t.Errorf("CurrentAttribute(%q) = %q, want %q", old, got, want)
		}
	}
	if got := v.CurrentMetric("cpu.utilization"); got != "system.cpu.utilization" {
		t.Errorf("CurrentMetric(cpu.utilization) = %q", got)
	}
}

func TestTemplateAttributes(t *testing.T) {
	v := New(File{Attributes: map[string]Attribute{
		"http.request.header":     {Type: "template[string[]]"},
		"http.request.header.x":   {Type: "template[string]"}, // a more specific template wins
		"http.request.header.foo": {Type: "string"},           // an exact key wins over any template
	}})
	for key, want := range map[string]string{
		"http.request.header.content-type": "template[string[]]",
		"http.request.header.x.y":          "template[string]",
		"http.request.header.foo":          "string",
	} {
		if a, ok := v.Attribute(key); !ok || a.Type != want {
			t.Errorf("Attribute(%q) = %+v, %v; want type %s", key, a, ok, want)
		}
	}
	for _, key := range []string{"http.request.header.", "http.request.headers"} {
		if _, ok := v.Attribute(key); ok {
			t.Errorf("Attribute(%q) should not match a template", key)
		}
	}
}

func TestRenameChainsAndCycles(t *testing.T) {
	v := New(File{Attributes: map[string]Attribute{
		"a": {Deprecated: &Deprecation{Reason: "renamed", RenamedTo: "b"}},
		"b": {Deprecated: &Deprecation{Reason: "renamed", RenamedTo: "c"}},
		"c": {},
		"x": {Deprecated: &Deprecation{Reason: "renamed", RenamedTo: "y"}},
		"y": {Deprecated: &Deprecation{Reason: "renamed", RenamedTo: "x"}},
	}})
	if got := v.CurrentAttribute("a"); got != "c" {
		t.Errorf("chain: got %q, want c", got)
	}
	if got := v.CurrentAttribute("x"); got != "x" && got != "y" {
		t.Errorf("cycle: got %q", got) // must terminate; either end is acceptable
	}
}
