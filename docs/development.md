# Development

```console
$ make build            # bin/berth
$ make test             # unit tests
$ make vet fmt
$ make dist             # static binaries for linux and darwin, amd64 and arm64
```

## A local cluster

The end-to-end tests need a cluster that can run the pods berth creates: user namespaces, `/dev/net/tun`, an unmasked `/proc`. kind works with one
fix. Inside a kind node container `/sys` is read-only and has kind's fake DMI files mounted over it, and the kernel refuses a fresh sysfs mount from a
user namespace unless an existing sysfs is writable and not overmounted. `hack/kind-userns-fix.sh [cluster]` makes `/sys` plain on every node. It
is not persistent: run it again after a node container restarts.

```console
$ kind create cluster --name berth
$ hack/kind-userns-fix.sh berth
$ kind load docker-image <an image that follows docs/image-contract.md> --name berth
```

Make sure your inotify limits are generous (`fs.inotify.max_user_instances`), or kube-proxy in kind can fail with "too many open files".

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
