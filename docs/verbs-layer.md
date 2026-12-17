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

Verbs carry **canonical parameters only**: semconv keys, semantic time
ranges, canonical filters (the existing `models.Filter` type — same wire
type as today's filter layer). No dialect escapes to the caller, per the
existing contract in `pkg/models/query.go`.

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
(`container_*`). How the dictionary is generated where it can be, and curated
where it can't, is §10.

### 4b. Fleet overrides

The existing per-fleet status-mapping mechanism (`jsonData.statusMapping`)
generalizes: any recipe may be overridden per datasource instance, for
estates whose real data violates the canonical mapping. Written by the
inventory generator as today, and by discovery proposals once an admin
approves them (§10e).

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
- Which canonical metrics a datasource can answer, and from which source, is
  the semantic-layer discovery of §10e.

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

Dictionary growth has its own track, ΔS1–ΔS5 (§10g), which can run alongside
these phases.

## 9. What could sink it (named now, so it doesn't sink us later)

- **Aggregation semantics per dialect** — the recipes are the bulk of the
  work; keep each recipe small and unit-tested like `compileStatus` is
  today.
- **Semconv versioning** — pin the dictionary's semconv version per
  datasource instance; version bumps are a migration, not a surprise
  (generated deprecation renames carry old data forward: §10a).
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

## 10. Auto-populating the semantic layer

Today the canonical vocabulary is hand-maintained: `lokiLogLabels`,
`serviceResourceLabels`, the span-metrics constants, `dialectLabel`'s
dots-to-underscores rule, and the dictionary of §4a as it grows. That doesn't
scale past a few sources. The aim of this section is to generate as much of
the semantic layer as can be generated, curate the rest, and let each
datasource discover which parts apply to the data it actually holds.

### 10a. The vocabulary is OpenTelemetry's

OpenTelemetry semantic conventions are the canonical vocabulary: the
attribute keys filters use, the metric names `aggregate()` takes, their units,
instrument types and enum values. They are also the only vocabulary published
in machine-readable form. The semantic-conventions repository keeps its
registry as YAML, which is what tools like Weaver generate code from.

- **Generate, don't transcribe.** A pinned semconv version is turned into data
  files (attributes, metrics, units, descriptions, enums) that the backend
  embeds and the editor reads. The same test pattern as
  `TestVerbCatalogMatchesEditor` keeps every consumer in step.
- **Deprecations are a free migration map.** The registry marks deprecated
  attributes with what replaced them (`http.method` → `http.request.method`).
  Those entries become renames, so data written against an older semconv
  version still answers today's canonical keys.

### 10b. Renames and recipes

Every mapping from a source onto the canonical layer is one of two kinds, and
the split decides what can be automated:

| Kind | What it is | Example | Who writes it |
|------|------------|---------|---------------|
| **Rename** | the same quantity under another name | `service_name` ↔ `service.name`; `system.cpu.time` ↔ `system_cpu_time_seconds_total` | generated |
| **Recipe** | a quantity derived with arithmetic | `system.cpu.utilization` from `rate(node_cpu_seconds_total[…])` by mode | curated |

Renames are deterministic and come from registries. Recipes are judgement:
rates, ratios, unit conversions and label reshaping that a person writes,
reviews and tests. Not every rename is one-to-one either: node_exporter's
`instance` (`host:9100`) maps to `host.name` only after the port is stripped.
A rename can therefore carry a small, declarative value transform (strip a
port, lower-case, add a prefix), never arbitrary code.

### 10c. Sources and how each is harvested

| Ecosystem | Machine-readable source | What it yields |
|-----------|------------------------|----------------|
| OTel semconv | registry YAML in the semantic-conventions repo | the canonical vocabulary itself; deprecation renames |
| OTel Collector receivers | each receiver's `metadata.yaml` (the mdatagen input): metric names, units, types, attributes | native editions. `hostmetrics`, `kubeletstats` and `k8scluster` are close to semconv; many contrib receivers (mysql, redis, postgresql…) define their own names and need renames onto semconv where an equivalent exists |
| OTel data stored in Prometheus | the OTel → Prometheus translation rules (dots to underscores, unit suffixes such as `_seconds` and `_ratio`, `_total` on counters) | a generated Prometheus edition of every OTel metric above. Prometheus 3 can keep UTF-8 names untranslated; discovery (10e) tells which one a datasource holds |
| Prometheus exporters | none published; at runtime, Prometheus's metadata API returns HELP, TYPE and unit for scraped metrics | curated recipe packs for the few exporters that cover most fleets: node_exporter, kube-state-metrics, cAdvisor |
| Telegraf | plugin READMEs (not machine-readable); output naming is regular: `measurement_field` with tags such as `host`, `cpu` | curated recipe packs for the core inputs: cpu, mem, disk, net, system |

Generation runs offline, at development time (a `mage semantic:generate`
target), never at query time. Its output is committed, reviewed in pull
requests like code, and embedded into the binary.

### 10d. The dictionary format

One file per canonical metric. Generated fields and curated recipes live
side by side, but in separate directories, so regeneration never overwrites
anyone's recipe:

    semantic/
      generated/   # from semconv + receiver metadata; never edited by hand
      recipes/     # curated; one file per source pack (node_exporter, telegraf…)

An entry, with one generated edition and two curated ones:

```yaml
metric: system.cpu.utilization       # canonical name (semconv)
semconv: "1.x"                        # pinned registry version
unit: "1"
instrument: gauge
attributes: [cpu.mode, cpu.logical_number, host.name]
editions:
  - id: otel-hostmetrics/prometheus
    kind: rename                      # generated
    fingerprint: system_cpu_utilization_ratio
    # label names follow the receiver version's attributes (older ones use `state`)
    labels: {cpu.mode: cpu_mode, cpu.logical_number: cpu_logical_number, host.name: host_name}
  - id: node_exporter
    kind: recipe                      # curated
    fingerprint: node_cpu_seconds_total
    promql: sum by ({{by}}) (rate(node_cpu_seconds_total{ {{filters}} }[{{rate}}]))
    labels: {cpu.mode: mode, cpu.logical_number: cpu, host.name: instance}
    transforms: {host.name: strip-port}
  - id: telegraf/cpu
    kind: recipe                      # curated
    fingerprint: cpu_usage_idle
    note: one metric per mode (cpu_usage_user, cpu_usage_system…), in percent;
      the recipe unions them under a cpu.mode label and divides by 100
```

Recipe templates use the same placeholders the Go recipes fill today
(compiled filters, group-by labels, rate window), with the same escaping
rules (§7). Every curated recipe ships with a golden test: a fixed input
gives a fixed query string, as `compileStatus`'s tests do now.

### 10e. Discovery chooses the edition per datasource

The dictionary says what *could* answer a canonical metric; discovery says
what *does*, per datasource:

1. **Fingerprint.** List the target's metric names (Prometheus
   `label/__name__/values`, read through Grafana's datasource resource API
   with the plugin's credentials) and match them against every edition's
   fingerprint. Read units and types from the metadata API to confirm a
   match rather than trusting the name alone.
2. **Resolve conflicts.** A fleet can run node_exporter and `hostmetrics` at
   once. Default precedence is native, then rename, then recipe; the admin
   can override per metric.
3. **Propose, then approve.** Discovery writes a *proposal*: which edition
   answers each canonical metric, and which canonical metrics nothing
   answers. The config editor shows it as a diff against the current fleet
   overrides (§4b); the admin approves it, and only then is it stored in
   `jsonData`. Nothing changes silently, which matters most for alert rules.
4. **Re-run on demand.** A button in the config editor, and a check that
   warns when an approved edition's fingerprint has disappeared (an
   exporter was replaced), feeding capability discovery (§5).

### 10f. Provenance

Every synthesized frame says how it was made, extending the `derived_from`
the verb layer already sets: `meta.custom.semantic` carries the canonical
metric, the edition id and the semconv version. A drilldown can then show
"CPU utilization (from node_exporter)", and a surprising graph can be traced
to the recipe that produced it.

### 10g. Phases

1. **ΔS1 — generated vocabulary** (implemented). `semantic/` embeds
   `generated/semconv.json`: every registry attribute (type, enum members,
   template keys, stability, deprecation) and metric (instrument, unit,
   referenced attributes) of semconv 1.46.0, with the release archive's
   SHA-256 pinned so the same version can't regenerate differently.
   `mage semantic:generate` regenerates it; the version lives in
   `semantic/internal/gen`. Queries whose filter or group-by keys are
   deprecated get an info notice naming the replacement, and a test keeps
   the hand-written key tables off deprecated keys.
   Not replaced: `lokiLogLabels`, `serviceResourceLabels` and the verb
   metric catalog turned out not to be semconv data. The first two map
   canonical keys onto one fleet's label names (`namespace`, `pod`,
   `cluster`), which is fleet-override and recipe territory (§4b, ΔS3); the
   catalog names the verb layer's own derived metrics (`service.call.rate`),
   which ΔS3's dictionary entries will define.
2. **ΔS2 — receivers and the Prometheus translation.** Harvest the
   receivers' `metadata.yaml`; generate the Prometheus edition of every OTel
   metric, so OTel data stored in Prometheus resolves with no curation.
3. **ΔS3 — the host-metrics triangle.** Curated recipes for OTel
   `hostmetrics`, node_exporter and Telegraf across the ~20 host metrics of
   §4a's first dictionary. One domain, three sources, exercising renames,
   recipes and discovery end to end.
4. **ΔS4 — discovery and approval** in the config editor (10e), with
   provenance on frames (10f).
5. **ΔS5 — widen.** kube-state-metrics, cAdvisor, more Telegraf inputs; for
   the long tail of exporters, rename *suggestions* drafted at development
   time from HELP text and receiver metadata (a cheap model is fine here),
   reviewed and tested before they are committed, per §9's rule that no
   model sits in the translation path.

### 10h. Risks

- **Semantics, not just names.** Temporality (cumulative vs delta), units
  (seconds vs milliseconds, ratio vs percent) and attribute sets that don't
  line up (node_exporter's `mode` vs semconv's `cpu.mode` values) are where
  a recipe goes plausibly wrong. A plausible wrong graph is worse than an
  error: recipes declare their unit and temporality, and discovery checks
  them against the metadata API.
- **Semconv churn.** Pinning (§9) plus generated deprecation renames keeps
  upgrades a reviewed regeneration, not a surprise.
- **Ambiguous fingerprints.** A metric name alone can collide across
  exporters; fingerprints may require a label or a companion metric, and
  discovery reports low-confidence matches instead of applying them.
- **Recipe sprawl.** Curated packs stay limited to sources that cover most
  fleets; everything else gets renames or nothing, and capability discovery
  says so honestly.
