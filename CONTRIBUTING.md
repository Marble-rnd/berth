# Contributing

Thanks for helping. berth is small on purpose: a client and a convention, no server. Changes that keep it that way are the easiest to accept.

## Before you start

- For anything beyond a small fix, open an issue first so we can agree on the shape of it.
- Read [docs/architecture.md](docs/architecture.md). The names of cluster objects, labels and the in-pod paths are a contract shared with the image
  ([docs/image-contract.md](docs/image-contract.md)) and with the shell variant in `contrib/bash`: changing them is a breaking change.

## Development

```console
$ make test vet        # unit tests and go vet
$ gofmt -l cmd internal e2e   # must print nothing
```

Behavior that involves a cluster needs an end-to-end test (`e2e/`, build tag `e2e`); see [docs/development.md](docs/development.md) for a local kind
cluster. Pure logic (policy, config, credential order, the pod spec, tar) is unit tested and should stay easy to test: it takes its inputs as arguments.

## Pull requests

- Keep them focused, with a description of what changed and why. Say how you tested it.
- Add or update tests. A bug fix starts with a test that fails.
- Update the docs and `CHANGELOG.md` for anything a user can see.
- Do not put credentials, account ids or company names in code, tests or examples. Tests use AWS's documented example key.
- By contributing you agree that your work is licensed under the [Apache License 2.0](LICENSE), including its patent grant.

## Conduct

Be kind. See the [Code of Conduct](CODE_OF_CONDUCT.md). Report security problems privately: see [SECURITY.md](SECURITY.md).
