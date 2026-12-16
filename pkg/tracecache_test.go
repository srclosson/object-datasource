package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/srclosson/object-datasource/pkg/models"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testTrace(id string, end time.Time) assembledTrace {
	return assembledTrace{TraceID: id, JSON: []byte(`{"traceID":"` + id + `"}`), Start: end.Add(-time.Second), End: end}
}

func TestTraceCachePutsOnlyFinished(t *testing.T) {
	c := newTraceCache(models.CacheSettings{})
	now := time.Now()
	ctx := context.Background()
	c.put(ctx, 1, "j", testTrace("young", now.Add(-5*time.Minute+time.Second)), false, now)
	c.put(ctx, 1, "j", testTrace("old", now.Add(-5*time.Minute)), false, now)
	got, err := c.get(ctx, 1, "j", []string{"young", "old"})
	noErr(t, err)
	if _, ok := got["old"]; len(got) != 1 || !ok {
		t.Fatalf("got %v", got)
	}
}

func TestTraceCacheSkipsPartial(t *testing.T) {
	c := newTraceCache(models.CacheSettings{})
	now := time.Now()
	ctx := context.Background()
	c.put(ctx, 1, "j", testTrace("p", now.Add(-time.Hour)), true, now)
	got, err := c.get(ctx, 1, "j", []string{"p"})
	noErr(t, err)
	if len(got) != 0 {
		t.Fatalf("want empty, got %v", got)
	}
}

func TestTraceCacheGetMixed(t *testing.T) {
	c := newTraceCache(models.CacheSettings{})
	now := time.Now()
	ctx := context.Background()
	c.put(ctx, 1, "j", testTrace("a", now.Add(-time.Hour)), false, now)
	c.put(ctx, 1, "j", testTrace("b", now.Add(-time.Hour)), false, now)
	got, err := c.get(ctx, 1, "j", []string{"a", "b", "c"})
	noErr(t, err)
	if len(got) != 2 || string(got["a"]) != `{"traceID":"a"}` {
		t.Fatalf("got %v", got)
	}
}

func TestTraceCacheKeyedByOrgAndUID(t *testing.T) {
	c := newTraceCache(models.CacheSettings{})
	now := time.Now()
	ctx := context.Background()
	c.put(ctx, 1, "j", testTrace("a", now.Add(-time.Hour)), false, now)
	for _, tc := range []struct {
		org int64
		uid string
	}{{2, "j"}, {1, "k"}} {
		got, err := c.get(ctx, tc.org, tc.uid, []string{"a"})
		noErr(t, err)
		if len(got) != 0 {
			t.Fatalf("want empty, got %v", got)
		}
	}
	got, err := c.get(ctx, 1, "j", []string{"a"})
	noErr(t, err)
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestTraceCacheKeysDoNotCollide(t *testing.T) {
	if traceKey(1, "ab", "c") == traceKey(1, "a", "bc") {
		t.Fatal("collision")
	}
	if !strings.HasPrefix(traceKey(1, "a", "b"), keyPrefix+"trace:") {
		t.Fatal("missing prefix")
	}
}

func TestMemoryStoreLimit(t *testing.T) {
	ctx := context.Background()
	m := &memoryStore{entries: map[string]memoryEntry{}, limit: 1024}
	noErr(t, m.Set(ctx, "big", make([]byte, 257), time.Hour))
	_, ok, _ := m.Get(ctx, "big")
	if ok {
		t.Fatal("value over limit/4 stored")
	}
	for i := 0; i < 20; i++ {
		noErr(t, m.Set(ctx, string(rune('a'+i)), make([]byte, 200), time.Hour+time.Duration(i)*time.Second))
	}
	if m.size > 1024 {
		t.Fatalf("size %d over limit", m.size)
	}
	_, ok, _ = m.Get(ctx, string(rune('a'+19)))
	if !ok {
		t.Fatal("newest evicted")
	}
	_, ok, _ = m.Get(ctx, "a")
	if ok {
		t.Fatal("oldest kept")
	}
}
