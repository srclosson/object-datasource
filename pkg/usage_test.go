package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The emitter ships one event as one Loki stream whose labels are
// cardinality-safe and whose line carries the full event.
func TestUsageEmitterPayload(t *testing.T) {
	var captured []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = make([]byte, r.ContentLength)
		_, _ = r.Body.Read(captured)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	u := newUsageEmitter(srv.URL + "/loki/api/v1/push")
	if err := u.post(context.Background(), map[string]any{
		"event":       "operation_run",
		"link":        "Services/prod/ns/x/Errors",
		"target_type": "prometheus",
		"latency_ms":  12,
	}); err != nil {
		t.Fatal(err)
	}

	var payload struct {
		Streams []struct {
			Stream map[string]string `json:"stream"`
			Values [][]string        `json:"values"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(captured, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Streams) != 1 {
		t.Fatalf("expected one stream, got %d", len(payload.Streams))
	}
	s := payload.Streams[0]
	if s.Stream["signal"] != "usage" || s.Stream["app"] != "grafana-object-datasource" {
		t.Fatalf("stream labels: %v", s.Stream)
	}
	if len(s.Values) != 1 {
		t.Fatalf("expected one value, got %d", len(s.Values))
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(s.Values[0][1]), &line); err != nil {
		t.Fatalf("line is not json: %v", err)
	}
	if line["event"] != "operation_run" {
		t.Fatalf("line event: %v", line["event"])
	}
}

// Nil emitters (no push URL) are no-ops, never panics.
func TestUsageEmitterNil(t *testing.T) {
	var u *usageEmitter
	u.emit(map[string]any{"event": "noop"})
}
