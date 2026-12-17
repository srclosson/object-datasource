package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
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
// datasource type. Types outside the map (testdata, …; jaeger has its own applyJaegerFilters) are
// NOT compiled: calls carrying filters to them ignore the filters, at debug
// log level, rather than corrupting or failing panels that don't need them.
func canCompileFilters(dsType string) bool {
	_, ok := dialectOf(dsType)
	return ok
}

// dialectOf is the one place a datasource type maps to a query dialect:
// filter compilation, multi-value variable formatting and the verb layer
// all read it, so a type added to the maps above reaches all three.
func dialectOf(dsType string) (string, bool) {
	switch {
	case promqlDialects[dsType]:
		return "promql", true
	case lokiDialects[dsType]:
		return "loki", true
	default:
		return "", false
	}
}

// compileFilters compiles canonical filters into one dialect fragment.
// Label-match fragments are "inside braces" (joined with ", ", per the
// marker convention {sel${__filters:raw}}); line-filter fragments are
// appended after the selector (each self-prefixed with " |=", per
// {sel}${__filters:raw}). Mixing the two kinds is an error: no link
// template can host both, and silent mixing would corrupt the query.
func compileFilters(dsType string, filters []models.Filter, overrides map[string]map[string]string) (string, error) {
	dialect, ok := dialectOf(dsType)
	if len(filters) == 0 || !ok {
		return "", nil
	}
	parts := make([]string, 0, len(filters))
	labelCount, lineCount := 0, 0
	for _, f := range filters {
		m, isLine, err := compileFilter(dialect, f, overrides)
		if err != nil {
			return "", fmt.Errorf("filter %s%s%s: %w", f.Key, f.Op, f.Value, err)
		}
		if isLine {
			lineCount++
			parts = append(parts, " |"+m)
		} else {
			labelCount++
			parts = append(parts, m)
		}
	}
	if labelCount > 0 && lineCount > 0 {
		return "", fmt.Errorf("filters mix label matchers (inside braces) with line filters (after the selector); split them across ops whose markers match")
	}
	if lineCount > 0 && len(parts) > 1 {
		return " " + strings.Join(parts, " |"), nil
	}
	if lineCount == 1 {
		return parts[0], nil
	}
	return ", " + strings.Join(parts, ", "), nil
}

// compileFilter compiles one canonical filter into one matcher string; the
// second return marks a line-filter fragment ("|=", appended after the
// stream selector rather than inside its braces).
func compileFilter(dialect string, f models.Filter, overrides map[string]map[string]string) (string, bool, error) {
	// trace.id (and its raw alias): log records carry trace ids in their
	// content and metadata, not as stream labels — Loki correlates with a
	// line filter, so a Logs op writes {service_name="${service}"}${__filters:raw}
	// and a trace.id filter yields {service_name="x"} |= "abc".
	if dialect == "loki" && (f.Key == "trace.id" || f.Key == "trace_id") {
		escaped := escapeLiteral(f.Value)
		switch f.Op {
		case "=":
			return `= "` + escaped + `"`, true, nil
		case "!=":
			return `!= "` + escaped + `"`, true, nil
		default:
			return "", false, fmt.Errorf("trace.id with operator %q is not mapped for Loki", f.Op)
		}
	}
	// status.code is a whole-matcher key: its mapping depends on the dialect
	// and cannot be assembled as label+op+value.
	if f.Key == "status.code" {
		m, err := compileStatus(dialect, f, overrides)
		return m, false, err
	}
	label := dialectLabel(f.Key)
	switch f.Op {
	case "=", "!=":
		return label + f.Op + `"` + escapeLiteral(f.Value) + `"`, false, nil
	case "=~", "!~":
		if _, err := regexp.Compile(f.Value); err != nil {
			return "", false, fmt.Errorf("value is not a valid regex: %w", err)
		}
		return label + f.Op + `"` + escapeLiteral(f.Value) + `"`, false, nil
	default:
		return "", false, fmt.Errorf("unsupported operator %q", f.Op)
	}
}

// compileStatus maps the canonical status.code filter per dialect: the span
// metrics' span_status label for the Prometheus family, severity_text for
// Loki (the built-in mappings), overridden per fleet by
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

// dialectLabel maps one canonical (OpenTelemetry-style, dotted) key to the
// dialect's label: dots become underscores, matching how span-metrics
// generators name their dimensions (service.name -> service_name).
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

// tokenMarker is the provisioning-safe filter marker (marker contract v2):
// a literal token that Grafana's provisioning loader keeps verbatim, where
// every ${...} would be env-expanded away at pod start. The bridge replaces
// the token with the compiled fragment after variable interpolation. Returns
// the first occurrence inside the model, or "" when absent.
const tokenFilters = "@@FILTERS@@"

func tokenMarker(model map[string]any) string {
	found := ""
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if found == "" && strings.Contains(t, tokenFilters) {
				found = tokenFilters
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	for _, v := range model {
		walk(v)
	}
	return found
}

// replaceToken substitutes the token marker in every model string. One pass;
// fragments never contain the token themselves.
func replaceToken(model map[string]any, token, fragment string) {
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			return strings.ReplaceAll(t, token, fragment)
		case map[string]any:
			for k, e := range t {
				t[k] = walk(e)
			}
		case []any:
			for i, e := range t {
				t[i] = walk(e)
			}
		}
		return v
	}
	for k, v := range model {
		if k == "datasource" || k == "refId" {
			continue
		}
		model[k] = walk(v)
	}
}

// applyJaegerFilters merges canonical filters into a Jaeger search query's
// own fields: span.name sets "operation"; status.code=error and any other key
// with "=" and a dot (a dotted canonical key; an underscored label is reported not applied) become entries of "tags", a JSON object STRING whose values are all
// strings (Jaeger 400s on {"error":true}). Jaeger applies only equality, so
// every other filter is returned as not applied for the caller to report.
// trace.id/trace_id are skipped silently: the split view opens that trace
// directly. For duplicate "=" filters on one key the last wins. Tags are built
// with a JSON encoder, never by concatenation.
func applyJaegerFilters(model map[string]any, filters []models.Filter) (notApplied []models.Filter, err error) {
	tags := map[string]string{}
	if s, ok := model["tags"].(string); ok && strings.TrimSpace(s) != "" {
		parsed, err := parseJaegerTags(s)
		if err != nil {
			return nil, fmt.Errorf("the link's tags is not logfmt (key=value ...): %w", err)
		}
		tags = parsed
	}
	tagsChanged := false
	for _, f := range filters {
		if f.Key == "trace.id" || f.Key == "trace_id" {
			continue
		}
		if f.Op != "=" {
			notApplied = append(notApplied, f)
			continue
		}
		switch f.Key {
		case "span.name":
			model["operation"] = f.Value
		case "status.code":
			if f.Value != "error" {
				notApplied = append(notApplied, f)
				continue
			}
			tags["error"] = "true"
			tagsChanged = true
		default:
			// Only dotted canonical keys are span tags; an underscored label
			// (span_kind, k8s_*) matches nothing in Jaeger and would empty the list.
			if !strings.Contains(f.Key, ".") {
				notApplied = append(notApplied, f)
				continue
			}
			tags[f.Key] = f.Value
			tagsChanged = true
		}
	}
	if tagsChanged {
		model["tags"] = formatJaegerTags(tags)
	}
	return notApplied, nil
}

// formatJaegerTags writes tags the way Grafana's Jaeger datasource reads its
// `tags` field: logfmt, `key=value` pairs separated by spaces, sorted by key so
// the query text is stable. A JSON object there is silently ignored by Grafana
// and the search runs unfiltered.
func formatJaegerTags(tags map[string]string) string {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+logfmtValue(tags[k]))
	}
	return strings.Join(parts, " ")
}

func logfmtValue(v string) string {
	if v == "" || strings.ContainsAny(v, " =\"\\") || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return strconv.Quote(v)
	}
	return v
}

// parseJaegerTags reads a link's stored tags: logfmt, or a JSON object of
// strings (links written before tags moved to logfmt).
func parseJaegerTags(s string) (map[string]string, error) {
	s = strings.TrimSpace(s)
	out := map[string]string{}
	if strings.HasPrefix(s, "{") {
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	for i := 0; i < len(s); {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i >= len(s) {
			break
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			return nil, fmt.Errorf("expected key=value at %q", s[i:])
		}
		key := s[i : i+eq]
		if strings.ContainsAny(key, " \"") {
			return nil, fmt.Errorf("bad key %q", key)
		}
		i += eq + 1
		if i < len(s) && s[i] == '"' {
			end := i + 1
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				return nil, fmt.Errorf("unterminated quote in %q", s[i:])
			}
			v, err := strconv.Unquote(s[i : end+1])
			if err != nil {
				return nil, err
			}
			out[key] = v
			i = end + 1
		} else {
			end := strings.IndexByte(s[i:], ' ')
			if end < 0 {
				end = len(s) - i
			}
			out[key] = s[i : i+end]
			i += end
		}
	}
	return out, nil
}

// jaegerNotice is the frame notice text for filters a Jaeger search can't apply.
func jaegerNotice(notApplied []models.Filter) string {
	parts := make([]string, len(notApplied))
	for i, f := range notApplied {
		parts[i] = f.Key + " " + f.Op + " " + f.Value
	}
	return fmt.Sprintf("%d filter(s) can't apply to trace search: %s", len(notApplied), strings.Join(parts, ", "))
}
