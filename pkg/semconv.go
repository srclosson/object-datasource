package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
	"github.com/srclosson/object-datasource/semantic"
)

// semconvNotices tells the caller about canonical keys that the pinned
// OpenTelemetry semantic conventions deprecate: the query's filter keys, and a
// verb's dotted group-by keys. Keys are never rewritten, since the data may
// well be stored under the old name; the notice names the replacement so
// callers can move to it.
func semconvNotices(v *semantic.Vocabulary, oq models.ObjectQuery) []data.Notice {
	keys := map[string]bool{}
	for _, f := range oq.Filters {
		keys[f.Key] = true
	}
	for _, by := range oq.Params["by"] {
		for _, k := range strings.Split(by, ",") {
			// Dotted keys are canonical; underscored ones are a dialect's label names.
			if k = strings.TrimSpace(k); strings.Contains(k, ".") {
				keys[k] = true
			}
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	var notices []data.Notice
	for _, k := range sorted {
		if strings.HasPrefix(k, parsedPrefix) {
			continue
		}
		a, ok := v.Attribute(k)
		if !ok || a.Deprecated == nil {
			continue
		}
		text := fmt.Sprintf("%q is deprecated in OpenTelemetry semantic conventions %s", k, v.Version())
		if current := v.CurrentAttribute(k); current != k {
			text += fmt.Sprintf("; it was renamed to %q", current)
		} else if a.Deprecated.Note != "" {
			text += ": " + a.Deprecated.Note
		}
		notices = append(notices, data.Notice{Severity: data.NoticeSeverityInfo, Text: text})
	}
	return notices
}

// appendNotices adds notices to every frame of a response.
func appendNotices(frames data.Frames, notices []data.Notice) {
	if len(notices) == 0 {
		return
	}
	for _, f := range frames {
		if f != nil {
			f.AppendNotices(notices...)
		}
	}
}
