package main

import (
	"time"

	"github.com/jaegertracing/jaeger-idl/model/v1"
)

// edgeSlack is how close a span start may sit to a window edge before the
// trace is suspected of being cut by that edge.
const edgeSlack = time.Second

// suspicion says why a fetched trace may be incomplete. Before/After: a span
// starts within edgeSlack of that window edge. Orphan: a span (other than the
// earliest) has a CHILD_OF parent that is not among the trace's spans.
type suspicion struct{ Before, After, Orphan bool }

// firstWindow is [firstSeen-L, lastSeen+L], rounded outward to whole seconds.
func firstWindow(firstSeen, lastSeen time.Time, L time.Duration) spanWindow {
	return spanWindow{
		From: firstSeen.Add(-L).Truncate(time.Second),
		To:   ceilSecond(lastSeen.Add(L)),
	}
}

func ceilSecond(t time.Time) time.Time {
	f := t.Truncate(time.Second)
	if f.Equal(t) {
		return t
	}
	return f.Add(time.Second)
}

// suspect reports whether t may have been cut by w. After is also set when a
// span ends later than w.To-edgeSlack, since its children may start past To.
// An unbounded (zero) window never sets Before or After.
func suspect(t assembledTrace, w spanWindow) suspicion {
	var s suspicion
	have := make(map[uint64]bool, len(t.Spans))
	for _, sp := range t.Spans {
		have[uint64(sp.SpanID)] = true
		if !w.From.IsZero() && sp.StartTime.Sub(w.From) < edgeSlack {
			s.Before = true
		}
		if !w.To.IsZero() && w.To.Sub(sp.StartTime) < edgeSlack {
			s.After = true
		}
		if !w.To.IsZero() && w.To.Sub(sp.StartTime.Add(sp.Duration)) < edgeSlack {
			s.After = true
		}
	}
	// the earliest span: first in slice order among equal starts
	earliest := -1
	for i, sp := range t.Spans {
		if earliest < 0 || sp.StartTime.Before(t.Spans[earliest].StartTime) {
			earliest = i
		}
	}
	for i, sp := range t.Spans {
		if i == earliest {
			continue // a remote parent of the root is expected
		}
		for _, r := range sp.References {
			if r.RefType == model.ChildOf && !have[uint64(r.SpanID)] {
				s.Orphan = true
			}
		}
	}
	return s
}

// widen doubles the distance from the window's midpoint on each suspect side.
// A step-2 call takes the step-1 window. An Orphan-only suspicion gives no
// side, so it widens both. step is accepted for the caller's bookkeeping.
func widen(w spanWindow, s suspicion, step int) spanWindow {
	before, after := s.Before, s.After
	if s.Orphan && !before && !after {
		before, after = true, true
	}
	mid := w.From.Add(w.To.Sub(w.From) / 2)
	out := w
	if before {
		out.From = mid.Add(-2 * mid.Sub(w.From))
	}
	if after {
		out.To = mid.Add(2 * w.To.Sub(mid))
	}
	return out
}
