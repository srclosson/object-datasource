package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	model "github.com/jaegertracing/jaeger-idl/model/v1"
)

// assembledTrace is one finished trace: its spans and the Jaeger query-service JSON for it.
type assembledTrace struct {
	TraceID string
	Spans   []*model.Span // sorted by start time; references included
	// JSON is one element of the `data` array of Jaeger's /api/traces answer: {traceID, spans, processes, warnings}.
	JSON       []byte
	Start, End time.Time // earliest span start, latest span end
}

// decodeSpan reads the `model` column of the spans table. "json" is encoding/json of a model.Span
// (snake_case keys, base64 ids); "protobuf" is the base64 of the protobuf-encoded span.
func decodeSpan(encoding string, raw string) (*model.Span, error) {
	span := &model.Span{}
	switch encoding {
	case "json":
		if err := json.Unmarshal([]byte(raw), span); err != nil {
			return nil, fmt.Errorf("decode json span: %w", err)
		}
	case "protobuf":
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("decode protobuf span: %w", err)
		}
		if err := span.Unmarshal(b); err != nil {
			return nil, fmt.Errorf("decode protobuf span: %w", err)
		}
	default:
		return nil, fmt.Errorf("unknown span encoding %q", encoding)
	}
	if span.TraceID == (model.TraceID{}) || span.SpanID == 0 {
		return nil, fmt.Errorf("decode %s span: zero trace or span id", encoding)
	}
	return span, nil
}

// assemble groups spans by trace id, in order of first appearance. The spans of a trace are copies
// (the inputs may be shared with a cache), sorted by start time, with ProcessID set.
func assemble(spans []*model.Span) ([]assembledTrace, error) {
	var order []model.TraceID
	byTrace := map[model.TraceID][]*model.Span{}
	for _, s := range spans {
		if s == nil {
			continue
		}
		if _, ok := byTrace[s.TraceID]; !ok {
			order = append(order, s.TraceID)
		}
		byTrace[s.TraceID] = append(byTrace[s.TraceID], s)
	}
	out := make([]assembledTrace, 0, len(order))
	for _, id := range order {
		t, err := assembleTrace(id, byTrace[id])
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func assembleTrace(id model.TraceID, in []*model.Span) (assembledTrace, error) {
	spans := make([]*model.Span, len(in))
	for i, s := range in {
		c := *s
		spans[i] = &c
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].StartTime.Before(spans[j].StartTime) })

	// Spans with the same process (service name and tags) share an id, p1, p2, ... in order of appearance.
	processes := map[string]jaegerProcess{}
	ids := map[string]string{}
	jspans := make([]jaegerSpan, len(spans))
	var start, end time.Time
	for i, s := range spans {
		p := s.Process
		if p == nil {
			p = &model.Process{}
		}
		key := processKey(p)
		pid, ok := ids[key]
		if !ok {
			pid = "p" + strconv.Itoa(len(ids)+1)
			ids[key] = pid
			processes[pid] = jaegerProcess{ServiceName: p.ServiceName, Tags: toJaegerTags(p.Tags)}
		}
		s.ProcessID = pid
		jspans[i] = toJaegerSpan(s)
		if i == 0 || s.StartTime.Before(start) {
			start = s.StartTime
		}
		if e := s.StartTime.Add(s.Duration); i == 0 || e.After(end) {
			end = e
		}
	}
	tid := id.String()
	b, err := json.Marshal(jaegerTrace{TraceID: tid, Spans: jspans, Processes: processes})
	if err != nil {
		return assembledTrace{}, fmt.Errorf("marshal trace %s: %w", tid, err)
	}
	return assembledTrace{TraceID: tid, Spans: spans, JSON: b, Start: start, End: end}, nil
}

func processKey(p *model.Process) string {
	tags := append([]model.KeyValue(nil), p.Tags...)
	model.KeyValues(tags).Sort()
	var sb strings.Builder
	sb.WriteString(p.ServiceName)
	for i := range tags {
		sb.WriteByte(0)
		sb.WriteString(tags[i].Key)
		sb.WriteByte(0)
		sb.WriteString(tags[i].VType.String())
		sb.WriteByte(0)
		sb.WriteString(tags[i].AsString())
	}
	return sb.String()
}

// The types below give the shape of Jaeger's query-service JSON (the output of its model/converter/json).

type jaegerTrace struct {
	TraceID   string                   `json:"traceID"`
	Spans     []jaegerSpan             `json:"spans"`
	Processes map[string]jaegerProcess `json:"processes"`
	Warnings  []string                 `json:"warnings"`
}

type jaegerSpan struct {
	TraceID       string      `json:"traceID"`
	SpanID        string      `json:"spanID"`
	Flags         uint32      `json:"flags,omitempty"`
	OperationName string      `json:"operationName"`
	References    []jaegerRef `json:"references"`
	StartTime     int64       `json:"startTime"` // microseconds
	Duration      int64       `json:"duration"`  // microseconds
	Tags          []jaegerTag `json:"tags"`
	Logs          []jaegerLog `json:"logs"`
	ProcessID     string      `json:"processID,omitempty"`
	Warnings      []string    `json:"warnings"`
}

type jaegerRef struct {
	RefType string `json:"refType"`
	TraceID string `json:"traceID"`
	SpanID  string `json:"spanID"`
}

type jaegerTag struct {
	Key   string `json:"key"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type jaegerLog struct {
	Timestamp int64       `json:"timestamp"` // microseconds
	Fields    []jaegerTag `json:"fields"`
}

type jaegerProcess struct {
	ServiceName string      `json:"serviceName"`
	Tags        []jaegerTag `json:"tags"`
}

func toJaegerSpan(s *model.Span) jaegerSpan {
	refs := make([]jaegerRef, len(s.References))
	for i, r := range s.References {
		t := "CHILD_OF"
		if r.RefType == model.FollowsFrom {
			t = "FOLLOWS_FROM"
		}
		refs[i] = jaegerRef{RefType: t, TraceID: r.TraceID.String(), SpanID: r.SpanID.String()}
	}
	logs := make([]jaegerLog, len(s.Logs))
	for i, l := range s.Logs {
		logs[i] = jaegerLog{Timestamp: l.Timestamp.UnixMicro(), Fields: toJaegerTags(l.Fields)}
	}
	return jaegerSpan{
		TraceID:       s.TraceID.String(),
		SpanID:        s.SpanID.String(),
		Flags:         uint32(s.Flags),
		OperationName: s.OperationName,
		References:    refs,
		StartTime:     s.StartTime.UnixMicro(),
		Duration:      s.Duration.Microseconds(),
		Tags:          toJaegerTags(s.Tags),
		Logs:          logs,
		ProcessID:     s.ProcessID,
		Warnings:      s.Warnings,
	}
}

func toJaegerTags(kvs []model.KeyValue) []jaegerTag {
	out := make([]jaegerTag, len(kvs))
	for i := range kvs {
		out[i] = toJaegerTag(&kvs[i])
	}
	return out
}

// toJaegerTag keeps every tag marshalable: non-finite floats and unknown value types become strings.
func toJaegerTag(kv *model.KeyValue) jaegerTag {
	t := jaegerTag{Key: kv.Key, Type: strings.ToLower(kv.VType.String()), Value: nil}
	switch kv.VType {
	case model.StringType, model.BoolType, model.Int64Type, model.BinaryType:
		t.Value = kv.Value()
	case model.Float64Type:
		f := kv.Float64()
		switch {
		case math.IsNaN(f):
			t.Type, t.Value = "string", "NaN"
		case math.IsInf(f, 1):
			t.Type, t.Value = "string", "+Inf"
		case math.IsInf(f, -1):
			t.Type, t.Value = "string", "-Inf"
		default:
			t.Value = f
		}
	default:
		t.Type, t.Value = "string", kv.AsString()
	}
	return t
}
