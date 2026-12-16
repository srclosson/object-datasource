package main

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
	model "github.com/jaegertracing/jaeger-idl/model/v1"
)

// The fixtures are synthetic (invented values; the repo is public). The JSON one has the key shape
// the ClickHouse `model` column holds on a live cluster: json.Marshal of the model.Span struct,
// so snake_case keys, base64 ids, an RFC3339 start_time and v_str / v_int64 tag values.
func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func checkFixtureSpan(t *testing.T, s *model.Span) {
	t.Helper()
	if got := s.TraceID.String(); got != "0123456789abcdeffedcba9876543210" {
		t.Errorf("trace id = %s", got)
	}
	if got := s.SpanID.String(); got != "1111111111111111" {
		t.Errorf("span id = %s", got)
	}
	if s.OperationName != "GET /cart" {
		t.Errorf("operation = %q", s.OperationName)
	}
	if s.Process == nil || s.Process.ServiceName != "checkout" {
		t.Errorf("process = %+v", s.Process)
	}
	if len(s.References) != 1 || s.References[0].RefType != model.ChildOf {
		t.Errorf("references = %+v", s.References)
	}
	if s.Duration != 42*time.Millisecond || s.StartTime.Nanosecond() != 123456789 {
		t.Errorf("timing = %v %v", s.StartTime, s.Duration)
	}
}

func TestDecodeSpanJSON(t *testing.T) {
	s, err := decodeSpan("json", fixture(t, "span_json.txt"))
	if err != nil {
		t.Fatal(err)
	}
	checkFixtureSpan(t, s)
}

func TestDecodeSpanProto(t *testing.T) {
	s, err := decodeSpan("protobuf", fixture(t, "span_proto.b64"))
	if err != nil {
		t.Fatal(err)
	}
	checkFixtureSpan(t, s)
}

func TestDecodeSpanGarbage(t *testing.T) {
	for _, enc := range []string{"json", "protobuf", "bogus", ""} {
		for _, raw := range []string{"", "not json", "{", "!!!notbase64", "AAAA", "/////w=="} {
			if s, err := decodeSpan(enc, raw); err == nil && enc != "json" && enc != "protobuf" {
				t.Errorf("%q/%q: want error, got %v", enc, raw, s)
			}
		}
	}
	if _, err := decodeSpan("json", "not json"); err == nil {
		t.Error("garbage json decoded")
	}
	if _, err := decodeSpan("protobuf", "!!!notbase64"); err == nil {
		t.Error("garbage base64 decoded")
	}
	if _, err := decodeSpan("protobuf", "/////w=="); err == nil {
		t.Error("garbage protobuf decoded")
	}
}

func TestAssembleMatchesJaegerShape(t *testing.T) {
	parent, err := decodeSpan("json", fixture(t, "span_json.txt"))
	if err != nil {
		t.Fatal(err)
	}
	child := *parent
	child.SpanID = model.NewSpanID(0x3333333333333333)
	child.OperationName = "SELECT cart"
	child.StartTime = parent.StartTime.Add(-time.Second) // earlier, so the sort is exercised
	child.Tags = []model.KeyValue{model.String("db.system", "sql"), model.Bool("error", true), model.Float64("ratio", 0.5)}
	child.Logs = []model.Log{{Timestamp: child.StartTime.Add(time.Millisecond), Fields: []model.KeyValue{model.String("event", "x")}}}
	other := *parent
	other.TraceID = model.NewTraceID(0, 7)

	got, err := assemble([]*model.Span{parent, &child, &other})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("traces = %d", len(got))
	}
	var tr assembledTrace
	for _, g := range got {
		if g.TraceID == "0123456789abcdeffedcba9876543210" {
			tr = g
		}
	}
	if tr.TraceID == "" || len(tr.Spans) != 2 {
		t.Fatalf("trace = %+v", tr)
	}
	if tr.Spans[0].OperationName != "SELECT cart" {
		t.Error("spans not sorted by start")
	}
	if !tr.Start.Equal(child.StartTime) || !tr.End.Equal(parent.StartTime.Add(parent.Duration)) {
		t.Errorf("start/end = %v %v", tr.Start, tr.End)
	}

	var out struct {
		TraceID string `json:"traceID"`
		Spans   []struct {
			TraceID       string `json:"traceID"`
			SpanID        string `json:"spanID"`
			OperationName string `json:"operationName"`
			References    []struct {
				RefType string `json:"refType"`
				TraceID string `json:"traceID"`
				SpanID  string `json:"spanID"`
			} `json:"references"`
			StartTime int64 `json:"startTime"`
			Duration  int64 `json:"duration"`
			Tags      []struct {
				Key   string `json:"key"`
				Type  string `json:"type"`
				Value any    `json:"value"`
			} `json:"tags"`
			Logs []struct {
				Timestamp int64 `json:"timestamp"`
				Fields    []struct{ Key string }
			} `json:"logs"`
			ProcessID string `json:"processID"`
		} `json:"spans"`
		Processes map[string]struct {
			ServiceName string `json:"serviceName"`
			Tags        []struct{ Key string }
		} `json:"processes"`
	}
	if err := json.Unmarshal(tr.JSON, &out); err != nil {
		t.Fatal(err)
	}
	if out.TraceID != tr.TraceID || len(out.Spans) != 2 {
		t.Fatalf("json = %s", tr.JSON)
	}
	if p, ok := out.Processes["p1"]; !ok || p.ServiceName != "checkout" || len(out.Processes) != 1 {
		t.Errorf("processes = %+v", out.Processes)
	}
	for _, s := range out.Spans {
		if s.ProcessID != "p1" {
			t.Errorf("processID = %q", s.ProcessID)
		}
	}
	first, second := out.Spans[0], out.Spans[1]
	if first.SpanID != "3333333333333333" || first.StartTime != child.StartTime.UnixMicro() || first.Duration != 42000 {
		t.Errorf("first = %+v", first)
	}
	if len(second.References) != 1 || second.References[0].RefType != "CHILD_OF" ||
		second.References[0].SpanID != "2222222222222222" || second.References[0].TraceID != tr.TraceID {
		t.Errorf("references = %+v", second.References)
	}
	if len(first.Tags) != 3 || first.Tags[0].Type != "string" || first.Tags[1].Type != "bool" || first.Tags[1].Value != true ||
		first.Tags[2].Type != "float64" || first.Tags[2].Value != 0.5 {
		t.Errorf("tags = %+v", first.Tags)
	}
	if second.Tags[0].Type != "int64" || second.Tags[0].Value != float64(200) {
		t.Errorf("tags = %+v", second.Tags)
	}
	if len(first.Logs) != 1 || first.Logs[0].Timestamp != child.Logs[0].Timestamp.UnixMicro() || len(first.Logs[0].Fields) != 1 {
		t.Errorf("logs = %+v", first.Logs)
	}
}

func TestAssembleEmptyAndFollowsFrom(t *testing.T) {
	if got, err := assemble(nil); err != nil || len(got) != 0 {
		t.Errorf("got %v", got)
	}
	s, _ := decodeSpan("json", fixture(t, "span_json.txt"))
	s.References[0].RefType = model.FollowsFrom
	s.Process = nil // a span without a process still gets a valid processID
	got, err := assemble([]*model.Span{s})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got[0].JSON), `"FOLLOWS_FROM"`) || !strings.Contains(string(got[0].JSON), `"processes"`) {
		t.Errorf("json = %s", got[0].JSON)
	}
}

func TestAssembleNonFiniteFloats(t *testing.T) {
	s, _ := decodeSpan("json", fixture(t, "span_json.txt"))
	s.Tags = append(s.Tags, model.Float64("x", math.NaN()), model.Float64("y", math.Inf(-1)), model.Float64("z", math.Inf(1)),
		model.KeyValue{Key: "w", VType: model.ValueType(99), VStr: "odd"})
	s.Logs = []model.Log{{Timestamp: s.StartTime, Fields: []model.KeyValue{model.Float64("x", math.NaN())}}}
	got, err := assemble([]*model.Span{s})
	if err != nil || len(got) != 1 || got[0].JSON == nil {
		t.Fatalf("err=%v got=%v", err, got)
	}
	var out struct {
		Spans []struct {
			Tags []struct {
				Key, Type string
				Value     any
			}
			Logs []struct {
				Fields []struct {
					Type  string
					Value any
				}
			}
		}
	}
	if err := json.Unmarshal(got[0].JSON, &out); err != nil {
		t.Fatal(err)
	}
	tags := out.Spans[0].Tags
	want := map[string]string{"x": "NaN", "y": "-Inf", "z": "+Inf"}
	for _, tg := range tags[1:4] {
		if tg.Type != "string" || tg.Value != want[tg.Key] {
			t.Errorf("tag = %+v", tg)
		}
	}
	if tags[4].Type != "string" || tags[4].Value == nil {
		t.Errorf("unknown type tag = %+v", tags[4])
	}
	if f := out.Spans[0].Logs[0].Fields[0]; f.Type != "string" || f.Value != "NaN" {
		t.Errorf("log field = %+v", f)
	}
}

// Spans with zero trace or span ids are not spans: {} and null decode to them
func TestDecodeSpanZeroIDs(t *testing.T) {
	for _, raw := range []string{"{}", "null", `{"trace_id":"AAAAAAAAAAAAAAAAAAAAAA==","span_id":"AAAAAAAAAAA="}`} {
		if s, err := decodeSpan("json", raw); err == nil {
			t.Errorf("json %s: want error, got %+v", raw, s)
		}
	}
	zeroTrace := model.Span{SpanID: model.NewSpanID(1)}
	zeroSpan := model.Span{TraceID: model.NewTraceID(0, 1)}
	for name, sp := range map[string]model.Span{"zero trace id": zeroTrace, "zero span id": zeroSpan} {
		b, err := json.Marshal(sp)
		noErr(t, err)
		if _, err := decodeSpan("json", string(b)); err == nil {
			t.Errorf("json %s: want error", name)
		}
		pb, err := sp.Marshal()
		noErr(t, err)
		if _, err := decodeSpan("protobuf", base64.StdEncoding.EncodeToString(pb)); err == nil {
			t.Errorf("protobuf %s: want error", name)
		}
	}
	if _, err := decodeSpan("protobuf", ""); err == nil {
		t.Error("empty protobuf decoded")
	}
}

// One span with zero ids fails the spans answer through assembleRows' decode-error path
func TestAssembleRowsZeroIDSpan(t *testing.T) {
	f := data.NewFrame("", data.NewField("traceID", nil, []string{"abc"}), data.NewField("model", nil, []string{"{}"}))
	if _, err := assembleRows("json", data.Frames{f}); err == nil {
		t.Error("want an error for a span with zero ids")
	}
}
