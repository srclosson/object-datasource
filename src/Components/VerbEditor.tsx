import React from 'react';
import { InlineField, InlineFieldRow, InlineSwitch, Select, Input } from '@grafana/ui';
import { getDataSourceSrv } from '@grafana/runtime';
import { ObjectQuery, VERBS, VERB_METRICS, Verb } from '../types';

// The verb editor: pick a question (verb), the datasource it should be asked of,
// and the verb's canonical parameters. The backend synthesizes the whole query
// (docs/verbs-layer.md). No dialect is ever typed here.

const verbLabels: Record<Verb, string> = {
  services: 'Services — what exists?',
  dependencyGraph: 'Service graph — who talks to whom?',
  aggregate: 'Aggregate — how much / how fast?',
};

const verbTargets = () =>
  getDataSourceSrv()
    .getList()
    .filter((ds) =>
      ['prometheus', 'victoriametrics', 'grafana-victoriametrics-datasource', 'loki'].includes(ds.type)
    )
    .map((ds) => ({ label: `${ds.name} (${ds.type})`, value: ds.uid, type: ds.type }));

export const VerbEditor = ({ query, onChange, onRunQuery }: Props) => {
  const verb = query.verb;
  const target = query.target?.uid
    ? verbTargets().find((t) => t.value === query.target?.uid)
    : undefined;

  return (
    <div>
      <InlineFieldRow>
        <InlineField label="Ask (verb)" labelWidth={14} tooltip="A canonical question; the backend translates it">
          <Select<Verb>
            width={34}
            aria-label="Verb"
            options={VERBS.map((v) => ({ label: verbLabels[v], value: v }))}
            value={verb}
            onChange={(v) => {
              onChange({ ...query, verb: v?.value, linkId: undefined, name: undefined });
              onRunQuery();
            }}
          />
        </InlineField>
        <InlineField label="Ask it of" labelWidth={14}>
          <Select
            width={26}
            aria-label="Verb target datasource"
            options={verbTargets()}
            value={target}
            onChange={(t) => {
              onChange({ ...query, verb, target: t ? { uid: t.value!, type: t.type } : undefined });
              onRunQuery();
            }}
          />
        </InlineField>
      </InlineFieldRow>
      {verb === 'aggregate' && (
        <InlineFieldRow>
          <InlineField label="Metric" labelWidth={14}>
            <Select
              width={34}
              aria-label="Aggregate metric"
              options={VERB_METRICS}
              value={query.params?.metric ? String(query.params.metric) : undefined}
              onChange={(m) => {
                onChange({ ...query, verb, params: { ...query.params, metric: m?.value ?? '' } });
                onRunQuery();
              }}
            />
          </InlineField>
          <InlineField label="Group by" labelWidth={10} tooltip="Canonical grouping; service_name today">
            <Input
              width={24}
              value={query.params?.by ? String(query.params.by) : 'service_name'}
              onChange={(e) =>
                onChange({ ...query, verb, params: { ...query.params, by: e.currentTarget.value } })
              }
              onBlur={onRunQuery}
            />
          </InlineField>
        </InlineFieldRow>
      )}
      <InlineFieldRow>
        <InlineField label="Verb mode" labelWidth={14} tooltip="Turn off to go back to picking a query link">
          <InlineSwitch
            value={true}
            onChange={() => {
              // Leaving verb mode: drop the verb, keep filters for links
              const { verb: _v, target: _t, params: _p, ...rest } = query;
              onChange({ ...rest });
              onRunQuery();
            }}
          />
        </InlineField>
      </InlineFieldRow>
    </div>
  );
};

type Props = {
  query: ObjectQuery;
  onChange: (q: ObjectQuery) => void;
  onRunQuery: () => void;
};
