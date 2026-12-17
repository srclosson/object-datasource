# Security policy

## Reporting a vulnerability

Please don't open a public issue for a security problem. Report it privately through
[GitHub's private vulnerability reporting](https://github.com/srclosson/object-datasource/security/advisories/new)
instead, with the steps to reproduce it and the plugin and Grafana versions affected.

You should get a reply within a week. Fixes go into the latest release; older versions are not
patched.

## Security model

Read this before deploying the plugin:

- **Queries run as the plugin, not as the viewer.** The backend sends each link's query to its
  target datasource with its own credentials: a pasted service account token, a Grafana user's
  basic-auth credentials, or a managed service account. Anyone who can query this datasource sees
  whatever its links return, whether or not they could query the target datasources themselves.
  Give those credentials access to only the datasources the links need.
- **Basic auth reaches every org of that user.** With basic auth, each query is sent with the
  caller's `X-Grafana-Org-Id`, so one datasource instance queries in every organization the
  configured user belongs to. Use a dedicated user with the least access that works, and prefer a
  service account token when you only need one organization.
- **Secrets stay in secure settings.** The service account token, the basic-auth password and the
  Redis password are stored in Grafana's encrypted `secureJsonData` and never returned to the
  browser.
- **The Redis cache holds query results.** When a Redis address is set, results from every
  link are stored there for the cache time. Protect that Redis as you would the data itself.
- **The development setup is not for production.** `docker-compose.yaml` runs Grafana with
  anonymous admin access and unsigned plugins allowed.
