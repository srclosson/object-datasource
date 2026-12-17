# Contributing

Thanks for helping. Bug reports, ideas and pull requests are all welcome.

## Reporting bugs and asking for features

Open a [GitHub issue](https://github.com/srclosson/object-datasource/issues). For a bug, include
the plugin and Grafana versions, what you did, what you expected and what happened, and any
errors from the panel or the Grafana server log. Report security problems privately instead: see
[SECURITY.md](SECURITY.md).

## Making a change

1. For anything bigger than a small fix, open an issue first so we can agree on the approach.
2. Set up the project as described under [Development](README.md#development) in the README.
3. Add or update tests for what you change: Jest next to the code in `src/`, Go tests in `pkg/`.
4. Before opening the pull request, make sure everything passes:

   ```bash
   yarn typecheck && yarn lint && yarn test:ci && go test ./pkg/...
   ```

5. Keep each pull request to one change, and say in its description what it changes and why.
   Add a line to [CHANGELOG.md](CHANGELOG.md) for anything a user would notice.

Design notes for larger features live in [docs/](docs/).

## License

By contributing, you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE), the license of this project.

## Conduct

Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).
