package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/srclosson/object-datasource/pkg/models"
)

// The marker a link's query carries where compiled filters are injected. Callers'
// canonical filters become one dialect fragment here; the link author decides where
// it goes — exactly once, per docs (app-drilldown/docs/query-bridge.md, Δ1).
const filtersMarker = "${__filters:raw}"

// Prometheus-family datasource types, all compiled as PromQL label matchers.
// VictoriaMetrics runs the prometheus datasource type in Grafana; the extra
// aliases exist for its own datasource plugins.
var promqlDialects = map[string]bool{
	"prometheus":                         true,
	"victoriametrics":                    true,
	"grafana-victoriametrics-datasource": true,
}

// lokiDialects compile canonical filters as LogQL stream-selector matchers.
var lokiDialects = map[string]bool{
	"loki": true,
}

// canCompileFilters reports whether canonical filters have meaning for this
// datasource type. Types outside the map (testdata, jaeger for now, …) are
// NOT compiled: calls carrying filters to them ignore the filters, at debug
// log level, rather than corrupting or failing panels that don't need them.
func canCompileFilters(dsType string) bool {
	return promqlDialects[dsType] || lokiDialects[dsType]
}

// compileFilters compiles canonical filters into one dialect fragment. The
// fragment is either empty (no filters) or begins with ", " — so a link model
// can write: {service_name="${service}"${__filters:raw}}
func compileFilters(dsType string, filters []models.Filter, overrides map[string]map[string]string) (string, error) {
	if len(filters) == 0 || !canCompileFilters(dsType) {
		return "", nil
	}
	dialect := "loki"
	if promqlDialects[dsType] {
		dialect = "promql"
	}
	parts := make([]string, 0, len(filters))
	for _, f := range filters {
		m, err := compileFilter(dialect, f, overrides)
		if err != nil {
			return "", fmt.Errorf("filter %s%s%s: %w", f.Key, f.Op, f.Value, err)
		}
		parts = append(parts, m)
	}
	return ", " + strings.Join(parts, ", "), nil
}

// compileFilter compiles one canonical filter into one matcher string.
func compileFilter(dialect string, f models.Filter, overrides map[string]map[string]string) (string, error) {
	// status.code is a whole-matcher key: its mapping depends on the dialect
	// and cannot be assembled as label+op+value.
	if f.Key == "status.code" {
		return compileStatus(dialect, f, overrides)
	}
	label := dialectLabel(f.Key)
	switch f.Op {
	case "=", "!=":
		return label + f.Op + `"` + escapeLiteral(f.Value) + `"`, nil
	case "=~", "!~":
		if _, err := regexp.Compile(f.Value); err != nil {
			return "", fmt.Errorf("value is not a valid regex: %w", err)
		}
		return label + f.Op + `"` + escapeLiteral(f.Value) + `"`, nil
	default:
		return "", fmt.Errorf("unsupported operator %q", f.Op)
	}
}

// compileStatus maps the canonical status.code filter per dialect: the span
// metrics' span_status label for the Prometheus family, severity_text for
// Loki (semantic-contract §5's built-in mappings), overridden per fleet by
// the bridge datasource's jsonData.statusMapping fragments when provided
// (written by the inventory generator from the fleet's recorded facts; a
// fragment is a whole matcher, used verbatim for '=' and negated to '!='
// for the inverse).
func compileStatus(dialect string, f models.Filter, overrides map[string]map[string]string) (string, error) {
	if fragment, ok := overrides[dialect][f.Value]; ok {
		if f.Op == "!=" {
			if i := strings.Index(fragment, "="); i >= 0 {
				fragment = fragment[:i] + "!" + fragment[i:]
			} else {
				return "", fmt.Errorf("status override for %s/%q has no operator to negate", dialect, f.Value)
			}
		}
		return fragment, nil
	}
	switch dialect {
	case "promql":
		switch f.Value {
		case "error":
			return `span_status` + f.Op + `"2"`, nil
		case "ok":
			return `span_status` + f.Op + `"1"`, nil
		default:
			return "", fmt.Errorf("status.code value %q has no span_status mapping", f.Value)
		}
	case "loki":
		if f.Op != "=" {
			return "", fmt.Errorf("status.code with operator %q is not mapped for Loki yet", f.Op)
		}
		switch f.Value {
		case "error":
			return `severity_text=~"` + lokiErrorSeverityRegex + `"`, nil
		default:
			return "", fmt.Errorf("status.code value %q has no severity mapping yet", f.Value)
		}
	default:
		return "", fmt.Errorf("no status.code mapping for dialect %q", dialect)
	}
}

// lokiErrorSeverityRegex matches the error class of severity_text. TODO(Δ1.1):
// pin the Loki severity label per deployment (severity_text vs severity_level)
// once the real Loki labeling is wired.
const lokiErrorSeverityRegex = `(?i)error`

// dialectLabel maps one canonical key to the dialect's label, owning the
// semantic contract's translation table (app-drilldown/docs/semantic-contract.md §5):
// dotted keys label as underscored dimensions, per contract §4's spanmetrics
// dimension allowlist.
func dialectLabel(key string) string {
	return strings.ReplaceAll(key, ".", "_")
}

// escapeLiteral escapes a value inside a quoted PromQL/LogQL literal: this is
// the per-dialect escaping rule (kubernetes-drilldown CONTRACTS convention:
// each builder escapes for its own dialect; raw input is never concatenated).
func escapeLiteral(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	return strings.ReplaceAll(v, `"`, `\"`)
}

// mergeVars returns a new variable map joining two, without mutating either;
// callers' dashboard variables and the compiled ${__filters} coexist.
func mergeVars(a, b map[string]models.VarValue) map[string]models.VarValue {
	out := make(map[string]models.VarValue, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// requireFiltersMarker returns an error when a dialect that compiles filters
// is given filters but the link's query has nowhere to put them — silently
// dropping a drill's filter would corrupt the semantics of the result.
func requireFiltersMarker(model map[string]any) error {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case string:
			return strings.Contains(t, filtersMarker)
		case map[string]any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		case []any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	if walk(model) {
		return nil
	}
	return fmt.Errorf("the query carries canonical filters but the link's query has no %s marker to inject them into", filtersMarker)
}
