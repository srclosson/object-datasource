import { DataSourceJsonData } from '@grafana/data';
import { DataQuery } from '@grafana/schema';

/**
 * One canonical (semantic-convention) filter, e.g. {key: "status.code", op: "=", value: "error"}.
 * Keys are semantic-convention names only; the backend compiles them per target
 * datasource dialect and injects them where a link's query carries ${__filters:raw}.
 * The value is a literal for '=' and '!=', a regex for '=~' and '!~'.
 */
export interface CanonicalFilter {
  key: string;
  op: '=' | '!=' | '=~' | '!~';
  value: string;
}

/**
 * A panel's or alert rule's query: a reference to a query link, which the backend resolves
 * from the datasource settings each time it runs
 */
export interface ObjectQuery extends DataQuery {
  linkId?: string;
  /** The link's path in the tree, for display and for links saved before they had ids */
  name?: string;
  /** Values of the dashboard variables the link's query uses, filled in when the query runs */
  variables?: Record<string, string | string[]>;
  /** Canonical filters applied to the link's operation; compiled per dialect server-side */
  filters?: CanonicalFilter[];
  /**
   * Verb: a canonical question (verb layer, docs/verbs-layer.md) instead of a link link.
   * The backend synthesizes the target dialect's whole query. When set, linkId/name are ignored.
   */
  verb?: Verb;
  /** The datasource the verb runs against */
  target?: { uid: string; type?: string };
  /** The verb's canonical parameters (never dialect terms) */
  params?: Record<string, string | string[]>;
}

/**
 * The verb catalog, mirroring the backend's (pkg/verbs.go knownVerbs,
 * knownMetrics, and pkg/filters.go's dialect maps).
 * TestVerbCatalogMatchesEditor fails when the two drift apart.
 */
export type Verb = 'services' | 'dependencyGraph' | 'aggregate' | 'logs';

export const VERBS: Verb[] = ['services', 'dependencyGraph', 'aggregate', 'logs'];

/** Datasource types a verb can be asked of */
export const VERB_TARGET_TYPES = ['prometheus', 'victoriametrics', 'grafana-victoriametrics-datasource', 'loki'];

/** Canonical metrics the aggregate verb knows (the dictionary's first entries) */
export const VERB_METRICS = [
  { value: 'service.call.rate', label: 'Call rate per service (req/s)' },
  { value: 'service.p95.latency', label: 'p95 latency per service (ms)' },
  { value: 'service.resource', label: 'Where the service runs (target_info series per resource label set)' },
  { value: 'service.latency.histogram', label: 'Spans per duration bucket' },
  { value: 'dependency.call.rate', label: 'Outbound call rate per destination (req/s)' },
  { value: 'dependency.error.rate', label: 'Outbound error rate per destination (req/s)' },
  { value: 'dependency.p95.latency', label: 'Outbound p95 latency per destination (ms)' },
  { value: 'service.call.resets', label: 'Counter resets per service in the last hour' },
  { value: 'service.call.samples', label: 'Samples per minute on the busiest series per service' },
  { value: 'service.call.raw', label: 'Raw call samples of one service (needs service.name =)' },
  { value: 'pipeline.spanmetrics.spans', label: 'Spans counted by spanmetrics (spans/s)' },
  { value: 'pipeline.accepted.spans', label: 'Spans accepted by the collector (spans/s)' },
  { value: 'pipeline.exported.spans', label: 'Spans exported to Jaeger (spans/s)' },
  { value: 'pipeline.written.spans', label: 'Spans written by Jaeger (spans/s)' },
  { value: 'log.volume', label: 'Log lines (Loki)' },
];

/**
 * These are options configured for each DataSource instance
 */
export interface ObjectDataSourceOptions extends DataSourceJsonData {
  queryLinks?: QueryLink[];
  /** Metadata of folders in the tree, by path; links inherit it */
  folders?: Record<string, Metadata>;
  cache?: CacheSettings;
  /** Name of a Grafana user whose credentials run query links; used when no service account token is set. Works in every org the user belongs to. */
  basicAuthUser?: string;
}

export interface CacheSettings {
  /** Seconds results are reused unless a folder or link says otherwise; 0 means 30, negative turns the cache off */
  defaultTtl?: number;
  /** host:port of a Redis server to share the cache through; without one, each plugin process caches in memory */
  redisAddress?: string;
  redisDb?: number;
}

/**
 * Value that is used in the backend, but never sent over HTTP to the frontend
 */
export interface ObjectSecureJsonData {
  serviceAccountToken?: string;
  /** Password of a Grafana user running query links; used when no service account token is set */
  basicAuthPassword?: string;
  redisPassword?: string;
}

export interface QueryLink {
  id?: string;
  name?: string;
  uid?: string;
  query: DataQuery;
  metadata?: Metadata;
}

/** Decorates the data under a folder or query link */
export interface Metadata {
  description?: string;
  unit?: string;
  displayName?: string;
  labels?: Record<string, string>;
  /** References such as runbooks and manufacturers' pages, clickable on the data */
  links?: Reference[];
  min?: number;
  max?: number;
  /** Levels above which the data needs attention, lowest first */
  thresholds?: Threshold[];
  /** Queries against other datasources whose results become labels */
  labelLookups?: LabelLookup[];
  /** Seconds results are reused; 0 turns caching off for this node */
  cacheTtl?: number;
}

export interface Reference {
  title: string;
  url: string;
}

export interface Threshold {
  value: number;
  color: string;
}

/**
 * A query whose results become labels: a table's columns, or a series' labels. With
 * matchLabel, each series gets the row whose matchColumn (default: the same name) equals the
 * series' matchLabel; without it, every series gets the first row.
 */
export interface LabelLookup {
  uid?: string;
  query: DataQuery;
  matchLabel?: string;
  matchColumn?: string;
}

export const newLinkId = (): string =>
  typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID()
    : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
