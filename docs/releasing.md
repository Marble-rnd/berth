# Releasing

One version for everything. Pushing the tag `v0.2.0` publishes the provisioner image `0.2.0`, the Helm chart `0.2.0` (its `appVersion` is `0.2.0`, which is
the image tag the chart defaults to), and the binaries.

## What runs where

| Event | Workflow | Result |
|---|---|---|
| pull request, push to `main` | `ci.yml` | tests, vet, `govulncheck`, binaries for four platforms, the image builds and starts, `helm lint`, and `hack/test-chart.sh` on a kind cluster (RBAC, admission, provisioner, self-service namespaces; no real lease, CI has no lease image) |
| push to `main` | `release.yml` | image `ghcr.io/marble-rnd/berth:main` and `:sha-<commit>`, multi-arch (amd64, arm64), with an SBOM, a provenance attestation, and a Trivy scan |
| push of a `vX.Y.Z` tag | `release.yml` | the same image also as `:X.Y.Z` and `:X.Y`, then the chart at `oci://ghcr.io/marble-rnd/charts/berth`, the binaries and `SHA256SUMS`, and a GitHub release whose notes are the changelog section |

`:main` and `:sha-*` are for trying a change. Deploy a released version, ideally by digest.

## Cutting a release

1. In `CHANGELOG.md`, rename `[Unreleased]` to `[X.Y.Z] - date` and start a new `[Unreleased]`. The release stops if the section is missing.
2. `git tag vX.Y.Z && git push origin vX.Y.Z` (from `main`, after CI is green).
3. Watch the `Release` workflow. If the Trivy scan fails, fix the cause and cut the next patch version: the failed tag's image already exists in the registry, so do not reuse the number.

`Chart.yaml` keeps a development version; the workflow sets the chart version and appVersion from the tag when it packages.

## One-time setup

- **Package visibility.** GHCR creates a package private on its first push. After the first run, set `berth` and `charts/berth` to *public* under the
  organisation's Packages settings (the image links itself to this repository through a label, so it appears on the repository page). Clusters pull
  anonymously after that.
- **Branch protection** on `main`: require the `CI` checks. The release workflow does not run the tests itself.
- Workflow permissions are per job: only `release.yml` can write packages, and only its `release` job can create the release.

## Installing a release

```console
$ helm install berth oci://ghcr.io/marble-rnd/charts/berth --version 0.2.0 -n berth-system-install --create-namespace -f values.yaml
```

The chart creates the `berth-system` namespace itself, so install the release in another namespace (here `berth-system-install`). To pin the image by
digest, set `provisioner.image.tag` to `0.2.0@sha256:...`.

## Verifying what you pulled

The image carries a build provenance attestation signed by the workflow:

```console
$ gh attestation verify oci://ghcr.io/marble-rnd/berth:0.2.0 --repo Marble-rnd/berth
```

## From a checkout

A checkout's chart defaults to the image `appVersion`, which may not exist as a published tag yet. Set `provisioner.image` yourself:
`make image` builds `berth/berth:dev`, and `kind load docker-image berth/berth:dev` puts it in a kind cluster (`make chart-test` does both).
