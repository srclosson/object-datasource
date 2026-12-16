package main

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/srclosson/object-datasource/pkg/models"
)

func TestChQuoteHostile(t *testing.T) {
	cases := map[string]string{
		"a'b":                 `'a\'b'`,
		`a\b`:                 `'a\\b'`,
		"x\ny":                `'x\ny'`,
		"x\ty\rz\x00":         `'x\ty\rz\0'`,
		"ü":                   "'ü'",
		"'; DROP TABLE x; --": `'\'; DROP TABLE x; --'`,
		`\'`:                  `'\\\''`,
	}
	for in, want := range cases {
		if got := chQuote(in); got != want {
			t.Errorf("chQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func testStore() models.TraceStore {
	return models.TraceStore{Database: "db", IndexTable: "idx", SpansTable: "spans", Encoding: "json"}
}

func testSearch() traceSearch {
	return traceSearch{
		Services: []string{"a", "b"},
		Limit:    100,
		From:     time.Date(2026, 1, 2, 10, 0, 0, 400_000_000, time.UTC),
		To:       time.Date(2026, 1, 2, 11, 0, 0, 200_000_000, time.UTC),
	}
}

func TestIndexSQLTagsQuoted(t *testing.T) {
	s := testSearch()
	s.Tags = map[string]string{"http.route": "/a'b"}
	got := indexSQL(testStore(), s)
	if !strings.Contains(got, `has(tags, 'http.route=/a\'b')`) {
		t.Fatalf("tag not quoted: %s", got)
	}
}

func TestIndexSQLShape(t *testing.T) {
	s := testSearch()
	got := indexSQL(testStore(), s)
	lo := s.From.Truncate(time.Second).Unix()
	hi := s.To.Truncate(time.Second).Add(time.Second).Unix()
	for _, want := range []string{
		"FROM db.idx",
		"service IN ('a', 'b')",
		"timestamp >= toDateTime(" + itoa(lo) + ")",
		"timestamp <= toDateTime(" + itoa(hi) + ")",
		"argMin(service, timestamp)",
		"ORDER BY lastSeen DESC",
		"LIMIT 100",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in: %s", want, got)
		}
	}
	for _, not := range []string{"operation", "durationUs"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q when unset: %s", not, got)
		}
	}
	s.Operation = "GET /x"
	s.MinUs, s.MaxUs = 5, 9
	got = indexSQL(testStore(), s)
	for _, want := range []string{"operation = 'GET /x'", "durationUs >= 5", "durationUs <= 9"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in: %s", want, got)
		}
	}
}

func TestIndexSQLNoDatabase(t *testing.T) {
	st := testStore()
	st.Database = ""
	if got := indexSQL(st, testSearch()); !strings.Contains(got, "FROM idx") || strings.Contains(got, ".idx") {
		t.Fatalf("unqualified table expected: %s", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestSpansSQLBounded(t *testing.T) {
	w := spanWindow{
		From: time.Date(2026, 1, 2, 9, 0, 0, 900_000_000, time.UTC),
		To:   time.Date(2026, 1, 2, 12, 0, 0, 100_000_000, time.UTC),
	}
	got := spansSQL(testStore(), []string{"t1", "o'k"}, w)
	for _, want := range []string{
		"SELECT traceID, model FROM db.spans",
		"traceID IN ('t1', 'o\\'k')",
		"timestamp >= toDateTime(" + itoa(w.From.Truncate(time.Second).Unix()) + ")",
		"timestamp <= toDateTime(" + itoa(w.To.Truncate(time.Second).Add(time.Second).Unix()) + ")",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in: %s", want, got)
		}
	}
}

func TestSpansSQLUnbounded(t *testing.T) {
	got := spansSQL(testStore(), []string{"t1"}, spanWindow{})
	if strings.Contains(got, "timestamp") {
		t.Fatalf("unbounded must have no timestamp clause: %s", got)
	}
}

func TestSpansSQLProtobuf(t *testing.T) {
	st := testStore()
	st.Encoding = "protobuf"
	got := spansSQL(st, []string{"t1"}, spanWindow{})
	if !strings.Contains(got, "base64Encode(model) AS model") {
		t.Fatalf("protobuf must select base64: %s", got)
	}
}
