import { DataSourceInstanceSettings, ScopedVars } from '@grafana/data';
import { DataSourceWithBackend, getTemplateSrv } from '@grafana/runtime';
import { ObjectDataSourceOptions, ObjectQuery } from './types';
import { collectVariables, findLink } from './variables';

// Queries run in the backend, which resolves each query's link from the datasource settings,
// so panels and alert rules behave the same. Verb queries (docs/verbs-layer.md) carry their
// target datasource and canonical params; the backend synthesizes the dialect there.
export class DataSource extends DataSourceWithBackend<ObjectQuery, ObjectDataSourceOptions> {
  constructor(public instanceSettings: DataSourceInstanceSettings<ObjectDataSourceOptions>) {
    super(instanceSettings);
  }

  filterQuery(query: ObjectQuery): boolean {
    return !query.hide && Boolean(query.linkId || query.name || query.verb);
  }

  applyTemplateVariables(query: ObjectQuery, scopedVars: ScopedVars): ObjectQuery {
    if (query.verb) {
      // Verb queries carry canonical params; link-variable collection doesn't apply
      return query;
    }
    const link = findLink(this.instanceSettings.jsonData.queryLinks, query);
    if (!link) {
      return query;
    }
    const variables = collectVariables(link, getTemplateSrv(), scopedVars);
    return Object.keys(variables).length ? { ...query, variables } : query;
  }
}
