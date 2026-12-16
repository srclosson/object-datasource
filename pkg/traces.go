package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/tracing"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	model "github.com/jaegertracing/jaeger-idl/model/v1"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/trace"

	"github.com/srclosson/object-datasource/pkg/models"
)

// The traceSearch verb (docs/verbs-layer.md): Jaeger trace search answered from the
// jaeger-clickhouse tables through a Grafana ClickHouse datasource, with finished traces
// kept in the trace cache.

const (
	traceSearchDefaultLimit = 100
	traceSearchMaxLimit     = 500
	// traceSearchFetchTimeout bounds a search's ClickHouse reads and cache writes. The fetch
	// doesn't stop when its caller goes away, so an abandoned cold search still warms the caches
	// and callers sharing its flight still get an answer.
	traceSearchFetchTimeout = 30 * time.Second
)

var (
	traceSearchSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "grafana_object_datasource",
		Name:      "trace_search_seconds",
		Help:      "traceSearch time by stage: index (trace ids), spans (each spans fetch), total (the whole search, cache hits included).",
		Buckets:   []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"stage"})
	spanWindowWidened = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "grafana_object_datasource",
		Name:      "span_window_widened_total",
		Help:      "Traces refetched because they looked cut by the span window, by step: 1, 2 (doublings), unbounded.",
	}, []string{"step"})
)

// chQueryModel is the query a Grafana ClickHouse datasource runs SQL from
func chQueryModel(clickhouseUID, sql string) map[string]any {
	return map[string]any{
		"refId":      "A",
		"datasource": map[string]any{"uid": clickhouseUID, "type": "grafana-clickhouse-datasource"},
		"rawSql":     sql,
		"format":     1,
		"queryType":  "table",
		"editorType": "sql",
	}
}

// parseTraceSearch reads the verb's params; the window is the query's time range
func parseTraceSearch(p map[string]models.VarValue, tr backend.TimeRange) (traceSearch, error) {
	s := traceSearch{Limit: traceSearchDefaultLimit, From: tr.From, To: tr.To}
	for _, svc := range p["services"] {
		if svc != "" {
			s.Services = append(s.Services, svc)
		}
	}
	if len(s.Services) == 0 {
		return s, fmt.Errorf("traceSearch needs at least one service")
	}
	if op := p["operation"]; len(op) > 0 {
		s.Operation = op[0]
	}
	if tags := p["tags"]; len(tags) > 0 && tags[0] != "" {
		if err := json.Unmarshal([]byte(tags[0]), &s.Tags); err != nil {
			return s, fmt.Errorf("traceSearch tags must be a JSON object of strings: %v", err)
		}
	}
	if l := p["limit"]; len(l) > 0 {
		if n, err := strconv.Atoi(l[0]); err == nil {
			s.Limit = min(max(n, 1), traceSearchMaxLimit)
		}
	}
	return s, nil
}

// traceSearchStats feed the verb_run usage event
type traceSearchStats struct {
	indexMs, spansMs                              int64
	total, fromCache, fetched, widened, unbounded int
}

// traceSearchQuery answers the traceSearch verb with one frame, traces: traceID, service and
// trace (Jaeger JSON), newest lastSeen first.
func (d *Datasource) traceSearchQuery(ctx context.Context, orgID int64, oq models.ObjectQuery, q backend.DataQuery, fromAlert bool) backend.DataResponse {
	started := time.Now()
	st, ok := d.settings.TraceStore(oq.Target.UID)
	if !ok {
		return backend.ErrDataResponse(backend.StatusBadRequest, "no trace store for datasource "+oq.Target.UID)
	}
	s, err := parseTraceSearch(oq.Params, q.TimeRange)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	key := map[string]any{"verb": oq.Verb, "target": oq.Target, "params": oq.Params}
	var stats traceSearchStats
	res, outcome, err := d.cache.queryOutcome(ctx, orgID, key, q.TimeRange, d.settings.CacheTTL(models.Metadata{}), fromAlert,
		func(tr backend.TimeRange) (backend.DataResponse, error) {
			// Detached from the caller (values such as the trace span stay), bounded by its own deadline
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceSearchFetchTimeout)
			defer cancel()
			s.From, s.To = tr.From, tr.To
			f, err := d.searchTraces(fctx, orgID, oq.Target.UID, st, s, tr, fromAlert, &stats)
			if err != nil {
				return backend.DataResponse{}, err
			}
			return backend.DataResponse{Frames: data.Frames{f}}, nil
		})
	traceSearchSeconds.WithLabelValues("total").Observe(time.Since(started).Seconds())
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
	}
	if d.settings.UsageEvents {
		latency := time.Since(started).Milliseconds()
		d.usage.emit(map[string]any{
			"event": "verb_run", "org_id": orgID, "verb": oq.Verb, "params": fmt.Sprintf("%v", oq.Params),
			"signal": "[traces]", "target_type": oq.Target.Type, "latency_ms": latency, "from_alert": fromAlert,
			"cache": outcome, "index_ms": stats.indexMs, "spans_ms": stats.spansMs, "traces_total": stats.total,
			"traces_from_cache": stats.fromCache, "traces_fetched": stats.fetched,
			"widened": stats.widened, "unbounded": stats.unbounded,
		})
		backend.Logger.Info("usage event", "org_id", orgID, "verb", oq.Verb, "target_type", oq.Target.Type,
			"latency_ms", latency, "from_alert", fromAlert, "cache", outcome, "index_ms", stats.indexMs, "spans_ms", stats.spansMs,
			"traces_total", stats.total, "traces_from_cache", stats.fromCache, "traces_fetched", stats.fetched,
			"widened", stats.widened, "unbounded", stats.unbounded)
	}
	for _, f := range res.Frames {
		f.RefID = q.RefID
		f.Meta = &data.FrameMeta{Custom: map[string]any{"otel_signal": "traces", "verb": oq.Verb}}
	}
	return res
}

type indexRow struct {
	id, service string
	first, last time.Time
}

// searchTraces runs one search: index ids, the trace cache, then spans for the misses
func (d *Datasource) searchTraces(ctx context.Context, orgID int64, jaegerUID string, st models.TraceStore, s traceSearch,
	tr backend.TimeRange, fromAlert bool, stats *traceSearchStats) (*data.Frame, error) {
	sqlFrames := func(ctx context.Context, sql string) (data.Frames, error) {
		res, err := d.grafana.query(ctx, orgID, chQueryModel(st.ClickHouseUID, sql), tr, fromAlert)
		if err == nil && res.Error != nil {
			err = res.Error
		}
		if err == nil {
			if n := truncationNotice(res.Frames); n != "" {
				err = fmt.Errorf("the ClickHouse answer was truncated (%s)", n)
			}
		}
		return res.Frames, err
	}

	idxCtx, idxSpan := tracing.DefaultTracer().Start(ctx, "traceSearch.index")
	t0 := time.Now()
	rows, err := searchIndex(idxCtx, sqlFrames, st, s)
	stats.indexMs = time.Since(t0).Milliseconds()
	traceSearchSeconds.WithLabelValues("index").Observe(time.Since(t0).Seconds())
	endSpan(idxSpan, err)
	if err != nil {
		return nil, err
	}

	var cached map[string][]byte
	if len(rows) > 0 {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.id
		}
		if cached, err = d.traces.get(ctx, orgID, jaegerUID, ids); err != nil {
			backend.Logger.Warn("Trace cache read failed; fetching every trace", "cache", d.traces.store.Describe(), "error", err)
			cached = nil
		}
	}
	var misses []indexRow
	for _, r := range rows {
		if _, ok := cached[r.id]; !ok {
			misses = append(misses, r)
		}
	}

	fetchSpans := func(ids []string, w spanWindow) (map[string]assembledTrace, error) {
		spCtx, sp := tracing.DefaultTracer().Start(ctx, "traceSearch.spans")
		t0 := time.Now()
		frames, err := sqlFrames(spCtx, spansSQL(st, ids, w))
		stats.spansMs += time.Since(t0).Milliseconds()
		traceSearchSeconds.WithLabelValues("spans").Observe(time.Since(t0).Seconds())
		endSpan(sp, err)
		if err != nil {
			return nil, err
		}
		_, asp := tracing.DefaultTracer().Start(ctx, "traceSearch.assemble")
		got, err := assembleRows(st.Encoding, frames)
		endSpan(asp, err)
		return got, err
	}
	now := time.Now()
	fetched, partial, err := fetchTraces(ctx, st.MaxTraceSpan, misses, now, fetchSpans, stats)
	if err != nil {
		return nil, err
	}
	for id, t := range fetched {
		d.traces.put(ctx, orgID, jaegerUID, t, partial[id], now)
	}

	traceIDs, services, traces := []string{}, []string{}, []string{}
	for _, r := range rows {
		var raw []byte
		if b, ok := cached[r.id]; ok {
			raw = b
			stats.fromCache++
		} else if t, ok := fetched[r.id]; ok {
			raw = t.JSON
			stats.fetched++
		} else {
			continue // in the index, but no spans came back (expired since, say)
		}
		traceIDs, services, traces = append(traceIDs, r.id), append(services, r.service), append(traces, string(raw))
	}
	stats.total = len(traceIDs)
	return data.NewFrame("traces",
		data.NewField("traceID", nil, traceIDs),
		data.NewField("service", nil, services),
		data.NewField("trace", nil, traces)), nil
}

// fetchTraces fetches the missed traces in their first window, then refetches each suspect
// one with its window widened (step 1, then step 2 from step 1's window), then unbounded.
// Only suspect ids go into each refetch; traces still orphaned at the end are partial.
// A trace whose only missing parent is its earliest span's widens Before only, and if the
// parent is still missing after step 2 it is a remote root: complete, never fetched unbounded.
// A trace still in progress (index lastSeen within finishedAge of now) never goes unbounded;
// if still suspect after step 2 it is returned as partial.
func fetchTraces(ctx context.Context, maxSpan time.Duration, misses []indexRow, now time.Time,
	fetch func([]string, spanWindow) (map[string]assembledTrace, error), stats *traceSearchStats) (map[string]assembledTrace, map[string]bool, error) {
	out, partial := map[string]assembledTrace{}, map[string]bool{}
	if len(misses) == 0 {
		return out, partial, nil
	}
	ids := make([]string, len(misses))
	inProgress := map[string]bool{}
	first, last := misses[0].first, misses[0].last
	for i, r := range misses {
		ids[i] = r.id
		inProgress[r.id] = now.Sub(r.last) < finishedAge
		if r.first.Before(first) {
			first = r.first
		}
		if r.last.After(last) {
			last = r.last
		}
	}
	type pending struct {
		w        spanWindow
		s        suspicion
		rootOnly bool // only the earliest span's parent is missing
	}
	// check is a fetched trace's state after a fetch in w: nil when complete
	check := func(t assembledTrace, w spanWindow) *pending {
		s, root := suspect(t, w), rootParentMissing(t)
		if s != (suspicion{}) {
			s.Before = s.Before || root
			return &pending{w, s, false}
		}
		if root {
			return &pending{w, suspicion{Before: true}, true}
		}
		return nil
	}
	w := firstWindow(first, last, maxSpan)
	got, err := fetch(ids, w)
	if err != nil {
		return nil, nil, err
	}
	suspects := map[string]pending{}
	for _, id := range ids {
		if t, ok := got[id]; ok {
			out[id] = t
			if p := check(t, w); p != nil {
				suspects[id] = *p
			}
		}
	}
	if len(suspects) == 0 {
		return out, partial, nil
	}

	_, wsp := tracing.DefaultTracer().Start(ctx, "traceSearch.widen")
	defer wsp.End()
	stats.widened = len(suspects)
	for step := 1; step <= 2 && len(suspects) > 0; step++ {
		// Suspects whose windows widen alike share a fetch; ids stay in index order
		type wkey struct{ from, to int64 }
		groups, windows, keys := map[wkey][]string{}, map[wkey]spanWindow{}, []wkey{}
		for _, id := range ids {
			p, ok := suspects[id]
			if !ok {
				continue
			}
			nw := widen(p.w, p.s, step)
			k := wkey{nw.From.UnixNano(), nw.To.UnixNano()}
			if _, seen := groups[k]; !seen {
				keys = append(keys, k)
				windows[k] = nw
			}
			groups[k] = append(groups[k], id)
		}
		next := map[string]pending{}
		for _, k := range keys {
			group, nw := groups[k], windows[k]
			spanWindowWidened.WithLabelValues(strconv.Itoa(step)).Add(float64(len(group)))
			got, err := fetch(group, nw)
			if err != nil {
				return nil, nil, err
			}
			for _, id := range group {
				if t, ok := got[id]; ok {
					out[id] = t
				}
				if p := check(out[id], nw); p != nil {
					next[id] = *p
				}
			}
		}
		suspects = next
	}
	var rest []string
	for _, id := range ids {
		p, ok := suspects[id]
		switch {
		case !ok || p.rootOnly: // complete, or a remote root
		case inProgress[id]:
			partial[id] = true
		default:
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, partial, nil
	}
	stats.unbounded = len(rest)
	spanWindowWidened.WithLabelValues("unbounded").Add(float64(len(rest)))
	if got, err = fetch(rest, spanWindow{}); err != nil {
		return nil, nil, err
	}
	for _, id := range rest {
		if t, ok := got[id]; ok {
			out[id] = t
		}
		if suspect(out[id], spanWindow{}).Orphan {
			partial[id] = true
		}
	}
	return out, partial, nil
}

// rootParentMissing reports whether the earliest span (first in slice order among equal
// starts, as suspect picks it) has a CHILD_OF parent that isn't among the trace's spans
func rootParentMissing(t assembledTrace) bool {
	earliest := -1
	have := make(map[uint64]bool, len(t.Spans))
	for i, sp := range t.Spans {
		have[uint64(sp.SpanID)] = true
		if earliest < 0 || sp.StartTime.Before(t.Spans[earliest].StartTime) {
			earliest = i
		}
	}
	if earliest < 0 {
		return false
	}
	for _, r := range t.Spans[earliest].References {
		if r.RefType == model.ChildOf && !have[uint64(r.SpanID)] {
			return true
		}
	}
	return false
}

// assembleRows decodes a spans answer into traces keyed by its traceID column, which holds the
// same id the index gave, whatever Jaeger's own rendering of it.
func assembleRows(encoding string, frames data.Frames) (map[string]assembledTrace, error) {
	byID := map[string][]*model.Span{}
	var order []string
	for _, f := range frames {
		idf, _ := f.FieldByName("traceID")
		mf, _ := f.FieldByName("model")
		if idf == nil || mf == nil {
			if f.Rows() == 0 {
				continue
			}
			return nil, fmt.Errorf("the spans query answered without traceID and model columns")
		}
		for i := 0; i < f.Rows(); i++ {
			id, _ := fieldString(idf, i)
			raw, ok := fieldString(mf, i)
			if !ok || id == "" {
				continue
			}
			span, err := decodeSpan(encoding, raw)
			if err != nil {
				return nil, fmt.Errorf("trace %s: %w", id, err)
			}
			if _, seen := byID[id]; !seen {
				order = append(order, id)
			}
			byID[id] = append(byID[id], span)
		}
	}
	out := make(map[string]assembledTrace, len(order))
	for _, id := range order {
		t, err := assembleTrace(byID[id][0].TraceID, byID[id])
		if err != nil {
			return nil, err
		}
		t.TraceID = id
		out[id] = t
	}
	return out, nil
}

// readIndex reads the index answer by column name
// indexSteps are the newest parts of a long window the index is searched in before the whole
// window. A busy service fills its list in the first step, so the index never groups a whole day
// of its spans; each step searches only the services still short of the limit, the whole window
// last (as Jaeger's own search does). A step is skipped when the window is under twice its length.
var indexSteps = []time.Duration{15 * time.Minute, 2 * time.Hour}

// searchIndex lists the search's traces, newest lastSeen first, at most Limit per service
func searchIndex(ctx context.Context, run func(context.Context, string) (data.Frames, error), st models.TraceStore,
	s traceSearch) ([]indexRow, error) {
	pending := make([]string, 0, len(s.Services))
	known := map[string]bool{}
	for _, svc := range s.Services {
		if !known[svc] {
			known[svc] = true
			pending = append(pending, svc)
		}
	}
	seen := map[string]bool{}
	var out []indexRow
	for _, step := range append(append([]time.Duration(nil), indexSteps...), 0) { // 0: the whole window
		part := s
		part.Services = pending
		if step > 0 {
			if s.From.IsZero() || s.To.Sub(s.From) <= 2*step {
				continue
			}
			part.From = s.To.Add(-step)
		}
		frames, err := run(ctx, indexSQL(st, part))
		if err != nil {
			return nil, err
		}
		rows, err := readIndex(frames)
		if err != nil {
			return nil, err
		}
		// A service short of the limit in a step is searched again in the next; its rows here are
		// a subset of the next step's.
		short := map[string]bool{}
		var next []string
		if step > 0 {
			listed := map[string]int{}
			for _, r := range rows {
				listed[r.service]++
			}
			for _, svc := range pending {
				if listed[svc] < s.Limit {
					short[svc] = true
					next = append(next, svc)
				}
			}
		}
		for _, r := range rows {
			if !short[r.service] && !seen[r.id] {
				seen[r.id] = true
				out = append(out, r)
			}
		}
		if pending = next; len(pending) == 0 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].last.After(out[j].last) })
	return out, nil
}

func readIndex(frames data.Frames) ([]indexRow, error) {
	var rows []indexRow
	for _, f := range frames {
		idf, _ := f.FieldByName("traceID")
		sf, _ := f.FieldByName("service")
		ff, _ := f.FieldByName("firstSeen")
		lf, _ := f.FieldByName("lastSeen")
		if idf == nil || sf == nil || ff == nil || lf == nil {
			if f.Rows() == 0 {
				continue
			}
			return nil, fmt.Errorf("the trace index query answered without traceID, service, firstSeen and lastSeen columns")
		}
		for i := 0; i < f.Rows(); i++ {
			id, ok := fieldString(idf, i)
			first, okF := fieldTime(ff, i)
			last, okL := fieldTime(lf, i)
			if !ok || id == "" || !okF || !okL {
				continue
			}
			svc, _ := fieldString(sf, i)
			rows = append(rows, indexRow{id: id, service: svc, first: first, last: last})
		}
	}
	return rows, nil
}

func fieldString(f *data.Field, i int) (string, bool) {
	v, ok := f.ConcreteAt(i)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// fieldTime reads a time as time.Time or as epoch seconds (any int, uint or float), nullable or not
func fieldTime(f *data.Field, i int) (time.Time, bool) {
	v, ok := f.ConcreteAt(i)
	if !ok {
		return time.Time{}, false
	}
	var sec float64
	switch x := v.(type) {
	case time.Time:
		return x, true
	case int8:
		sec = float64(x)
	case int16:
		sec = float64(x)
	case int32:
		sec = float64(x)
	case int64:
		return time.Unix(x, 0), true
	case int:
		return time.Unix(int64(x), 0), true
	case uint8:
		sec = float64(x)
	case uint16:
		sec = float64(x)
	case uint32:
		sec = float64(x)
	case uint64:
		return time.Unix(int64(x), 0), true
	case uint:
		return time.Unix(int64(x), 0), true
	case float32:
		sec = float64(x)
	case float64:
		sec = x
	default:
		return time.Time{}, false
	}
	if math.IsNaN(sec) || math.IsInf(sec, 0) {
		return time.Time{}, false
	}
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9)), true
}

// truncationNotice is the text of a notice saying an answer was cut short, as sqlutil and
// sqlds attach when the SQL row limit is reached; "" when there is none
func truncationNotice(frames data.Frames) string {
	for _, f := range frames {
		if f == nil || f.Meta == nil {
			continue
		}
		for _, n := range f.Meta.Notices {
			text := strings.ToLower(n.Text)
			if n.Severity >= data.NoticeSeverityWarning && (strings.Contains(text, "limit") || strings.Contains(text, "truncat")) {
				return n.Text
			}
		}
	}
	return ""
}

func endSpan(sp trace.Span, err error) {
	if err != nil {
		_ = tracing.Error(sp, err)
	}
	sp.End()
}
