package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	model "github.com/jaegertracing/jaeger-idl/model/v1"

	"github.com/srclosson/object-datasource/pkg/models"
)

// fakeCH plays the ClickHouse datasource behind Grafana's query API: it answers the index SQL
// with its index rows, and the spans SQL with the spans whose trace id and start time match.
// The fixtures are synthetic.
type fakeCH struct {
	mu    sync.Mutex
	index []fakeIndexRow
	spans []fakeSpan
	sqls  []string
	// epoch sends firstSeen as nullable epoch-second floats and lastSeen as uint32 seconds
	epoch bool
	// hook, when set, runs first on every SQL, outside the lock (it may block)
	hook func(sql string)
	// notice, when set, is attached to the answer of each SQL it is keyed by: "index" or "spans"
	notice map[string]data.Notice
}

type fakeIndexRow struct {
	id, service string
	first, last time.Time
}

type fakeSpan struct {
	traceID string
	start   time.Time
	model   string
}

type tspan struct {
	id, parent uint64
	start      time.Time
	dur        time.Duration
}

var (
	reTraceIDs = regexp.MustCompile(`traceID IN \(([^)]*)\)`)
	reFrom     = regexp.MustCompile(`timestamp >= toDateTime\((\d+)\)`)
	reTo       = regexp.MustCompile(`timestamp <= toDateTime\((\d+)\)`)
	reServices = regexp.MustCompile(`service IN \(([^)]*)\)`)
	reLimitBy  = regexp.MustCompile(`LIMIT (\d+) BY service`)
)

// sqlBounds reads the timestamp bounds of a SQL statement; a missing one is open
func sqlBounds(sql string) (from, to int64) {
	from, to = 0, 1<<62
	if m := reFrom.FindStringSubmatch(sql); m != nil {
		from, _ = strconv.ParseInt(m[1], 10, 64)
	}
	if m := reTo.FindStringSubmatch(sql); m != nil {
		to, _ = strconv.ParseInt(m[1], 10, 64)
	}
	return from, to
}

func (c *fakeCH) respond(m map[string]any) data.Frames {
	sql, _ := m["rawSql"].(string)
	if c.hook != nil {
		c.hook(sql)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sqls = append(c.sqls, sql)
	frames := c.answer(sql)
	kind := "spans"
	if strings.Contains(sql, models.DefaultTraceIndexTable) {
		kind = "index"
	}
	if n, ok := c.notice[kind]; ok {
		for _, f := range frames {
			f.AppendNotices(n)
		}
	}
	return frames
}

func (c *fakeCH) answer(sql string) data.Frames {
	if strings.Contains(sql, models.DefaultTraceIndexTable) {
		var ids, services []string
		var firstT, lastT []time.Time
		var firstE []*float64
		var lastE []uint32
		// Like the real index: rows of the listed services with a span inside the bounds
		from, to := sqlBounds(sql)
		inServices := map[string]bool{}
		if m := reServices.FindStringSubmatch(sql); m != nil {
			for _, q := range strings.Split(m[1], ", ") {
				inServices[strings.Trim(q, "'")] = true
			}
		}
		perService := 1 << 30
		if m := reLimitBy.FindStringSubmatch(sql); m != nil {
			perService, _ = strconv.Atoi(m[1])
		}
		rows := append([]fakeIndexRow(nil), c.index...)
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].last.After(rows[j].last) })
		listed := map[string]int{}
		for _, r := range rows {
			if (len(inServices) > 0 && !inServices[r.service]) || r.last.Unix() < from || r.first.Unix() > to ||
				listed[r.service] >= perService {
				continue
			}
			listed[r.service]++
			ids = append(ids, r.id)
			services = append(services, r.service)
			f := float64(r.first.Unix())
			firstT, firstE = append(firstT, r.first), append(firstE, &f)
			lastT, lastE = append(lastT, r.last), append(lastE, uint32(r.last.Unix()))
		}
		fr := data.NewFrame("", data.NewField("traceID", nil, ids), data.NewField("service", nil, services))
		if c.epoch {
			fr.Fields = append(fr.Fields, data.NewField("firstSeen", nil, firstE), data.NewField("lastSeen", nil, lastE))
		} else {
			fr.Fields = append(fr.Fields, data.NewField("firstSeen", nil, firstT), data.NewField("lastSeen", nil, lastT))
		}
		if len(ids) == 0 {
			fr = data.NewFrame("", data.NewField("traceID", nil, []string{}), data.NewField("service", nil, []string{}),
				data.NewField("firstSeen", nil, []time.Time{}), data.NewField("lastSeen", nil, []time.Time{}))
		}
		return data.Frames{fr}
	}
	want := map[string]bool{}
	if m := reTraceIDs.FindStringSubmatch(sql); m != nil {
		for _, q := range strings.Split(m[1], ", ") {
			want[strings.Trim(q, "'")] = true
		}
	}
	from, to := sqlBounds(sql)
	ids, mods := []string{}, []string{}
	for _, s := range c.spans {
		if want[s.traceID] && s.start.Unix() >= from && s.start.Unix() <= to {
			ids = append(ids, s.traceID)
			mods = append(mods, s.model)
		}
	}
	return data.Frames{data.NewFrame("", data.NewField("traceID", nil, ids), data.NewField("model", nil, mods))}
}

// addTrace stores the spans of a trace and returns its id as jaeger-clickhouse writes it
func (c *fakeCH) addTrace(t *testing.T, tid model.TraceID, service string, spans ...tspan) string {
	t.Helper()
	for _, s := range spans {
		sp := model.Span{TraceID: tid, SpanID: model.NewSpanID(s.id), OperationName: "op", StartTime: s.start,
			Duration: s.dur, Process: model.NewProcess(service, nil)}
		if s.parent != 0 {
			sp.References = []model.SpanRef{model.NewChildOfRef(tid, model.NewSpanID(s.parent))}
		}
		b, err := json.Marshal(sp)
		if err != nil {
			t.Fatal(err)
		}
		c.spans = append(c.spans, fakeSpan{tid.String(), s.start, string(b)})
	}
	return tid.String()
}

// simpleTrace is a root and a child, starting at start, and its index row
func (c *fakeCH) simpleTrace(t *testing.T, n uint64, service string, start time.Time) fakeIndexRow {
	id := c.addTrace(t, model.NewTraceID(1, n), service,
		tspan{id: 1, start: start, dur: 2 * time.Second},
		tspan{id: 2, parent: 1, start: start.Add(time.Second), dur: time.Second})
	return fakeIndexRow{id: id, service: service, first: start, last: start.Add(time.Second)}
}

func (c *fakeCH) setIndex(rows ...fakeIndexRow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.index = rows
}

func (c *fakeCH) recorded(index bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, s := range c.sqls {
		if strings.Contains(s, models.DefaultTraceIndexTable) == index {
			out = append(out, s)
		}
	}
	return out
}

const traceSettings = `{"traceStores":{"jg":{"clickhouseUid":"ch"}}}`

func newTraceTest(t *testing.T) (*Datasource, *fakeCH, *fakeGrafana) {
	t.Helper()
	g := newFakeGrafana(t)
	ch := &fakeCH{}
	g.respond = ch.respond
	return newTestDatasource(t, g.URL, testToken, traceSettings), ch, g
}

func traceQuery(uid string, services ...string) string {
	b, _ := json.Marshal(map[string]any{
		"verb":   "traceSearch",
		"target": map[string]string{"uid": uid, "type": "jaeger"},
		"params": map[string]any{"services": services, "limit": []string{"100"}},
	})
	return string(b)
}

func runTraceSearch(t *testing.T, ds *Datasource, from, to time.Time, query string) backend.DataResponse {
	t.Helper()
	res, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
		PluginContext: backend.PluginContext{OrgID: 2},
		Queries:       []backend.DataQuery{{RefID: "T", JSON: []byte(query), TimeRange: backend.TimeRange{From: from, To: to}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.Responses["T"]
}

// traceRows checks the wire contract and returns the frame's columns
func traceRows(t *testing.T, res backend.DataResponse) (ids, services, traces []string) {
	t.Helper()
	if res.Error != nil {
		t.Fatalf("unexpected error: %v", res.Error)
	}
	if len(res.Frames) != 1 || res.Frames[0].Name != "traces" {
		t.Fatalf("want one frame named traces, got %v", res.Frames)
	}
	f := res.Frames[0]
	if len(f.Fields) != 3 || f.Fields[0].Name != "traceID" || f.Fields[1].Name != "service" || f.Fields[2].Name != "trace" {
		t.Fatalf("fields = %v", f.Fields)
	}
	for i := 0; i < f.Rows(); i++ {
		ids = append(ids, f.Fields[0].At(i).(string))
		services = append(services, f.Fields[1].At(i).(string))
		traces = append(traces, f.Fields[2].At(i).(string))
	}
	return ids, services, traces
}

func traceSpanCount(t *testing.T, raw string) (string, int) {
	t.Helper()
	var tr struct {
		TraceID string `json:"traceID"`
		Spans   []any  `json:"spans"`
	}
	if err := json.Unmarshal([]byte(raw), &tr); err != nil {
		t.Fatal(err)
	}
	return tr.TraceID, len(tr.Spans)
}

// testBase is an old, whole hour, so fixture traces are finished and windows don't move when quantised
func testBase() time.Time { return time.Now().Add(-3 * time.Hour).Truncate(time.Hour) }

func TestTraceSearchBounded(t *testing.T) {
	ds, ch, g := newTraceTest(t)
	base := testBase()
	a := ch.simpleTrace(t, 1, "checkout", base.Add(1*time.Minute))
	b := ch.simpleTrace(t, 2, "checkout", base.Add(5*time.Minute))
	c := ch.simpleTrace(t, 3, "checkout", base.Add(3*time.Minute))
	ch.setIndex(b, c, a) // newest lastSeen first
	ids, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	if strings.Join(ids, ",") != strings.Join([]string{b.id, c.id, a.id}, ",") {
		t.Errorf("ids = %v", ids)
	}
	for i, tr := range traces {
		if id, n := traceSpanCount(t, tr); id != ids[i] || n != 2 {
			t.Errorf("trace %d = %s with %d spans", i, id, n)
		}
	}
	spans := ch.recorded(false)
	if len(spans) == 0 {
		t.Fatal("no spans SQL")
	}
	for _, s := range spans {
		if !strings.Contains(s, "timestamp >=") {
			t.Errorf("unbounded spans SQL: %s", s)
		}
	}
	q := g.requests[0]["queries"].([]any)[0].(map[string]any)
	if ref := q["datasource"].(map[string]any); ref["uid"] != "ch" || ref["type"] != "grafana-clickhouse-datasource" ||
		q["format"] != float64(1) || q["queryType"] != "table" || q["editorType"] != "sql" {
		t.Errorf("ClickHouse query model = %v", q)
	}
}

func TestTraceSearchWidensLongTrace(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	// The root began 20 min before the window (L is 15m); its two children are inside it. The
	// later child's missing parent makes the first fetch suspect (the earliest span's isn't
	// checked: a root may have a remote parent).
	id := ch.addTrace(t, model.NewTraceID(1, 7), "checkout",
		tspan{id: 1, start: base.Add(-20 * time.Minute), dur: 21 * time.Minute},
		tspan{id: 2, parent: 1, start: base.Add(time.Minute), dur: time.Second},
		tspan{id: 3, parent: 1, start: base.Add(2 * time.Minute), dur: time.Second})
	ch.setIndex(fakeIndexRow{id, "checkout", base.Add(time.Minute), base.Add(2 * time.Minute)})
	ids, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	if len(ids) != 1 {
		t.Fatalf("ids = %v", ids)
	}
	if _, n := traceSpanCount(t, traces[0]); n != 3 {
		t.Errorf("want all 3 spans, got %d", n)
	}
	spans := ch.recorded(false)
	if len(spans) != 2 {
		t.Fatalf("want the first fetch and one widen step, got %d: %v", len(spans), spans)
	}
	for _, s := range spans {
		if !strings.Contains(s, "timestamp >=") {
			t.Errorf("unbounded fetch: %s", s)
		}
	}
}

func TestTraceSearchUnboundedOnlyForSuspects(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	// The middle span's parent is never found, whatever the window
	orphan := ch.addTrace(t, model.NewTraceID(1, 8), "checkout",
		tspan{id: 1, start: base.Add(time.Minute), dur: 3 * time.Second},
		tspan{id: 2, parent: 99, start: base.Add(time.Minute + time.Second), dur: time.Second},
		tspan{id: 3, parent: 2, start: base.Add(time.Minute + 2*time.Second), dur: time.Second})
	whole := ch.simpleTrace(t, 9, "checkout", base.Add(2*time.Minute))
	ch.setIndex(whole, fakeIndexRow{orphan, "checkout", base.Add(time.Minute), base.Add(time.Minute + 2*time.Second)})
	ids, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	if len(ids) != 2 || ids[1] != orphan {
		t.Fatalf("ids = %v", ids)
	}
	if _, n := traceSpanCount(t, traces[1]); n != 3 {
		t.Errorf("partial trace has %d spans", n)
	}
	var unbounded []string
	for _, s := range ch.recorded(false) {
		if !strings.Contains(s, "timestamp") {
			unbounded = append(unbounded, s)
		}
	}
	if len(unbounded) != 1 || !strings.Contains(unbounded[0], orphan) || strings.Contains(unbounded[0], whole.id) {
		t.Fatalf("unbounded fetches = %v", unbounded)
	}
	got, err := ds.traces.get(context.Background(), 2, "jg", []string{orphan, whole.id})
	noErr(t, err)
	if _, ok := got[orphan]; ok {
		t.Error("partial trace was cached")
	}
	if _, ok := got[whole.id]; !ok {
		t.Error("finished trace wasn't cached")
	}
}

func TestTraceSearchUsesTraceCache(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	a := ch.simpleTrace(t, 1, "checkout", base.Add(8*time.Minute))
	b := ch.simpleTrace(t, 2, "checkout", base.Add(9*time.Minute))
	c := ch.simpleTrace(t, 3, "checkout", base.Add(12*time.Minute))
	ch.setIndex(b, a)
	traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	ch.setIndex(c, b, a)
	before := len(ch.recorded(false))
	ids, _, traces := traceRows(t, runTraceSearch(t, ds, base.Add(5*time.Minute), base.Add(15*time.Minute), traceQuery("jg", "checkout")))
	if strings.Join(ids, ",") != strings.Join([]string{c.id, b.id, a.id}, ",") {
		t.Errorf("ids = %v", ids)
	}
	if id, n := traceSpanCount(t, traces[1]); id != b.id || n != 2 {
		t.Errorf("cached trace = %s with %d spans", id, n)
	}
	spans := ch.recorded(false)[before:]
	if len(spans) != 1 || !strings.Contains(spans[0], c.id) || strings.Contains(spans[0], a.id) || strings.Contains(spans[0], b.id) {
		t.Errorf("second search's spans SQL = %v", spans)
	}
}

func TestTraceSearchOrderMixedCache(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	a := ch.simpleTrace(t, 1, "checkout", base.Add(4*time.Minute))
	c := ch.simpleTrace(t, 3, "checkout", base.Add(2*time.Minute))
	ch.setIndex(a, c)
	traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	d := ch.simpleTrace(t, 4, "checkout", base.Add(6*time.Minute))
	e := ch.simpleTrace(t, 5, "checkout", base.Add(3*time.Minute))
	ch.setIndex(d, a, e, c) // cached a and c interleave with fetched d and e
	ids, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(11*time.Minute), traceQuery("jg", "checkout")))
	want := []string{d.id, a.id, e.id, c.id}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	for i, tr := range traces {
		if id, _ := traceSpanCount(t, tr); id != want[i] {
			t.Errorf("row %d carries trace %s", i, id)
		}
	}
}

func TestTraceSearchEmpty(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	ids, _, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "nobody")))
	if len(ids) != 0 {
		t.Errorf("ids = %v", ids)
	}
	if s := ch.recorded(false); len(s) != 0 {
		t.Errorf("spans SQL ran: %v", s)
	}
}

func TestTraceSearchNoStore(t *testing.T) {
	ds, _, _ := newTraceTest(t)
	base := testBase()
	for q, want := range map[string]string{
		traceQuery("x", "checkout"): "no trace store for datasource x",
		traceQuery("jg"):            "traceSearch needs at least one service",
	} {
		res := runTraceSearch(t, ds, base, base.Add(time.Minute), q)
		if res.Error == nil || res.Error.Error() != want {
			t.Errorf("error = %v, want %q", res.Error, want)
		}
	}
}

func TestTraceSearchInfraServices(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	ch.epoch = true
	base := testBase()
	// The spans' own process names differ from the index's service, which wins
	r1 := ch.simpleTrace(t, 1, "proc-1", base.Add(2*time.Minute))
	r2 := ch.simpleTrace(t, 2, "proc-2", base.Add(time.Minute))
	r1.service, r2.service = "a", "b"
	ch.setIndex(r1, r2)
	ids, services, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "a", "b")))
	if len(ids) != 2 || strings.Join(services, ",") != "a,b" {
		t.Errorf("ids = %v services = %v", ids, services)
	}
	idx := ch.recorded(true)
	if len(idx) != 1 || !strings.Contains(idx[0], "service IN ('a', 'b')") {
		t.Errorf("index SQL = %v", idx)
	}
}

func TestTraceSearchCachedWithinTTL(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	ch.setIndex(ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute)))
	for i := 0; i < 2; i++ {
		if ids, _, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout"))); len(ids) != 1 {
			t.Fatalf("search %d: ids = %v", i, ids)
		}
	}
	if n := len(ch.recorded(true)); n != 1 {
		t.Errorf("want one index SQL, got %d", n)
	}
}

// The index's traceID and Jaeger's TraceID.String() are the same padded hex, for 128- and 64-bit ids
func TestTraceSearchIDsMatchIndex(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	long := ch.addTrace(t, model.NewTraceID(0xabc, 1), "checkout", tspan{id: 1, start: base.Add(time.Minute), dur: time.Second})
	short := ch.addTrace(t, model.NewTraceID(0, 0x2a), "checkout", tspan{id: 1, start: base.Add(2 * time.Minute), dur: time.Second})
	if long != "0000000000000abc0000000000000001" || short != "000000000000002a" {
		t.Fatalf("fixture ids %s %s", long, short)
	}
	ch.setIndex(fakeIndexRow{short, "checkout", base.Add(2 * time.Minute), base.Add(2 * time.Minute)},
		fakeIndexRow{long, "checkout", base.Add(time.Minute), base.Add(time.Minute)})
	for i, to := range []time.Duration{10 * time.Minute, 11 * time.Minute} {
		ids, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(to), traceQuery("jg", "checkout")))
		if strings.Join(ids, ",") != short+","+long {
			t.Fatalf("search %d: ids = %v", i, ids)
		}
		for j, tr := range traces {
			if id, _ := traceSpanCount(t, tr); id != ids[j] {
				t.Errorf("search %d row %d: trace JSON id %s", i, j, id)
			}
		}
	}
	if n := len(ch.recorded(false)); n != 1 {
		t.Errorf("the second search should come from the trace cache; spans SQLs = %d", n)
	}
}

type failingGetStore struct{ store }

func (failingGetStore) Get(context.Context, string) ([]byte, bool, error) {
	return nil, false, errors.New("cache down")
}

func TestTraceSearchTraceCacheErrorIsMiss(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	ds.traces.store = failingGetStore{ds.traces.store}
	base := testBase()
	ch.setIndex(ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute)))
	if ids, _, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout"))); len(ids) != 1 {
		t.Errorf("ids = %v", ids)
	}
}

func TestParseTraceSearch(t *testing.T) {
	tr := backend.TimeRange{From: time.Unix(100, 0), To: time.Unix(200, 0)}
	for limit, want := range map[string]int{"": 100, "x": 100, "0": 1, "-3": 1, "42": 42, "500": 500, "501": 500} {
		p := map[string]models.VarValue{"services": {"a"}}
		if limit != "" {
			p["limit"] = models.VarValue{limit}
		}
		s, err := parseTraceSearch(p, tr)
		if err != nil || s.Limit != want {
			t.Errorf("limit %q: got %d, %v; want %d", limit, s.Limit, err, want)
		}
	}
	s, err := parseTraceSearch(map[string]models.VarValue{
		"services": {"a", "", "b"}, "operation": {"GET /x"}, "tags": {`{"http.route":"/a'b\\","error":"true"}`},
	}, tr)
	noErr(t, err)
	if strings.Join(s.Services, ",") != "a,b" || s.Operation != "GET /x" || s.Tags["http.route"] != `/a'b\` || s.Tags["error"] != "true" ||
		!s.From.Equal(tr.From) || !s.To.Equal(tr.To) {
		t.Errorf("parsed %+v", s)
	}
	if _, err := parseTraceSearch(map[string]models.VarValue{"services": {"a"}, "tags": {"not json"}}, tr); err == nil {
		t.Error("bad tags accepted")
	}
}

func TestFieldTime(t *testing.T) {
	want := time.Unix(1700000000, 0)
	f := float64(want.Unix())
	u := uint64(want.Unix())
	var nilTime *time.Time
	for _, field := range []*data.Field{
		data.NewField("t", nil, []time.Time{want}),
		data.NewField("t", nil, []*time.Time{&want}),
		data.NewField("t", nil, []int64{want.Unix()}),
		data.NewField("t", nil, []uint32{uint32(want.Unix())}),
		data.NewField("t", nil, []*uint64{&u}),
		data.NewField("t", nil, []float64{f}),
		data.NewField("t", nil, []*float64{&f}),
	} {
		if got, ok := fieldTime(field, 0); !ok || !got.Equal(want) {
			t.Errorf("%s: got %v %v", field.Type(), got, ok)
		}
	}
	if _, ok := fieldTime(data.NewField("t", nil, []*time.Time{nilTime}), 0); ok {
		t.Error("null read as a time")
	}
	if _, ok := fieldTime(data.NewField("t", nil, []string{"x"}), 0); ok {
		t.Error("string read as a time")
	}
}

// assertBounded checks the spans SQL count and that none of it is unbounded
func assertBounded(t *testing.T, ch *fakeCH, minN, maxN int) {
	t.Helper()
	spans := ch.recorded(false)
	if len(spans) < minN || len(spans) > maxN {
		t.Errorf("want %d..%d spans SQLs, got %d: %v", minN, maxN, len(spans), spans)
	}
	for _, s := range spans {
		if !strings.Contains(s, "timestamp >=") {
			t.Errorf("unbounded fetch: %s", s)
		}
	}
}

func isCached(t *testing.T, ds *Datasource, id string) bool {
	t.Helper()
	got, err := ds.traces.get(context.Background(), 2, "jg", []string{id})
	noErr(t, err)
	_, ok := got[id]
	return ok
}

func TestTraceSearchWidensLongTraceSingleChild(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	// The root began 20 min before the window (L is 15m) and has one child, inside it: the
	// child is the earliest span fetched, so only its missing parent shows the cut
	id := ch.addTrace(t, model.NewTraceID(1, 10), "checkout",
		tspan{id: 1, start: base.Add(-20 * time.Minute), dur: 21 * time.Minute},
		tspan{id: 2, parent: 1, start: base.Add(time.Minute), dur: time.Second})
	ch.setIndex(fakeIndexRow{id, "checkout", base.Add(time.Minute), base.Add(time.Minute)})
	_, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	if len(traces) != 1 {
		t.Fatalf("traces = %v", traces)
	}
	if _, n := traceSpanCount(t, traces[0]); n != 2 {
		t.Errorf("want both spans, got %d", n)
	}
	assertBounded(t, ch, 2, 3)
	if !isCached(t, ds, id) {
		t.Error("complete trace wasn't cached")
	}
}

func TestTraceSearchRemoteRootNoUnbounded(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	// The root's parent lives in another system and is never stored
	id := ch.addTrace(t, model.NewTraceID(1, 11), "checkout",
		tspan{id: 1, parent: 99, start: base.Add(time.Minute), dur: 2 * time.Second},
		tspan{id: 2, parent: 1, start: base.Add(time.Minute + time.Second), dur: time.Second})
	ch.setIndex(fakeIndexRow{id, "checkout", base.Add(time.Minute), base.Add(time.Minute + time.Second)})
	_, _, traces := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
	if len(traces) != 1 {
		t.Fatalf("traces = %v", traces)
	}
	assertBounded(t, ch, 3, 3) // the first fetch and both widen steps
	if !isCached(t, ds, id) {
		t.Error("a remote root is complete and should be cached")
	}
}

func TestTraceSearchInProgressNoUnbounded(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	now := time.Now().Truncate(time.Second)
	// Still running: lastSeen a minute ago, and its middle span's parent is missing
	id := ch.addTrace(t, model.NewTraceID(1, 12), "checkout",
		tspan{id: 1, start: now.Add(-3 * time.Minute), dur: 3 * time.Minute},
		tspan{id: 2, parent: 98, start: now.Add(-2 * time.Minute), dur: time.Second},
		tspan{id: 3, parent: 2, start: now.Add(-time.Minute), dur: time.Second})
	ch.setIndex(fakeIndexRow{id, "checkout", now.Add(-3 * time.Minute), now.Add(-time.Minute)})
	_, _, traces := traceRows(t, runTraceSearch(t, ds, now.Add(-10*time.Minute), now, traceQuery("jg", "checkout")))
	if len(traces) != 1 {
		t.Fatalf("traces = %v", traces)
	}
	if _, n := traceSpanCount(t, traces[0]); n != 3 {
		t.Errorf("want the 3 spans there are, got %d", n)
	}
	assertBounded(t, ch, 3, 3)
	if isCached(t, ds, id) {
		t.Error("an in-progress trace was cached")
	}
}

// A caller that goes away mid-search doesn't stop the fetch: it finishes, warms the query
// cache, and the next identical search makes no index SQL.
func TestTraceSearchSurvivesCallerCancel(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	ch.setIndex(ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute)))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	ch.hook = func(sql string) {
		if strings.Contains(sql, models.DefaultTraceIndexTable) {
			once.Do(func() { close(entered) })
			<-release
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	query := traceQuery("jg", "checkout")
	done := make(chan backend.DataResponse, 1)
	go func() {
		res, err := ds.QueryData(ctx, &backend.QueryDataRequest{
			PluginContext: backend.PluginContext{OrgID: 2},
			Queries:       []backend.DataQuery{{RefID: "T", JSON: []byte(query), TimeRange: backend.TimeRange{From: base, To: base.Add(10 * time.Minute)}}},
		})
		if err != nil {
			t.Error(err)
		}
		done <- res.Responses["T"]
	}()
	<-entered
	cancel()
	time.Sleep(100 * time.Millisecond) // let a cancellable request notice
	close(release)
	select {
	case res := <-done:
		if ids, _, _ := traceRows(t, res); len(ids) != 1 {
			t.Errorf("abandoned search ids = %v", ids)
		}
	case <-time.After(traceSearchFetchTimeout):
		t.Fatal("the abandoned search never finished")
	}
	if ids, _, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), query)); len(ids) != 1 {
		t.Errorf("second search ids = %v", ids)
	}
	if n := len(ch.recorded(true)); n != 1 {
		t.Errorf("the second search should be a query-cache hit; index SQLs = %d", n)
	}
}

// usageSink is a fake Loki push endpoint that hands back each event's line
func usageSink(t *testing.T) (string, <-chan map[string]any) {
	t.Helper()
	events := make(chan map[string]any, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Streams []struct {
				Values [][2]string `json:"values"`
			} `json:"streams"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			for _, s := range payload.Streams {
				for _, v := range s.Values {
					var ev map[string]any
					if json.Unmarshal([]byte(v[1]), &ev) == nil {
						events <- ev
					}
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, events
}

func nextEvent(t *testing.T, events <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case ev := <-events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no usage event")
		return nil
	}
}

// verb_run says how the query cache answered: miss, then hit
func TestTraceSearchUsageCacheField(t *testing.T) {
	url, events := usageSink(t)
	g := newFakeGrafana(t)
	ch := &fakeCH{}
	g.respond = ch.respond
	ds := newTestDatasource(t, g.URL, testToken,
		`{"traceStores":{"jg":{"clickhouseUid":"ch"}},"usageEvents":true,"usageEventsLokiPush":"`+url+`"}`)
	base := testBase()
	ch.setIndex(ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute)))
	for i, want := range []string{"miss", "hit"} {
		traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout")))
		ev := nextEvent(t, events)
		if ev["event"] != "verb_run" || ev["cache"] != want {
			t.Errorf("search %d: event %v, want cache=%s", i, ev, want)
		}
	}
}

// A ClickHouse answer cut by the SQL row limit fails the search, so a short trace is never
// assembled or cached
func TestTraceSearchTruncatedAnswerIsError(t *testing.T) {
	notice := data.Notice{Severity: data.NoticeSeverityWarning,
		Text: "Results have been limited to 1000000 because the SQL row limit was reached"}
	for _, kind := range []string{"index", "spans"} {
		t.Run(kind, func(t *testing.T) {
			ds, ch, _ := newTraceTest(t)
			base := testBase()
			a := ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute))
			ch.setIndex(a)
			ch.notice = map[string]data.Notice{kind: notice}
			res := runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout"))
			if res.Error == nil || !strings.Contains(strings.ToLower(res.Error.Error()), "truncated") {
				t.Errorf("want a truncation error, got %v (frames %v)", res.Error, res.Frames)
			}
			if isCached(t, ds, a.id) {
				t.Error("a trace from a truncated answer was cached")
			}
		})
	}
	// An informational notice that mentions no limit isn't truncation
	ds, ch, _ := newTraceTest(t)
	base := testBase()
	ch.setIndex(ch.simpleTrace(t, 1, "checkout", base.Add(time.Minute)))
	ch.notice = map[string]data.Notice{"spans": {Severity: data.NoticeSeverityInfo, Text: "query took 3 ms"}}
	if ids, _, _ := traceRows(t, runTraceSearch(t, ds, base, base.Add(10*time.Minute), traceQuery("jg", "checkout"))); len(ids) != 1 {
		t.Errorf("ids = %v", ids)
	}
}

func TestTruncationNotice(t *testing.T) {
	for _, c := range []struct {
		sev  data.NoticeSeverity
		text string
		want bool
	}{
		{data.NoticeSeverityWarning, "Results have been limited to 10 because the SQL row limit was reached", true},
		{data.NoticeSeverityError, "result TRUNCATED", true},
		{data.NoticeSeverityInfo, "row limit reached", false},
		{data.NoticeSeverityWarning, "slow query", false},
	} {
		f := data.NewFrame("x")
		f.AppendNotices(data.Notice{Severity: c.sev, Text: c.text})
		if got := truncationNotice(data.Frames{f}) != ""; got != c.want {
			t.Errorf("%v %q: truncated = %v", c.sev, c.text, got)
		}
	}
	if truncationNotice(data.Frames{data.NewFrame("x")}) != "" {
		t.Error("a frame without notices is not truncated")
	}
}

// indexSQLs are the index statements the fake answered, in order
func (c *fakeCH) indexSQLs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, q := range c.sqls {
		if strings.Contains(q, models.DefaultTraceIndexTable) {
			out = append(out, q)
		}
	}
	return out
}

func limitQuery(uid string, limit int, services ...string) string {
	b, _ := json.Marshal(map[string]any{
		"verb":   "traceSearch",
		"target": map[string]string{"uid": uid, "type": "jaeger"},
		"params": map[string]any{"services": services, "limit": []string{strconv.Itoa(limit)}},
	})
	return string(b)
}

// A long window searches the index's newest 15 minutes first; only services short of the limit
// there are searched again over the whole window.
func TestTraceSearchIndexRecentSliceFirst(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	from := to.Add(-24 * time.Hour)
	add := func(n uint64, service string, at time.Time) string {
		id := ch.addTrace(t, model.NewTraceID(0, n), service, tspan{id: n, start: at, dur: time.Second})
		ch.index = append(ch.index, fakeIndexRow{id: id, service: service, first: at, last: at.Add(time.Second)})
		return id
	}
	b1 := add(1, "busy", to.Add(-2*time.Minute))
	b2 := add(2, "busy", to.Add(-4*time.Minute))
	add(3, "busy", to.Add(-6*time.Minute))
	q1 := add(4, "quiet", to.Add(-5*time.Hour))
	ids, services, _ := traceRows(t, runTraceSearch(t, ds, from, to, limitQuery("jg", 2, "busy", "quiet")))
	if want := []string{b1, b2, q1}; strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v (services %v), want %v", ids, services, want)
	}
	idx := ch.indexSQLs()
	if len(idx) != 3 {
		t.Fatalf("index SQLs = %d, want 3 (15 min, 2 h, whole window): %v", len(idx), idx)
	}
	f0, _ := sqlBounds(idx[0])
	if got := to.Unix() - f0; got > int64((15*time.Minute).Seconds())+60 {
		t.Errorf("first index SQL covers %ds, want the newest 15 minutes", got)
	}
	if !strings.Contains(idx[0], "service IN ('busy', 'quiet')") {
		t.Errorf("first index SQL misses a service: %s", idx[0])
	}
	if f1, _ := sqlBounds(idx[1]); to.Unix()-f1 > int64((2*time.Hour).Seconds())+60 || !strings.Contains(idx[1], "service IN ('quiet')") {
		t.Errorf("second index SQL = %s, want the newest 2 hours for quiet only", idx[1])
	}
	if f2, _ := sqlBounds(idx[2]); f2 > from.Unix() || !strings.Contains(idx[2], "service IN ('quiet')") {
		t.Errorf("third index SQL = %s, want the whole window for quiet only", idx[2])
	}
}

// A service that fills its list within 2 hours stops there; only the rest search the whole window.
func TestTraceSearchIndexTwoHourStep(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	from := to.Add(-24 * time.Hour)
	add := func(n uint64, service string, at time.Time) string {
		id := ch.addTrace(t, model.NewTraceID(0, n), service, tspan{id: n, start: at, dur: time.Second})
		ch.index = append(ch.index, fakeIndexRow{id: id, service: service, first: at, last: at.Add(time.Second)})
		return id
	}
	b1 := add(1, "busy", to.Add(-1*time.Minute))
	m1 := add(2, "mid", to.Add(-30*time.Minute))
	add(3, "mid", to.Add(-10*time.Hour)) // beyond the mid list: never listed
	q1 := add(4, "quiet", to.Add(-20*time.Hour))
	ids, services, _ := traceRows(t, runTraceSearch(t, ds, from, to, limitQuery("jg", 1, "busy", "mid", "quiet")))
	if want := []string{b1, m1, q1}; strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v (services %v), want %v", ids, services, want)
	}
	idx := ch.indexSQLs()
	if len(idx) != 3 {
		t.Fatalf("index SQLs = %d, want 3: %v", len(idx), idx)
	}
	if !strings.Contains(idx[1], "service IN ('mid', 'quiet')") || !strings.Contains(idx[2], "service IN ('quiet')") {
		t.Errorf("steps searched the wrong services:\n%s\n%s", idx[1], idx[2])
	}
}

// A 3-hour window skips the 2-hour step (it would cover most of the window anyway).
func TestTraceSearchIndexMidWindowSkipsTwoHourStep(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	at := to.Add(-150 * time.Minute)
	id := ch.addTrace(t, model.NewTraceID(0, 7), "quiet", tspan{id: 7, start: at, dur: time.Second})
	ch.index = append(ch.index, fakeIndexRow{id: id, service: "quiet", first: at, last: at.Add(time.Second)})
	ids, _, _ := traceRows(t, runTraceSearch(t, ds, to.Add(-3*time.Hour), to, limitQuery("jg", 5, "quiet")))
	if len(ids) != 1 {
		t.Fatalf("ids = %v, want 1", ids)
	}
	if n := len(ch.indexSQLs()); n != 2 {
		t.Fatalf("index SQLs = %d, want 2 (15 min, whole window)", n)
	}
}

func TestTraceSearchIndexSliceEnough(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for n := uint64(1); n <= 3; n++ {
		at := to.Add(-time.Duration(n) * time.Minute)
		id := ch.addTrace(t, model.NewTraceID(0, n), "busy", tspan{id: n, start: at, dur: time.Second})
		ch.index = append(ch.index, fakeIndexRow{id: id, service: "busy", first: at, last: at.Add(time.Second)})
	}
	ids, _, _ := traceRows(t, runTraceSearch(t, ds, to.Add(-24*time.Hour), to, limitQuery("jg", 2, "busy")))
	if len(ids) != 2 {
		t.Fatalf("ids = %v, want 2", ids)
	}
	if n := len(ch.indexSQLs()); n != 1 {
		t.Fatalf("index SQLs = %d, want 1 (the newest slice was enough)", n)
	}
}

func TestTraceSearchIndexShortWindowOneQuery(t *testing.T) {
	ds, ch, _ := newTraceTest(t)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	at := to.Add(-20 * time.Minute)
	id := ch.addTrace(t, model.NewTraceID(0, 9), "quiet", tspan{id: 9, start: at, dur: time.Second})
	ch.index = append(ch.index, fakeIndexRow{id: id, service: "quiet", first: at, last: at.Add(time.Second)})
	ids, _, _ := traceRows(t, runTraceSearch(t, ds, to.Add(-30*time.Minute), to, limitQuery("jg", 5, "quiet")))
	if len(ids) != 1 {
		t.Fatalf("ids = %v, want 1", ids)
	}
	if n := len(ch.indexSQLs()); n != 1 {
		t.Fatalf("index SQLs = %d, want 1 for a 30-minute window", n)
	}
}
