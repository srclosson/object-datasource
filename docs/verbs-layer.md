# The Verb Layer — design notes

Status: proposal (branch `verbs-layer`) · 2026-11-16
Related: `pkg/filters.go` (filter layer, shipped) · `${__filters:raw}` marker
contract · metadata decoration model · object-datasource execution model
(links resolved from datasource settings, executed via Grafana's
`POST /api/ds/query` as the plugin's service account)

---

## 1. Why

The object-datasource today separates **query creators** from **query
consumers** (the original vision): creators hand-write queries as links in a
tree; consumers browse and click. The canonical (semantic-convention) filter
layer added a second, better axis: callers pass semantic filters
(`{key: "status.code", op: "=", value: "error"}`), and the backend compiles
them per target dialect before injection.

But both still require a creator: a link must first exist, hand-written, in
some dialect. The verb layer removes that last dependency.

A drilldown (or any panel, or any agent) should be able to ask:

    services()
    spans(service, time-range)
    dependencyGraph(time-range)
    aggregate(metric, group-by)

…in no dialect at all, and get answers from *whatever* datasource the
object-datasource is pointed at. If we go back to the drilldowns with this in
place: every drilldown just reads from the object-datasource; anything else
it needs to show rides along in the existing metadata/decoration model. That
is the generic standardization play: one datasource, semantic vocabulary in,
every backend out, drilldowns that never learn a dialect.

## 2. The idea in one paragraph

The filter layer turns a semantic *edit* (a constraint) into a dialect
fragment. The verb layer turns a semantic *question* into an entire query.
Verbs are synthesized queries: the verb layer owns a small set of
question-types, each backend owns a recipe for answering them, and the
drilldown knows only the question-types and the (backend-independent) shape
of the answers.

## 3. The verbs

The full UI of every drilldown we have fits a small, fixed set:

| Verb | Question | Returns (frame shape) |
|------|----------|----------------------|
| `services()` | what exists | table: service, signal-availability, key metadata |
| `operations(service)` | what it can do | table: span name, kind, volume |
| `spans(service|trace, range, filters)` | what happened | trace/log frames |
| `dependencyGraph(range, filters)` | who talks to whom | edge frames: source, destination, callCount, errorRate |
| `aggregate(metric, group, range, filters)` | how much / how fast | timeseries/stat frames |
| `profileTypes(range, filters)` | which profiles a service sends | table: `type` (canonical: `cpu`, `alloc_space`, `alloc_objects`, `inuse_space`, `inuse_objects`, `goroutines`, `mutex`, `block`), `label` |
| `profile(type, range, filters, spans?)` | where a service's time or memory goes | Grafana flame-graph frame (`level`, `value`, `self`, `label`) and the type's time series; `meta.custom.ignoredFilters` lists filter keys profiles can't honour |
| `traceSearch(services, range, operation?, tags?, limit?)` | which traces a service (or several) produced | table `traces`: `traceID`, `service`, `trace` (Jaeger JSON), newest first — see §3a |

Verbs carry **canonical parameters only**: semconv keys, semantic time
ranges, canonical filters (the existing `models.Filter` type — same wire
type as today's filter layer). No dialect escapes to the caller, per the
existing contract in `pkg/models/query.go`.

### 3a. `traceSearch`

Jaeger trace search answered from the jaeger-clickhouse tables instead of
the Jaeger query API. It needs a trace store for the Jaeger datasource in
the settings (`jsonData.traceStores`, keyed by the Jaeger datasource uid):

```json
{"traceStores": {"<jaegerUid>": {"clickhouseUid": "<clickhouseUid>", "database": "", "indexTable": "jaeger_index_local",
  "spansTable": "jaeger_spans_local", "encoding": "json", "maxTraceSpan": "15m"}}}
```

Only `clickhouseUid` is required. The SQL runs through that Grafana
ClickHouse datasource (`/api/ds/query`, the plugin's service account), like
every other verb.

**Query.** `{verb: "traceSearch", target: {uid: <jaegerUid>, type: "jaeger"},
params: {services: [...], operation?: [op], tags?: [<JSON object string>],
limit?: ["100"]}}`. The window is the query's time range. `tags` is the
JSON object Jaeger's own `tags` search parameter takes; each pair must be a
span tag `key=value`. `limit` defaults to 100 and is clamped to 1–500.

**Answer.** One frame named `traces` with string fields `traceID`, `service`
and `trace` (one element of the `data` array of Jaeger's `/api/traces`
answer), in index order: newest `lastSeen` first. `service` comes from the
index: the trace's earliest span among the searched services in the window. No traces is an empty frame,
not an error.

**Errors** (`DataResponse.Error`): `no trace store for datasource <uid>`
and `traceSearch needs at least one service` (400); ClickHouse and Grafana
errors are passed through (502).

**How it runs.**

1. The whole answer goes through the query cache (default TTL, quantised
   window, identical searches in flight share one run).
2. The index SQL lists the window's trace ids (`timestamp`-bounded, values
   quoted with `chQuote`).
3. Finished traces come from the trace cache by id (memory: 1 h, 128 MiB;
   Redis: 24 h). A cache read error counts as all misses.
4. The rest are fetched from the spans table within
   `[min firstSeen − L, max lastSeen + L]`, L = `maxTraceSpan`.
5. A fetched trace that looks cut by that window (a span near an edge, or
   a span whose parent is missing) is refetched with its window doubled
   on the suspect side(s), then doubled again, then unbounded. Only the
   suspect ids go into each refetch. A trace still missing a parent after
   the unbounded fetch is returned but not cached. Two exceptions skip the
   unbounded fetch: a trace whose only missing parent is its earliest
   span's widens on the Before side only, and is a remote root (complete)
   if the parent is still missing after the second doubling; a trace still
   in progress (index `lastSeen` within 5 minutes of now) that is still
   suspect after the second doubling is returned as it is, not cached.
6. Every complete trace quiet for 5 minutes is put in the trace cache.

**Telemetry.** Histogram `grafana_object_datasource_trace_search_seconds`
(`stage` = `index`, `spans`, `total`); counter
`grafana_object_datasource_span_window_widened_total` (`step` = `1`, `2`,
`unbounded`, one per trace refetched); the `verb_run` usage event adds
`index_ms`, `spans_ms`, `traces_total`, `traces_from_cache`,
`traces_fetched`, `widened` and `unbounded`; child spans
`traceSearch.index`, `traceSearch.spans`, `traceSearch.widen` and
`traceSearch.assemble` (no-ops when Grafana runs no tracing).

## 4. Recipes (per-dialect synthesis)

Each backend type gets a **recipe**: a function that compiles a verb call
into that dialect. The filter compiler (`pkg/filters.go`) is the smallest
existing member of this family and stays exactly as it is; verbs generalize
the pattern from `{key,op,value} → matcher fragment` to
`{verb, params} → full query`.

| Dialect | Examples |
|---------|----------|
| PromQL family (prometheus, victoriametrics — already `promqlDialects`) | `services()` → `group by (service_name) (topk(...))`; `dependencyGraph()` → `sum by (source, destination)(rate(...))` over spanmetrics naming (the span_status mapping moves into the recipe) |
| LogQL (already `lokiDialects`) | `services()` → label-cardinality query; `spans()` → stream selectors + line filters (the `trace.id` compile moves from special case into a verb recipe) |
| Jaeger API | `dependencyGraph()` → `/api/dependencies?endTs=…`; `services()` → `/api/services` — the estate's service-recipes Jaeger speaks this live today |
| ClickHouse (wide-table) | native SQL — the reference/backend-of-record dialect; also what metrics recipes evaluate natively |
| Tempo (later) | TraceQL |

New dialect = new recipe file + registration in the dialect registry. The
UI never changes.

### 4a. Metric recipes (the dictionary)

`aggregate(system.cpu.utilization, by=cpu)` is not a rename — it is a
recipe. The Prometheus-land edition of that one entry derives it:
`rate(node_cpu_seconds_total[5m]) / cores` summed over states. The
dictionary is one YAML entry per canonical metric with per-source recipes
(native for OTel-shaped stores, derived for the Prometheus/legacy world).
First dictionary: ~20 canonical host + k8s metrics. Sources known to need
recipes: node_exporter (`node_*`), kube-state-metrics (`kube_*`), cAdvisor
(`container_*`).

### 4b. Fleet overrides

The existing per-fleet status-mapping mechanism (`jsonData.statusMapping`)
generalizes: any recipe may be overridden per datasource instance, for
estates whose real data violates the canonical mapping. Written by the
inventory generator as today.

## 5. Capability discovery

`GET <datasource>/capabilities` (backend plugin internal — no HTTP surface
needed; served as part of datasource settings) returns, per verb:
supported / degraded / unsupported, plus flags (aggregations? histograms?
dependency-links?).

- UI contracts with the drilldown: hide what's unsupported (same rule the
  filter layer already uses: non-compilable targets ignore filters rather
  than erroring — verbs make that negotiation explicit).
- Alerts: a verb-based alert rule on a backend that can't aggregate
  surfaces as a settings-time warning, not a runtime 500.
- The capability block is also what makes the metadata layer honest: the
  tree can show "this folder's links need aggregation; this datasource has
  it."

## 6. What rides along (the metadata/decoration model)

Everything the drilldown needs *besides data* already has a home, unchanged:

- units, display names, thresholds, runbook links — the existing field-config
  decoration applies to synthesized frames exactly as it does to links
- label lookups (asset DBs, `_info` metrics) enrich both verbs and links
- the tree remains: a curated subtree for human organization, plus a new
  **discovered subtree** generated from `services()`/`operations()` at load
  time (the auto-catalog; curation is optional, not required)

This is the "embed any other information and voila" property: drilldowns
become generic *consumers*; anything product-specific is metadata, not code.

## 7. Wire and security model (unchanged philosophy)

- Panels/alerts store `{verb, params, filters}` references, resolved at
  query time like links are today.
- Execution still flows through Grafana's `/api/ds/query` as the plugin's
  service account. No creds leave Grafana; the datasource instance defines
  which backend(s) are reachable.
- Canonical filter compilation applies to verb calls identically (verbs and
  links share `models.Filter`).
- Same-escape rules as `pkg/filters.go` (`escapeLiteral`) — dialect builders
  own their escaping; raw input is never concatenated.

## 8. Phases

1. **ΔV1 — verbs on the two shipped dialects** (PromQL family, Loki):
   `services()`, `aggregate()` with the first dictionary, `dependencyGraph()`
   via spanmetrics naming. Drilldowns switch onto the object-datasource.
2. **ΔV2 — Jaeger dialect + capability discovery**: service-recipes estate as
   the live fixture; drilldown capability-driven degradation.
3. **ΔV3 — ClickHouse reference recipes + discovered subtree** (catalog from
   the backend, curation optional).
4. **ΔV4 — Tempo + TraceQL; dictionary growth; LLM-shaped consumers** (agents
   call the same verbs — the vocabulary doubles as the agent API surface).

## 9. What could sink it (named now, so it doesn't sink us later)

- **Aggregation semantics per dialect** — the recipes are the bulk of the
  work; keep each recipe small and unit-tested like `compileStatus` is
  today.
- **Semconv versioning** — pin the dictionary's semconv version per
  datasource instance; version bumps are a migration, not a surprise.
- **Grafana alerting integration** — verb queries must satisfy the alerting
  data-frame pipeline; test early.
- **Never put a model in the translation path.** Verb synthesis is
  deterministic code, like `compileFilters` — same inputs, same query, every
  time, testable and cacheable. LLMs belong *outside* the path: as consumers
  of the verbs (agents), for freehand investigations (where a fixed
  vocabulary competes with the model and loses), and as a dev-time recipe
  *author* (drafts get review and tests, then compile deterministically
  forever). A probabilistic step between question and query quietly breaks
  alert determinism and costs latency on every drilldown interaction.
- **Temptation to leak dialect** — the moment a caller can smuggle a raw
  PromQL string through a verb parameter, we lose the standard. Treat it as
  a contract violation, like mixed line-filters today.
