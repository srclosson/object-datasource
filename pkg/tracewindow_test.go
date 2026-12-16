package main

import (
	"testing"
	"time"

	"github.com/jaegertracing/jaeger-idl/model/v1"
)

var winBase = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func wspan(id uint64, start time.Time, parent uint64) *model.Span {
	s := &model.Span{SpanID: model.SpanID(id), StartTime: start, Duration: time.Millisecond}
	if parent != 0 {
		s.References = []model.SpanRef{{SpanID: model.SpanID(parent), RefType: model.ChildOf}}
	}
	return s
}

func longSpan(id uint64, start time.Time, d time.Duration) *model.Span {
	s := wspan(id, start, 0)
	s.Duration = d
	return s
}

func TestSuspect(t *testing.T) {
	w := spanWindow{From: winBase, To: winBase.Add(time.Hour)}
	mid := winBase.Add(30 * time.Minute)
	follows := wspan(2, mid.Add(time.Second), 1)
	follows.References[0].RefType = model.FollowsFrom
	follows.References[0].SpanID = 99

	cases := []struct {
		name  string
		spans []*model.Span
		w     spanWindow
		want  suspicion
	}{
		{"complete middle", []*model.Span{wspan(1, mid, 0), wspan(2, mid.Add(time.Second), 1)}, w, suspicion{}},
		{"near From", []*model.Span{wspan(1, winBase.Add(500*time.Millisecond), 0)}, w, suspicion{Before: true}},
		{"at To", []*model.Span{wspan(1, mid, 0), wspan(2, w.To, 1)}, w, suspicion{After: true}},
		{"middle orphan", []*model.Span{wspan(1, mid, 0), wspan(2, mid.Add(time.Second), 77)}, w, suspicion{Orphan: true}},
		{"root remote parent", []*model.Span{wspan(1, mid, 55), wspan(2, mid.Add(time.Second), 1)}, w, suspicion{}},
		{"root and middle missing", []*model.Span{wspan(1, mid, 55), wspan(2, mid.Add(time.Second), 77)}, w, suspicion{Orphan: true}},
		{"follows-from ignored", []*model.Span{wspan(1, mid, 0), follows}, w, suspicion{}},
		{"parent runs past To", []*model.Span{longSpan(1, mid, 31*time.Minute), wspan(2, mid.Add(time.Second), 1)}, w, suspicion{After: true}},
		{"tie earliest, second orphan", []*model.Span{wspan(1, mid, 0), wspan(2, mid, 77)}, w, suspicion{Orphan: true}},
		{"empty trace", nil, w, suspicion{}},
		{"exactly edgeSlack after From", []*model.Span{wspan(1, winBase.Add(edgeSlack), 0)}, w, suspicion{}},
		{"unbounded never edge", []*model.Span{wspan(1, winBase, 0)}, spanWindow{}, suspicion{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := suspect(assembledTrace{Spans: c.spans}, c.w); got != c.want {
				t.Fatalf("got %+v want %+v", got, c.want)
			}
		})
	}
}

func TestFirstWindow(t *testing.T) {
	w := firstWindow(winBase, winBase.Add(30*time.Minute), 15*time.Minute)
	if !w.From.Equal(winBase.Add(-15*time.Minute)) || !w.To.Equal(winBase.Add(45*time.Minute)) {
		t.Fatalf("got %v-%v", w.From, w.To)
	}
	w = firstWindow(winBase.Add(1500*time.Millisecond), winBase.Add(2500*time.Millisecond), 0)
	if !w.From.Equal(winBase.Add(time.Second)) || !w.To.Equal(winBase.Add(3*time.Second)) {
		t.Fatalf("rounding: got %v-%v", w.From, w.To)
	}
}

func TestWiden(t *testing.T) {
	w := spanWindow{From: winBase, To: winBase.Add(60 * time.Second)}
	w1 := widen(w, suspicion{Before: true}, 1)
	if !w1.From.Equal(winBase.Add(-30*time.Second)) || !w1.To.Equal(w.To) {
		t.Fatalf("step1 got %v-%v", w1.From, w1.To)
	}
	w2 := widen(w1, suspicion{Before: true}, 2)
	if !w2.From.Equal(w1.From.Add(-45*time.Second)) || !w2.To.Equal(w.To) {
		t.Fatalf("step2 got %v-%v", w2.From, w2.To)
	}
	w3 := widen(w, suspicion{After: true}, 1)
	if !w3.From.Equal(w.From) || !w3.To.Equal(w.To.Add(30*time.Second)) {
		t.Fatalf("after got %v-%v", w3.From, w3.To)
	}
	w4 := widen(w, suspicion{Orphan: true}, 1)
	if !w4.From.Equal(w.From.Add(-30*time.Second)) || !w4.To.Equal(w.To.Add(30*time.Second)) {
		t.Fatalf("orphan alone widens both sides, got %v-%v", w4.From, w4.To)
	}
	w5 := widen(w, suspicion{}, 1)
	if w5 != w {
		t.Fatalf("no suspicion must not move, got %v", w5)
	}
}
