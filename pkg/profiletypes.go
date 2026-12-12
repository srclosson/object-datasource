package main

import "strings"

// Profile types cross the bridge boundary as canonical names; Pyroscope's
// ids (name:sample_type:sample_unit:period_type:period_unit) stay here.

// pyroscopeDialects are the datasource types the profile verbs read.
var pyroscopeDialects = map[string]bool{"grafana-pyroscope-datasource": true}

// profileTypeOrder is the canonical names in display order (CPU first).
var profileTypeOrder = []string{"cpu", "alloc_space", "alloc_objects", "inuse_space", "inuse_objects", "goroutines", "mutex", "block"}

var profileTypeLabels = map[string]string{
	"cpu":           "CPU",
	"alloc_space":   "Allocated memory",
	"alloc_objects": "Allocated objects",
	"inuse_space":   "Memory in use",
	"inuse_objects": "Objects in use",
	"goroutines":    "Goroutines",
	"mutex":         "Lock waits",
	"block":         "Blocking waits",
}

// bySampleType maps the id's sample type (second field) to its canonical
// name; Java/JFR's TLAB allocation samples count as allocations.
var bySampleType = map[string]string{
	"cpu":                       "cpu",
	"alloc_space":               "alloc_space",
	"alloc_in_new_tlab_bytes":   "alloc_space",
	"alloc_objects":             "alloc_objects",
	"alloc_in_new_tlab_objects": "alloc_objects",
	"inuse_space":               "inuse_space",
	"inuse_objects":             "inuse_objects",
	"goroutine":                 "goroutines",
}

// canonicalProfileType names a Pyroscope profile type id canonically. Lock
// and block profiles count only their delay (time waited), not contentions.
func canonicalProfileType(id string) (string, bool) {
	parts := strings.Split(id, ":")
	if len(parts) < 2 {
		return "", false
	}
	if (parts[0] == "mutex" || parts[0] == "block") && parts[1] == "delay" {
		return parts[0], true
	}
	c, ok := bySampleType[parts[1]]
	return c, ok
}

// profileTypeLabel is a canonical type's display label.
func profileTypeLabel(canonical string) string {
	if l, ok := profileTypeLabels[canonical]; ok {
		return l
	}
	return canonical
}

// pickProfileTypeID is the available id behind a canonical name.
func pickProfileTypeID(canonical string, available []string) (string, bool) {
	for _, id := range available {
		if c, ok := canonicalProfileType(id); ok && c == canonical {
			return id, true
		}
	}
	return "", false
}
