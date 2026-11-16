package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

// usageEmitter ships the platform-efficacy events (contract §7) straight to
// Loki's push API, so they are queryable next to the telemetry they describe.
// Labels stay cardinality-safe — the event details ride the line as JSON.
type usageEmitter struct {
	url    string
	client *http.Client
}

func newUsageEmitter(pushURL string) *usageEmitter {
	if pushURL == "" {
		return nil
	}
	return &usageEmitter{
		url:    pushURL,
		client: &http.Client{Timeout: 3 * time.Second},
	}
}

// emit posts one event; never blocking or failing the query path.
func (u *usageEmitter) emit(ev map[string]any) {
	if u == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := u.post(ctx, ev); err != nil {
			backend.Logger.Debug("Usage event push failed", "error", err)
		}
	}()
}

func (u *usageEmitter) post(ctx context.Context, ev map[string]any) error {
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"streams": []map[string]any{{
			"stream": map[string]string{
				"app":        "grafana-object-datasource",
				"signal":     "usage",
				"target_dia": fmt.Sprint(ev["target_type"]),
			},
			"values": [][2]string{
				{strconv.FormatInt(time.Now().UnixNano(), 10), string(line)},
			},
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := u.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("loki push returned %s", res.Status)
	}
	return nil
}
