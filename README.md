# Object datasource
## Vision
1. Have you ever had users that didn't know the details about how to make a query for a datasource, but needed information from that datasource?
2. Do you just want to provide your users a drop-down showing a model? Much like a folder structure? 

## What does it do?
The object datasource tries to solve the problem between query creators (those knowledgeable about a query language) and query consumers (those knowledgeable about the data a query produces)
Ideally, everyone interacting with data is knowledgeable as both a query creator, and query consumer, but this is often not the case.

The object datasource allows query creators to create meaningful queries, and associate them in a hierarchy that can be accessed by query consumers. 
Query consumers (those who are knowledgeable about how to use and interpret the data) then have much easier access to the data they need to be successful.

## What does it look like?
Query creators write queries in the datasource config like so:
![Query Config](https://github.com/srclosson/object-datasource/blob/main/src/img/query_editor_testdatadb.png?raw=true "Query configuration")


Query consumers access the data through a tree-like hierarchy like so:
![Query Selection](https://github.com/srclosson/object-datasource/blob/main/src/img/query_editor_selection.png?raw=true "Query selection")

## How it runs

Panels and alert rules store only a reference to a query link (`linkId`, plus its `name`). The
backend looks the link up in the datasource settings each time a query runs and sends the link's
query to its target datasource through Grafana's `/api/ds/query`, so editing a link updates every
panel and alert that uses it.

The backend authenticates to Grafana's API in one of three ways, in this order:

- **Pasted service account token:** create a service account that can read and query the
  target datasources, and paste its token into the datasource settings.
- **Basic auth:** set a Grafana user's name and password in the datasource settings instead
  (requires `[auth.basic] enabled = true`). Queries then run as that user, in every
  organization the user belongs to — unlike a token, which is bound to one org. This is how
  one datasource instance serves multiple organizations.
- **Managed:** with the `externalServiceAccounts` feature toggle and
  `[auth] managed_service_accounts_enabled = true`, Grafana creates a service account for the
  plugin from the `iam` permissions in `plugin.json`.

Every query carries the org id of the caller in `X-Grafana-Org-Id`; with basic auth this
switches the organization the queries run in, and with any token it is ignored.

Queries run as that service account, not as the viewer: anyone who can use this datasource sees
what its links return. Give the service account only the datasources the links need.

Dashboard variables in a link's query (`$var`, `${var:format}`) are filled in from the dashboard.
Alert rules have no dashboard variables, so links used in alerts shouldn't depend on them.

## Metadata

Folders and query links carry metadata that decorates their data: a description, unit, display
name, min/max, thresholds, labels, and links to runbooks, explanations or manufacturers' pages.
Metadata set on a folder applies to every link under it. A link's own values win, labels merge
(the link's win), and links accumulate down the tree.

Labels can also come from other datasources. A label lookup is a query whose results become
labels: a table's columns (an asset database, say) or a series' labels (a Prometheus `_info`
metric). With a match label, each series gets the row whose column matches it, e.g. each `host`
gets its own `manufacturer` and `location`; without one, every series gets the first row. A
series keeps its own labels first, then lookups', then static labels. Lookups are cached for a
minute, and one that fails becomes a warning on the panel rather than an error.

The metadata reaches results three ways:

- **Field config**: panels show the unit, display name (`${__field.labels.x}` works),
  description, min/max, threshold colors and clickable links without any panel setup.
- **Labels** on every series, so alert rules can group and route on them.
- **Frame metadata** (`meta.custom.objectDatasource`): the link's tree path and full metadata,
  for transformations and other plugins.

In the datasource settings, **Preview** runs a link's or a lookup's query and shows what comes
back. It runs as you, in the browser, over the last 6 hours.

## Query cache

Results are cached, so dashboards on popular links come back fast and the sources behind them
get fewer queries:

- **Where:** in Redis when the settings name one (shared by every Grafana, and kept across
  plugin restarts), otherwise in each plugin process's memory (up to 64 MB).
- **How long:** 30 seconds by default, set for the datasource, and per folder or link like
  other metadata. `0` on a folder or link turns caching off for it, e.g. for live data.
- **Moving ranges:** a range like "the last hour" is rounded to the cache time, so refreshes
  within it share one entry. Data can be up to about twice the cache time old. Ranges shorter
  than ten cache times aren't rounded.
- **Identical queries at once** (many viewers, or panels on the same link) make one trip to the
  source.
- **Alert rules** always query the source, and the source is told the query is from one.
- **Safety:** a cache failure never fails a query; it goes to the source. Only successful
  results are cached, and editing a link changes its cache key. Metadata is applied after the
  cache, so changes to it show at once.
- **Metrics:** `grafana_object_datasource_cache_requests_total{result}` counts hits, misses,
  shared queries, bypasses and cache errors.

## Development

Requirements: Node 20+, Yarn 1, Go (the version in `go.mod`), and [mage](https://magefile.org).

```bash
yarn install
yarn dev          # build the frontend and rebuild on change
mage -v           # build the backend for all platforms
yarn typecheck && yarn lint && yarn test:ci && go test ./pkg/...
```

The canonical vocabulary (OpenTelemetry semantic conventions, pinned in
`semantic/internal/gen`) is generated into `semantic/generated/`. Never edit it by hand;
regenerate it with `mage semantic:generate`, and bump the pinned version there.

### Running it locally

With Docker installed, build the plugin once, then start a Grafana that loads it from `dist/`:

```bash
yarn build && mage -v
yarn server              # Grafana at http://localhost:3000, anonymous admin, unsigned plugin allowed
```

Keep `yarn dev` running for frontend changes and hard-reload the browser. After rebuilding the
backend with `mage -v`, restart Grafana (`docker compose restart grafana`) so it starts the new
binary. Set `GRAFANA_VERSION` (default `latest`) to test against another Grafana version.

This setup turns on anonymous admin access: use it only on your own machine.

## Learn more

- [Build a data source backend plugin tutorial](https://grafana.com/tutorials/build-a-data-source-backend-plugin)
- [Grafana documentation](https://grafana.com/docs/)
- [Grafana Tutorials](https://grafana.com/tutorials/) - Grafana Tutorials are step-by-step guides that help you make the most of Grafana
- [Grafana UI Library](https://developers.grafana.com/ui) - UI components to help you build interfaces using Grafana Design System
- [Grafana plugin SDK for Go](https://grafana.com/docs/grafana/latest/developers/plugins/backend/grafana-plugin-sdk-for-go/)
