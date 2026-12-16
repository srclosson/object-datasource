package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/srclosson/object-datasource/pkg/models"
)

// traceSearch is what a trace search asks for
type traceSearch struct {
	Services  []string
	Operation string
	// Tags use Jaeger tag semantics: key = value
	Tags         map[string]string
	MinUs, MaxUs uint64 // 0 = unset
	Limit        int
	From, To     time.Time
}

// spanWindow bounds a spans fetch by timestamp; the zero value is unbounded
type spanWindow struct{ From, To time.Time }

// chQuote is s as a ClickHouse string literal
func chQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case 0:
			b.WriteString(`\0`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func chQuoteList(values []string) string {
	q := make([]string, len(values))
	for i, v := range values {
		q[i] = chQuote(v)
	}
	return strings.Join(q, ", ")
}

// chTable is a table name, qualified by the store's database when it has one
func chTable(st models.TraceStore, table string) string {
	if st.Database == "" {
		return table
	}
	return st.Database + "." + table
}

// chTime is a ClickHouse DateTime literal for t, floored to the second
func chTime(t time.Time) string {
	return "toDateTime(" + strconv.FormatInt(t.Unix(), 10) + ")"
}

// chTimeCeil is chTime rounded up to the next whole second
func chTimeCeil(t time.Time) string {
	if t.Nanosecond() != 0 {
		t = t.Truncate(time.Second).Add(time.Second)
	}
	return chTime(t)
}

// indexSQL finds the traces in the window: id, first service, and first/last seen
func indexSQL(st models.TraceStore, s traceSearch) string {
	where := []string{
		"timestamp >= " + chTime(s.From),
		"timestamp <= " + chTimeCeil(s.To),
	}
	if len(s.Services) > 0 {
		where = append(where, "service IN ("+chQuoteList(s.Services)+")")
	}
	if s.Operation != "" {
		where = append(where, "operation = "+chQuote(s.Operation))
	}
	if s.MinUs > 0 {
		where = append(where, "durationUs >= "+strconv.FormatUint(s.MinUs, 10))
	}
	if s.MaxUs > 0 {
		where = append(where, "durationUs <= "+strconv.FormatUint(s.MaxUs, 10))
	}
	keys := make([]string, 0, len(s.Tags))
	for k := range s.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		where = append(where, "has(tags, "+chQuote(k+"="+s.Tags[k])+")")
	}
	// Each service lists its own newest traces (n BY service, then n per service overall);
	// a trace counts under the first matching service it was seen in.
	perService := max(len(s.Services), 1)
	// The aggregate gets an internal alias in the inner query so that the WHERE's
	// service column can't resolve to it; the outer query exposes it as service.
	return fmt.Sprintf("SELECT traceID, firstService AS service, firstSeen, lastSeen FROM ("+
		"SELECT traceID, argMin(service, timestamp) AS firstService, min(timestamp) AS firstSeen, max(timestamp) AS lastSeen "+
		"FROM %s WHERE %s GROUP BY traceID) ORDER BY lastSeen DESC LIMIT %d BY service LIMIT %d",
		chTable(st, st.IndexTable), strings.Join(where, " AND "), s.Limit, s.Limit*perService)
}

// spansSQL fetches the span models of these traces, within w unless it is the zero value
func spansSQL(st models.TraceStore, ids []string, w spanWindow) string {
	model := "model"
	if st.Encoding == "protobuf" {
		model = "base64Encode(model) AS model"
	}
	where := []string{"traceID IN (" + chQuoteList(ids) + ")"}
	if !w.From.IsZero() || !w.To.IsZero() {
		where = append(where, "timestamp >= "+chTime(w.From), "timestamp <= "+chTimeCeil(w.To))
	}
	return fmt.Sprintf("SELECT traceID, %s FROM %s WHERE %s", model, chTable(st, st.SpansTable), strings.Join(where, " AND "))
}
