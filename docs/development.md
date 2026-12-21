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

## Things that were learned the hard way

- An exec with none of stdin, stdout and stderr is rejected by the API; `kube.Exec` defaults stdout to a discard writer.
- A pod being deleted still reports phase `Running` for a few seconds. Treat it as gone (`kube.Terminating`).
- Go's tar writer rounds times to whole seconds by default, which makes a copy look changed to rsync; `tarx` writes PAX headers.
- Under `pipefail`, `cmd | grep -q` can fail with SIGPIPE; capture the output first (in scripts).
