# berth

**Lease a throwaway machine from your Kubernetes cluster, work in it, and give it back.**

`berth` gives each developer (and each agent) their own short-lived pod to run builds, tests and whole docker-compose stacks on, instead of on a
laptop. The pod runs **Docker without privileges** (rootless, in a user namespace), starts in seconds, and ends itself when the last shell closes.
It is one static binary and a few ConfigMaps. There is no server to run.

> **Status: alpha.** It works end to end (see [Tested](#tested)) and the Helm chart enforces the policy on the cluster, but it has only been run
> on [kind](https://kind.sigs.k8s.io/). On any other cluster berth acts only on a context you name (`BERTH_CONTEXT=...` or `--context`), not on
> whatever your current kubectl context happens to be. See [Roadmap](#roadmap).

```console
$ berth up node26 work
limits: class=human image=node26 tier=x86-4 grace=30s idle=5m ttl=8h
aws: delivering profile dev (--aws-profile), expires 2026-12-17T21:05:00Z
lease work (x86-4, home: ephemeral) in berth-alice; waiting for dockerd...
ready: berth shell work

$ berth shell work
── berth lease work · 4cores (3500m CPU / 6Gi) · home: ephemeral
  PATH                               KEEPS      WHAT                       BACKING
  /home/runner                       ephemeral  your home                  emptyDir on node disk
  /home/runner/work                  ephemeral  work dir (repos)           emptyDir on node disk, limit 50Gi
runner@work:~$ docker compose up -d --wait && ./run-e2e.sh
runner@work:~$ exit
lease work has no sessions left: it ends in 30s unless you reattach (berth shell work)
```

## Why

- Laptops are weak, and an end-to-end environment (a database, a queue, ten services) does not fit on one.
- CI already runs these jobs on bigger machines. A lease uses the same kind of machine and, if you want, the same image.
- Agents need machines to run payloads on, with their own identity and their own limits.
- Privileged containers are a bad answer to "I need Docker". berth's pods are not privileged.

## What you get

- **Rootless Docker in an unprivileged pod** (`hostUsers: false`, no `privileged: true`). `docker`, `docker compose` and containers that publish
  ports all work; `host.docker.internal` reaches them.
- **Images** (what people start, pinned) and **sizes ("tiers", each with the nodes it runs on)**, kept apart: an image lists the tiers it is vetted for, and `berth up IMAGE --tier T` picks one. **Limits per principal class**: how long a lease lives, how many you may have, which images and tiers you may use. An admin sets
  them in one ConfigMap; a person may ask for less, never more.
- **Credentials delegation** that never touches the home: your AWS session (SSO, assume-role; long-lived keys are refused unless you insist),
  environment variables you name, and files you name (an `.npmrc`) are delivered to a memory-backed volume.
- **Detached jobs** (`berth run`, `logs`, `wait`, `kill`) for scripts and agents: no terminal needed, exit codes preserved.
- **Copy and sync**: `berth cp` (scp-style, always recursive) and `berth rsync` (real rsync).
- **Ephemeral by default.** `--home` gives you a persistent home (one at a time); the work directory and Docker's storage are always local and
  ephemeral. `berth shell` prints what survives and what does not.
- **One binary, no dependencies.** Linux and macOS, Intel and Apple Silicon. It talks to the Kubernetes API itself and reads AWS credentials with
  the AWS SDK: no `kubectl`, `aws`, `jq`, `yq` or `tar` needed (`rsync` only for `berth rsync`).

## How it works

```
 laptop or agent                     your cluster
┌─────────────┐   Kubernetes API   ┌─────────────────────────────────────────────┐
│   berth     │ ─────────────────▶ │ namespace berth-<user>                      │
└─────────────┘                    │   ResourceQuota, your config and secrets    │
                                   │   Pod  <-- berth-base image                 │
                                   │     rootless dockerd, /opt/berth/berth-init │
                                   │ namespace berth-system                      │
                                   │   ConfigMap berth-policy  (admin)           │
                                   └─────────────────────────────────────────────┘
```

A namespace per principal carries the quota and the principal's own config. The policy is one admin-owned ConfigMap. A lease is one pod plus
a few objects that are garbage-collected with it. The client is stateless. See [docs/architecture.md](docs/architecture.md).

## Quick start (kind)

You need Docker, [kind](https://kind.sigs.k8s.io/), a berth-compatible image (see [docs/image-contract.md](docs/image-contract.md)) and `go`
(or a release binary).

```console
$ docker build -t berth/kind-node hack/kind-node      # kind's node image without the DMI overmounts, see docs/development.md
$ kind create cluster --name berth --image berth/kind-node
$ kind load docker-image <your image> --name berth
$ make build
$ export BERTH_CONTEXT=kind-berth BERTH_IMAGE=<your image>
$ bin/berth policy apply examples/policy.yaml      # optional: limits per class and tier
$ bin/berth up IMAGE              # BERTH_IMAGE replaces the reference on kind; with no images in the policy, just `bin/berth up`
$ bin/berth shell
```

On a real cluster you need Kubernetes with user-namespace support for pods, `/dev/net/tun` on the nodes, and a container runtime and kernel that
support idmapped mounts. For a shared cluster, install the Helm chart: namespaces, quotas, RBAC, the policy, and admission policies that enforce it
([charts/berth](charts/berth/README.md)).

## Commands

```
berth up IMAGE [name] [--tier T] [--home] [--aws-profile P]  create a lease from a policy image, in its tier or another it is vetted for
berth shell [name]                                   a shell; more shells attach to the same pod
berth exec [name] -- cmd                             run a command as a session; its exit code is yours
berth cp [-x PATTERN] SRC DST                        copy; the remote side is LEASE:PATH or :PATH
berth rsync ARGS                                     real rsync with a lease as the remote side
berth run [name] -- cmd                              a detached job; berth jobs | logs [-f] | wait | kill
berth ls | down [name]                               list / end leases
berth config show|edit|check|FILE                    what your leases receive: AWS, env, files
berth secret set|delete|ls NAME                      stored secrets, delivered as env vars named in the config
berth limits [--all]                                 your class, the images you may start, the tiers, when a lease ends
berth aws                                            which AWS credentials a lease would get (no values)
berth policy show|check|apply FILE                   the admin policy
```

A lease ends `grace` seconds after its last shell closes, `idle` seconds after it starts if nobody ever attaches, and `ttl` seconds after it
starts whatever happens (also enforced by Kubernetes as `activeDeadlineSeconds`). Configuration and policy are YAML:
[docs/config.md](docs/config.md), [docs/policy.md](docs/policy.md), [examples/](examples/).

## Security model

- The pod is **not privileged**. It runs in a user namespace: root in the pod is an unprivileged user on the node. It does need an unmasked
  `/proc`, seccomp and AppArmor unconfined, and `/dev/net/tun`, so treat it as a less hardened pod than usual, and run it on its own node pool.
- Credentials are delivered as Kubernetes Secrets owned by the pod, mounted in memory, and never written to the home. They are as visible as
  anything else a person with access to the namespace can read: restrict who can read `berth-*` namespaces with RBAC.
- **A client cannot be trusted to enforce limits.** The TTL is also a Kubernetes deadline, but quotas, class labels and the policy need RBAC and
  admission policies to bind people who bypass the CLI. These are on the roadmap.

Report vulnerabilities privately: see [SECURITY.md](SECURITY.md).

## Tested

A suite of end-to-end tests drives the binary against a real cluster, on Linux and natively on macOS (Intel): lifecycle and exit codes, credentials
delegation, copy and rsync, detached jobs, class and tier policy, TTL, the home rule, config and an interactive shell on a pseudo-terminal.
Not yet tested: Apple Silicon (same code), in-cluster use by an agent, a real SSO login. Windows is not supported.

## Roadmap

- Tiers and node placement configured in the cluster, not compiled in.
- The overlay: rootless Docker added to any stock image at the start of a lease, instead of a baked-in base image. The `berth-tools` image and its CI are in `overlay/` ([docs/overlay.md](docs/overlay.md)); the client, admission and policy side is next.
- A package cache and warm pools for faster starts; Vault as a credential source for agents and long leases; `berth doctor`.

## Build and test

```console
$ make test        # unit tests
$ make dist        # static binaries for linux and darwin, amd64 and arm64
$ BERTH_CONTEXT=kind-berth BERTH_IMAGE=<image> make e2e
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [docs/development.md](docs/development.md).

## License

[Apache-2.0](LICENSE)
