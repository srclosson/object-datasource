package models

import (
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func loadWith(t *testing.T, jsonData string) (*Settings, error) {
	t.Helper()
	return LoadSettings(backend.DataSourceInstanceSettings{JSONData: []byte(jsonData)})
}

func TestLoadSettingsTraceStores(t *testing.T) {
	s, err := loadWith(t, `{"traceStores":{"jaeger":{"clickhouseUid":"jaeger-clickhouse","database":"default","maxTraceSpan":"20m"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	ts, ok := s.TraceStore("jaeger")
	if !ok {
		t.Fatal("expected a trace store for jaeger")
	}
	if ts.ClickHouseUID != "jaeger-clickhouse" || ts.Database != "default" {
		t.Errorf("unexpected store %+v", ts)
	}
	if ts.IndexTable != "jaeger_index_local" || ts.SpansTable != "jaeger_spans_local" {
		t.Errorf("table defaults wrong: %+v", ts)
	}
	if ts.Encoding != "json" {
		t.Errorf("encoding = %q, want json", ts.Encoding)
	}
	if ts.MaxTraceSpan != 20*time.Minute {
		t.Errorf("MaxTraceSpan = %v", ts.MaxTraceSpan)
	}
	if _, ok := s.TraceStore("other"); ok {
		t.Error("unexpected store for other")
	}
}

func TestLoadSettingsTraceStoreDefaultSpan(t *testing.T) {
	s, err := loadWith(t, `{"traceStores":{"j":{"clickhouseUid":"ch","encoding":"protobuf","indexTable":"db.idx_1"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	ts, _ := s.TraceStore("j")
	if ts.MaxTraceSpan != 15*time.Minute || ts.Encoding != "protobuf" || ts.IndexTable != "db.idx_1" {
		t.Errorf("unexpected store %+v", ts)
	}
}

func TestLoadSettingsTraceStoreNone(t *testing.T) {
	s, err := loadWith(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.TraceStore("jaeger"); ok {
		t.Error("expected no store")
	}
}

func TestLoadSettingsTraceStoreBadSpan(t *testing.T) {
	_, err := loadWith(t, `{"traceStores":{"jaeger":{"clickhouseUid":"ch","maxTraceSpan":"soon"}}}`)
	if err == nil || !strings.Contains(err.Error(), "jaeger") {
		t.Fatalf("want error naming the store key, got %v", err)
	}
}

func TestLoadSettingsTraceStoreInvalid(t *testing.T) {
	cases := map[string]string{
		"missing uid":       `{"traceStores":{"jaeger":{"database":"default"}}}`,
		"bad encoding":      `{"traceStores":{"jaeger":{"clickhouseUid":"ch","encoding":"xml"}}}`,
		"bad index table":   `{"traceStores":{"jaeger":{"clickhouseUid":"ch","indexTable":"t; DROP TABLE x"}}}`,
		"bad spans table":   `{"traceStores":{"jaeger":{"clickhouseUid":"ch","spansTable":"a b"}}}`,
		"bad database":      `{"traceStores":{"jaeger":{"clickhouseUid":"ch","database":"d; DROP"}}}`,
		"non-positive span": `{"traceStores":{"jaeger":{"clickhouseUid":"ch","maxTraceSpan":"0s"}}}`,
	}
	for name, jd := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadWith(t, jd)
			if err == nil || !strings.Contains(err.Error(), "jaeger") {
				t.Fatalf("want error naming the store key, got %v", err)
			}
		})
	}
}

func TestLoadSettingsTraceStoreTrimsUID(t *testing.T) {
	s, err := loadWith(t, `{"traceStores":{"jaeger":{"clickhouseUid":"  ch  "}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if ts, _ := s.TraceStore("jaeger"); ts.ClickHouseUID != "ch" {
		t.Fatalf("clickhouseUid = %q, want trimmed", ts.ClickHouseUID)
	}
}
