package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/srclosson/object-datasource/pkg/models"
)

// finishedAge is how long a trace must have been quiet before it's treated as complete
const finishedAge = 5 * time.Minute

// traceMemoryLimit bounds the in-memory trace cache
const traceMemoryLimit = 128 << 20

const (
	traceTTLMemory = time.Hour
	traceTTLRedis  = 24 * time.Hour
)

var traceCacheRequests = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "grafana_object_datasource",
	Name:      "trace_cache_requests_total",
	Help:      "Trace lookups by how the cache answered: hit, miss, or skipped on write because the trace was unfinished or partial.",
}, []string{"result"})

// traceCache holds finished traces as Jaeger JSON, by trace id
type traceCache struct {
	store store
	ttl   time.Duration
}

func newTraceCache(s models.CacheSettings) *traceCache {
	ttl := traceTTLMemory
	if s.RedisAddress != "" {
		ttl = traceTTLRedis
	}
	return &traceCache{store: newStoreWithLimit(s, traceMemoryLimit), ttl: ttl}
}

// traceKey hashes its parts as a list, so a uid and an id can't run into each other
func traceKey(orgID int64, jaegerUID, traceID string) string {
	b, _ := json.Marshal([]any{orgID, jaegerUID, traceID})
	sum := sha256.Sum256(b)
	return keyPrefix + "trace:" + hex.EncodeToString(sum[:])
}

// get returns the cached JSON of the ids it holds; the others are absent from the map. A store
// error is returned, and the caller should treat every id as a miss.
func (c *traceCache) get(ctx context.Context, orgID int64, jaegerUID string, ids []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(ids))
	for _, id := range ids {
		b, ok, err := c.store.Get(ctx, traceKey(orgID, jaegerUID, id))
		if err != nil {
			return nil, err
		}
		if !ok {
			traceCacheRequests.WithLabelValues("miss").Inc()
			continue
		}
		traceCacheRequests.WithLabelValues("hit").Inc()
		out[id] = b
	}
	return out, nil
}

// put stores a trace that is complete: not partial, and quiet for at least finishedAge as of now
func (c *traceCache) put(ctx context.Context, orgID int64, jaegerUID string, t assembledTrace, partial bool, now time.Time) {
	if partial {
		traceCacheRequests.WithLabelValues("partial").Inc()
		return
	}
	if now.Sub(t.End) < finishedAge {
		traceCacheRequests.WithLabelValues("unfinished").Inc()
		return
	}
	if err := c.store.Set(ctx, traceKey(orgID, jaegerUID, t.TraceID), t.JSON, c.ttl); err != nil {
		backend.Logger.Warn("Trace cache write failed", "cache", c.store.Describe(), "error", err)
	}
}
