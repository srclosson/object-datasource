package models

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

// DataSourceRef identifies the datasource a query link runs against
type DataSourceRef struct {
	UID  string `json:"uid"`
	Type string `json:"type,omitempty"`
}

// QueryLink is a query written once by someone who knows the target datasource, and given a
// place in the tree by its dot-separated name
type QueryLink struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name,omitempty"`
	UID      string          `json:"uid,omitempty"`
	Query    json.RawMessage `json:"query,omitempty"`
	Metadata Metadata        `json:"metadata,omitempty"`
}

// Datasource is the target datasource
func (l QueryLink) Datasource() DataSourceRef {
	return datasourceOf(l.Query, l.UID)
}

// datasourceOf is the datasource a query names, falling back to uid
func datasourceOf(query json.RawMessage, uid string) DataSourceRef {
	var q struct {
		Datasource *DataSourceRef `json:"datasource"`
	}
	_ = json.Unmarshal(query, &q)
	if q.Datasource != nil && q.Datasource.UID != "" {
		return *q.Datasource
	}
	return DataSourceRef{UID: uid}
}

type jsonData struct {
	QueryLinks []QueryLink         `json:"queryLinks,omitempty"`
	Folders    map[string]Metadata `json:"folders,omitempty"`
	Cache      CacheSettings       `json:"cache,omitempty"`
	// StatusMapping re-points the canonical status.code filter at a fleet'
	// actual labels, per dialect: {"promql": {"error": "<matcher fragment>"},
	// "loki": {"error": "<matcher fragment>"}}. A fragment is a whole
	// matcher (label + operator + value) used verbatim for the '=' op, and
	// operator-negated for '!='. The built-in contract mappings (contract
	// §5) apply when omitted.
	StatusMapping map[string]map[string]string `json:"statusMapping,omitempty"`
	// UsageEvents turns on structured usage-event log lines (platform
	// efficacy telemetry, contract §7) for queries through this bridge.
	UsageEvents bool `json:"usageEvents,omitempty"`
	// UsageEventsLokiPush, when set, additionally ships each usage event as
	// a log stream to Loki's push API (in-cluster, no credentials), making
	// them queryable in dashboards and Aiden.
	UsageEventsLokiPush string `json:"usageEventsLokiPush,omitempty"`
	// TraceStores maps a Jaeger datasource uid to the ClickHouse tables that
	// hold its traces, for the traceSearch verb
	TraceStores map[string]traceStoreJSON `json:"traceStores,omitempty"`
}

// traceStoreJSON is a TraceStore as written in the settings
type traceStoreJSON struct {
	TraceStore
	MaxTraceSpan string `json:"maxTraceSpan,omitempty"`
}

// TraceStore is where a Jaeger datasource's traces live in ClickHouse
type TraceStore struct {
	// ClickHouseUID is the Grafana ClickHouse datasource the SQL runs through
	ClickHouseUID string `json:"clickhouseUid"`
	Database      string `json:"database"`
	// IndexTable defaults to DefaultTraceIndexTable
	IndexTable string `json:"indexTable"`
	// SpansTable defaults to DefaultTraceSpansTable
	SpansTable string `json:"spansTable"`
	// Encoding of the span model column: "json" (default) or "protobuf"
	Encoding string `json:"encoding"`
	// MaxTraceSpan is the longest a trace is expected to run, parsed from
	// "maxTraceSpan". Defaults to DefaultMaxTraceSpan.
	MaxTraceSpan time.Duration `json:"-"`
}

// Defaults for a TraceStore
const (
	DefaultTraceIndexTable = "jaeger_index_local"
	DefaultTraceSpansTable = "jaeger_spans_local"
	DefaultMaxTraceSpan    = 15 * time.Minute
)

// tableName is what a table name may look like: it goes into SQL unquoted
var tableName = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)

func (j traceStoreJSON) load() (TraceStore, error) {
	ts := j.TraceStore
	ts.ClickHouseUID = strings.TrimSpace(ts.ClickHouseUID)
	if ts.ClickHouseUID == "" {
		return ts, fmt.Errorf("clickhouseUid is required")
	}
	if ts.IndexTable == "" {
		ts.IndexTable = DefaultTraceIndexTable
	}
	if ts.SpansTable == "" {
		ts.SpansTable = DefaultTraceSpansTable
	}
	if ts.Database != "" && !tableName.MatchString(ts.Database) {
		return ts, fmt.Errorf("database %q may only use letters, digits, '_' and '.'", ts.Database)
	}
	for _, name := range []string{ts.IndexTable, ts.SpansTable} {
		if !tableName.MatchString(name) {
			return ts, fmt.Errorf("table name %q may only use letters, digits, '_' and '.'", name)
		}
	}
	switch ts.Encoding {
	case "":
		ts.Encoding = "json"
	case "json", "protobuf":
	default:
		return ts, fmt.Errorf("encoding %q must be json or protobuf", ts.Encoding)
	}
	ts.MaxTraceSpan = DefaultMaxTraceSpan
	if j.MaxTraceSpan != "" {
		d, err := time.ParseDuration(j.MaxTraceSpan)
		if err != nil || d <= 0 {
			return ts, fmt.Errorf("maxTraceSpan %q must be a positive duration such as 15m", j.MaxTraceSpan)
		}
		ts.MaxTraceSpan = d
	}
	return ts, nil
}

// CacheSettings configure the query cache
type CacheSettings struct {
	// DefaultTTL is how long results are reused, in seconds, unless a folder or link says
	// otherwise. Zero uses DefaultCacheTTL; a negative value turns the cache off.
	DefaultTTL int `json:"defaultTtl,omitempty"`
	// RedisAddress is host:port of a Redis server to share the cache through. Without one,
	// each plugin process caches in memory.
	RedisAddress string `json:"redisAddress,omitempty"`
	RedisDB      int    `json:"redisDb,omitempty"`
	// RedisPassword comes from the secure settings
	RedisPassword string `json:"-"`
}

// DefaultCacheTTL is how long results are reused, in seconds, when the settings don't say
const DefaultCacheTTL = 30

// Settings are the datasource instance's settings
type Settings struct {
	// GrafanaURL overrides Grafana's root_url for calls to its API, for when root_url isn't
	// reachable from the plugin (for example inside a container)
	GrafanaURL string
	// ServiceAccountToken is a token pasted into the datasource settings. Used when Grafana
	// hasn't given the plugin a managed service account.
	ServiceAccountToken string
	QueryLinks          []QueryLink
	// Folders is the metadata of folders in the tree, by path
	Folders map[string]Metadata
	Cache   CacheSettings
	// StatusMapping re-points canonical status.code filters at fleet labels
	StatusMapping map[string]map[string]string
	// UsageEvents emits structured query usage log lines
	UsageEvents bool
	// UsageEventsLokiPush is Loki's push endpoint for the same events
	UsageEventsLokiPush string
	// TraceStores is where each Jaeger datasource's traces live, by its uid
	TraceStores map[string]TraceStore
}

// LoadSettings reads Settings from the datasource configuration
func LoadSettings(config backend.DataSourceInstanceSettings) (*Settings, error) {
	var jd jsonData
	if len(config.JSONData) > 0 {
		if err := json.Unmarshal(config.JSONData, &jd); err != nil {
			return nil, fmt.Errorf("could not read the datasource settings: %w", err)
		}
	}
	settings := &Settings{
		GrafanaURL:          strings.TrimRight(strings.TrimSpace(config.URL), "/"),
		ServiceAccountToken: strings.TrimSpace(config.DecryptedSecureJSONData["serviceAccountToken"]),
		QueryLinks:          jd.QueryLinks,
		Folders:             jd.Folders,
		Cache:               jd.Cache,
		StatusMapping:       jd.StatusMapping,
		UsageEvents:         jd.UsageEvents,
		UsageEventsLokiPush: jd.UsageEventsLokiPush,
	}
	for uid, raw := range jd.TraceStores {
		ts, err := raw.load()
		if err != nil {
			return nil, fmt.Errorf("traceStores %q: %w", uid, err)
		}
		if settings.TraceStores == nil {
			settings.TraceStores = map[string]TraceStore{}
		}
		settings.TraceStores[uid] = ts
	}
	settings.Cache.RedisAddress = strings.TrimSpace(settings.Cache.RedisAddress)
	settings.Cache.RedisPassword = config.DecryptedSecureJSONData["redisPassword"]
	return settings, nil
}

// CacheTTL is how long a link's results are reused: its own or its folders' setting, or the
// datasource's default. Zero means not cached.
func (s *Settings) CacheTTL(md Metadata) time.Duration {
	ttl := s.Cache.DefaultTTL
	if ttl == 0 {
		ttl = DefaultCacheTTL
	}
	if md.CacheTTL != nil {
		ttl = *md.CacheTTL
	}
	if ttl < 0 {
		return 0
	}
	return time.Duration(ttl) * time.Second
}

// TraceStore is the trace store of this Jaeger datasource, if one is configured
func (s *Settings) TraceStore(jaegerUID string) (TraceStore, bool) {
	ts, ok := s.TraceStores[jaegerUID]
	return ts, ok
}

// FindLink returns the query link with this id, or failing that, this name
func (s *Settings) FindLink(id, name string) (QueryLink, bool) {
	for _, l := range s.QueryLinks {
		if id != "" && l.ID == id {
			return l, true
		}
	}
	for _, l := range s.QueryLinks {
		if name != "" && l.Name == name {
			return l, true
		}
	}
	return QueryLink{}, false
}
