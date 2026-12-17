// Package semantic is the canonical vocabulary of the verb and filter layers:
// OpenTelemetry semantic conventions at a pinned version, generated from the
// registry's YAML (docs/verbs-layer.md §10a). The data in generated/ is never
// edited by hand; regenerate it with `mage semantic:generate`.
package semantic

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// File is the generated vocabulary as stored in generated/semconv.json.
type File struct {
	// Semconv is the pinned semantic-conventions version, e.g. "1.46.0".
	Semconv string `json:"semconv"`
	// Source is where the registry was read from, and SHA256 the hash of that
	// archive, so a regeneration of the same version can't silently differ.
	Source     string               `json:"source"`
	SHA256     string               `json:"sha256,omitempty"`
	Attributes map[string]Attribute `json:"attributes"`
	Metrics    map[string]Metric    `json:"metrics"`
}

// Attribute is one registry attribute: a canonical key filters and groupings use.
type Attribute struct {
	// Type is the registry's type: string, int, double, boolean, their arrays
	// (string[]…), enum, or template[…] for keys with a trailing <key> part
	// (http.request.header.<key>).
	Type      string `json:"type"`
	Brief     string `json:"brief,omitempty"`
	Stability string `json:"stability,omitempty"`
	// Members are an enum's well-known values.
	Members    []string     `json:"members,omitempty"`
	Deprecated *Deprecation `json:"deprecated,omitempty"`
}

// Metric is one registry metric.
type Metric struct {
	Instrument string `json:"instrument"`
	Unit       string `json:"unit"`
	Brief      string `json:"brief,omitempty"`
	Stability  string `json:"stability,omitempty"`
	// Attributes are the keys the metric's definition references directly.
	Attributes []string     `json:"attributes,omitempty"`
	Deprecated *Deprecation `json:"deprecated,omitempty"`
}

// Deprecation says why an attribute or metric is deprecated and, for a
// rename, what replaced it.
type Deprecation struct {
	// Reason is the registry's: renamed, obsoleted or uncategorized.
	Reason    string `json:"reason"`
	RenamedTo string `json:"renamedTo,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Vocabulary answers lookups against one File.
type Vocabulary struct {
	file File
	// templates are the template attributes' keys, longest first, so a
	// lookup matches the most specific one.
	templates []string
}

// New indexes a vocabulary file.
func New(f File) *Vocabulary {
	v := &Vocabulary{file: f}
	for k, a := range f.Attributes {
		if strings.HasPrefix(a.Type, "template[") {
			v.templates = append(v.templates, k)
		}
	}
	sort.Slice(v.templates, func(i, j int) bool {
		if len(v.templates[i]) != len(v.templates[j]) {
			return len(v.templates[i]) > len(v.templates[j])
		}
		return v.templates[i] < v.templates[j]
	})
	return v
}

//go:embed generated/semconv.json
var generated []byte

var pinned = sync.OnceValues(func() (*Vocabulary, error) {
	var f File
	if err := json.Unmarshal(generated, &f); err != nil {
		return nil, fmt.Errorf("generated/semconv.json: %w", err)
	}
	if f.Semconv == "" || len(f.Attributes) == 0 {
		return nil, fmt.Errorf("generated/semconv.json has no vocabulary")
	}
	return New(f), nil
})

// Pinned is the vocabulary embedded in this build. Its data is tested, so a
// failure here is a build defect, not a runtime condition.
func Pinned() *Vocabulary {
	v, err := pinned()
	if err != nil {
		panic(err)
	}
	return v
}

// Version is the semantic-conventions version the vocabulary was generated from.
func (v *Vocabulary) Version() string { return v.file.Semconv }

// Attribute looks a canonical key up: an exact registry attribute, or the most
// specific template attribute the key extends (http.request.header.content-type
// is the template http.request.header).
func (v *Vocabulary) Attribute(key string) (Attribute, bool) {
	if a, ok := v.file.Attributes[key]; ok {
		return a, true
	}
	for _, t := range v.templates {
		if strings.HasPrefix(key, t+".") && len(key) > len(t)+1 {
			return v.file.Attributes[t], true
		}
	}
	return Attribute{}, false
}

// Metric looks a canonical metric name up.
func (v *Vocabulary) Metric(name string) (Metric, bool) {
	m, ok := v.file.Metrics[name]
	return m, ok
}

// maxRenames bounds a rename chain, so a cycle in the data can't hang a lookup.
const maxRenames = 10

// CurrentAttribute follows an attribute's renames to the key the pinned
// version uses. It returns the key unchanged when it isn't renamed (current,
// unknown, or deprecated without a replacement).
func (v *Vocabulary) CurrentAttribute(key string) string {
	return follow(key, func(k string) *Deprecation {
		if a, ok := v.file.Attributes[k]; ok {
			return a.Deprecated
		}
		return nil
	})
}

// CurrentMetric follows a metric's renames, like CurrentAttribute.
func (v *Vocabulary) CurrentMetric(name string) string {
	return follow(name, func(n string) *Deprecation {
		if m, ok := v.file.Metrics[n]; ok {
			return m.Deprecated
		}
		return nil
	})
}

func follow(key string, deprecation func(string) *Deprecation) string {
	current := key
	for range maxRenames {
		d := deprecation(current)
		if d == nil || d.RenamedTo == "" || d.RenamedTo == current {
			return current
		}
		current = d.RenamedTo
	}
	return current
}
