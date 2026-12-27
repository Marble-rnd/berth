# Development

```console
$ make build            # bin/berth
$ make test             # unit tests
$ make vet fmt
$ make dist             # static binaries for linux and darwin, amd64 and arm64
```

## A local cluster

The end-to-end tests need a cluster that can run the pods berth creates: user namespaces, `/dev/net/tun`, an unmasked `/proc`. kind needs one
fix. The kind node entrypoint bind-mounts fake DMI files over `/sys`, and the kernel refuses a fresh sysfs mount from a user namespace unless the
existing `/sys` is not overmounted (the pod fails with `error mounting "sysfs" ... operation not permitted`). `hack/kind-node/Dockerfile` builds a node
image without those mounts. Only the three `mount -o ro,bind /kind/product_*` lines are removed; the nodes then report the host's DMI product uuid.

```console
$ docker build -t berth/kind-node hack/kind-node
$ kind create cluster --name berth --image berth/kind-node
$ kind load docker-image <an image that follows docs/image-contract.md> --name berth
```

For a cluster that already exists, `hack/kind-userns-fix.sh [cluster]` unmounts them by hand on every node; it does not survive a node restart.

Make sure your inotify limits are generous (`fs.inotify.max_user_instances`), or kube-proxy in kind can fail with "too many open files".

## The Helm chart

`charts/berth` is the cluster side (see [its README](../charts/berth/README.md)). `hack/test-chart.sh [context]` installs it on a cluster and checks what it
promises: a restricted user can run a lease, and cannot bypass the policy. The cluster must not already have a hand-made `berth-system`.

```console
$ helm lint charts/berth && make chart-test BERTH_CONTEXT=kind-berth
```

## End-to-end tests

They drive the built binary against a real cluster with a throwaway principal, and clean up after themselves:

```console
$ make build
$ BERTH_CONTEXT=kind-berth BERTH_IMAGE=<image> go test -tags e2e ./e2e/ -v -timeout 25m
```

They are plain Go, so they also run on macOS: cross-compile the test with `GOOS=darwin go test -c -tags e2e -o e2e.test ./e2e/`, copy it next to a `berth`
binary, and run it with `BERTH_BIN=...`. The Mac needs a kubeconfig that reaches the cluster; nothing else.

The tests use fake credentials: AWS's documented example key `AKIAIOSFODNN7EXAMPLE` and a `credential_process` that prints it with an expiry.

## Local-first development (until further notice)

Cutting a release for every change was slow, so for now work is local: no release tags, no multi-arch builds, x86 images only. Full CI and
releases come back later; the workflows are unchanged and still run on main, tags and pull requests.

- **Commit locally.** Push to `main` only at milestones (a push to main starts CI, Release and the overlay build). Between milestones `make wip`
  pushes HEAD to the `wip` branch as a backup; no workflow runs on it.
- **Gates before anything reaches a cluster.** `make check` (gofmt, vet, unit tests with -race, helm lint) needs no cluster.
  `BERTH_CONTEXT=kind-... make check-kind` runs the chart test, the toolbox smoke test, the overlay tests (with tools on debian13 and alpine322) and the images-and-tiers and tools end-to-end tests (real leases through the client, overlay mode) on a kind cluster made with `hack/kind-node`.
  Use a private kubeconfig for a throwaway cluster (`kind create cluster --kubeconfig /tmp/x.kubeconfig`, `KUBECONFIG=/tmp/x.kubeconfig`): `kind create cluster` otherwise switches your current context.
- **Dev images.** `make dev-images` builds `berth`, `berth-tools` and `berth-toolbox` for linux/amd64, tagged `dev-<commit>` (plus a short hash of uncommitted
  changes when the tree is dirty: `hack/devtag.sh`). `make dev-push` pushes them to the public packages (log in first:
  `gh auth token | docker login ghcr.io -u <user> --password-stdin`). They are not scanned or attested, and an arm64 node cannot run them, so arm
  tiers cannot be tried on a cluster in this mode. Old `dev-*` versions are cleaned up by hand from the package settings now and then.
- **Chart to kubeman.** `make dev-vendor KUBEMAN=../kubeman-workers` copies the chart into a kubeman worktree, stamped with the dev tag (the chart's
  default image tags follow it), writes `vendor/charts/berth/.berth-source` (which berth commit, clean or dirty) and checks that kubeman builds and
  the chart renders with the berth Application's values. It commits nothing and removes nothing (files that only the old copy has are listed for a
  person to remove). A person reviews the diff and opens the PR; merging deploys, because Argo CD syncs `marble-workers`.
- **Kind is the main loop;** a real cluster only at milestones, through that PR. Argo CD reverts manual changes (selfHeal).
- **Going back to releases:** cut a release that contains everything, replace the vendored copy with the released OCI chart (`vendor/update.sh`), and
  drop the `.berth-source` marker.

## Things that were learned the hard way

- An exec with none of stdin, stdout and stderr is rejected by the API; `kube.Exec` defaults stdout to a discard writer.
- A pod being deleted still reports phase `Running` for a few seconds. Treat it as gone (`kube.Terminating`).
- Go's tar writer rounds times to whole seconds by default, which makes a copy look changed to rsync; `tarx` writes PAX headers.
- Under `pipefail`, `cmd | grep -q` can fail with SIGPIPE; capture the output first (in scripts).
