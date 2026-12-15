package main

import "testing"

func TestCanonicalProfileType(t *testing.T) {
	cases := map[string]string{
		"process_cpu:cpu:nanoseconds:cpu:nanoseconds": "cpu",
		"memory:alloc_space:bytes:space:bytes":        "alloc_space",
		"memory:alloc_objects:count:space:bytes":      "alloc_objects",
		"memory:inuse_space:bytes:space:bytes":        "inuse_space",
		"memory:inuse_objects:count:space:bytes":      "inuse_objects",
		"memory:alloc_in_new_tlab_bytes:bytes::":      "alloc_space",
		"memory:alloc_in_new_tlab_objects:count::":    "alloc_objects",
		"goroutine:goroutine:count:goroutine:count":   "goroutines",
		"mutex:delay:nanoseconds:mutex:count":         "mutex",
		"block:delay:nanoseconds:block:count":         "block",
	}
	for id, want := range cases {
		got, ok := canonicalProfileType(id)
		if !ok || got != want {
			t.Errorf("canonicalProfileType(%q) = %q, %v; want %q", id, got, ok, want)
		}
	}
	for _, id := range []string{"mutex:contentions:count:mutex:count", "garbage"} {
		if got, ok := canonicalProfileType(id); ok {
			t.Errorf("canonicalProfileType(%q) = %q; want not ok", id, got)
		}
	}
}

func TestProfileTypeLabel(t *testing.T) {
	cases := map[string]string{"cpu": "CPU", "alloc_space": "Allocated memory", "inuse_space": "Memory in use", "goroutines": "Goroutines"}
	for c, want := range cases {
		if got := profileTypeLabel(c); got != want {
			t.Errorf("profileTypeLabel(%q) = %q; want %q", c, got, want)
		}
	}
}

func TestPickProfileTypeID(t *testing.T) {
	cpu := "process_cpu:cpu:nanoseconds:cpu:nanoseconds"
	got, ok := pickProfileTypeID("cpu", []string{"memory:alloc_space:bytes:space:bytes", cpu})
	if !ok || got != cpu {
		t.Errorf("pickProfileTypeID(cpu) = %q, %v; want %q", got, ok, cpu)
	}
	if got, ok := pickProfileTypeID("block", []string{cpu}); ok || got != "" {
		t.Errorf("pickProfileTypeID(block) = %q, %v; want \"\", false", got, ok)
	}
}

func TestVerbDialectPyroscope(t *testing.T) {
	d, err := verbDialectOf("grafana-pyroscope-datasource")
	if err != nil || d != "pyroscope" {
		t.Errorf("verbDialectOf(pyroscope) = %q, %v", d, err)
	}
}
