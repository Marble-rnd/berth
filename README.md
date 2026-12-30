# berth

**Lease a throwaway machine from your Kubernetes cluster, work in it, and give it back.**

`berth` gives each developer (and each agent) their own short-lived pod to run builds, tests and whole docker-compose stacks on, instead of on a
laptop. The pod runs **Docker without privileges** (rootless, in a user namespace), starts in seconds, and ends itself when the last shell closes.
It is one static binary and a few ConfigMaps. There is no server to run.

> **Status: alpha.** It works end to end (see [Tested](#tested)) and the Helm chart enforces the policy on the cluster, but it has only been run
> on [kind](https://kind.sigs.k8s.io/). On any other cluster berth acts only on a context you name (`--context NAME`, `-c NAME` or `BERTH_CONTEXT`), not on
> whatever your current kubectl context happens to be. See [Roadmap](#roadmap).

```console
$ berth up debian13 --name work
class human, image debian13, tier x86-4; ends 30s after your last session closes, 5m after it starts if you never open one, 8h at the latest
tools: curl, git, jq, nvm, rsync, ssh, uv, yq
aws: delivering profile dev (--aws-profile), expires 2026-12-17T21:05:00Z
lease work (x86-4, home: ephemeral) in berth-alice; waiting for dockerd...
ready in 9.4s: berth exec work

$ berth exec work
── berth lease work · x86-4 (4 CPU / 8Gi) · home: ephemeral
  PATH                               KEEPS      WHAT                       BACKING
  /home/runner                       ephemeral  your home                  emptyDir on node disk
  /home/runner/work                  ephemeral  work dir (repos)           emptyDir on node disk, limit 50Gi
runner@work:~$ docker compose up -d --wait && ./run-e2e.sh
runner@work:~$ exit
lease work has no sessions left: it ends in 30s unless you reattach (berth exec work); end it now with: berth down work
$ berth down work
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
- **One-off commands and jobs** for scripts and agents: `berth run IMAGE COMMAND` (a new lease, one command, then the lease is gone, exit code kept) and `berth exec -d` with `top`, `logs`, `wait` and `kill`. No terminal needed.
- **Tools, not fat images.** A lease can run a bare `debian:13` or `alpine:3.22`; the toolbox mounts `git`, `curl`, `ssh`, `rsync`, `jq`, `yq`, `nvm`, `uv`, the shells `bash` and `zsh` and the editors `micro`, `nano` and `vim`, and `htop` (and `gh`, `kubectl` on request) into it, on glibc and musl alike; `~/.local/bin` is always on PATH for what you install yourself: `berth up debian13 --tools +gh,-nvm`, `berth tool ls`. See [docs/toolbox.md](docs/toolbox.md). Pick your login shell with `shell: zsh` in `berth config` or `berth up --shell zsh` (bash when the lease has it, else sh, by default).
- **Copy and paste work from a lease.** Text a program in the lease copies (Claude Code, vim, tmux, using OSC 52) also lands on your local clipboard, even in
  terminals that ignore that sequence (ddterm, GNOME Terminal). A lease can write to your clipboard, never read it; turn it off with `clipboard: off`
  (see [docs/config.md](docs/config.md#clipboard)).
- **Copy and sync**: `berth cp` (scp-style, always recursive, with a progress line on a slow copy) and `berth rsync` (real rsync). To have a folder in every lease, list it under `sync:` in `berth config` (for example `~/.claude`, with the big parts excluded and a size cap): `berth up` copies it when the lease starts and `berth sync` sends the changes later (`berth sync --dry-run` shows what would go). Copies are gzip compressed and, when big, split over several connections; a `.berthignore` (the syntax of `.gitignore`) in the folder leaves more out and brings back what `.gitignore` ignores. See [docs/config.md](docs/config.md#sync).
- **Claude Code in a lease.** `berth up IMAGE --claude`, run in a project folder, installs Claude Code (the official installer, your version), logs it in, copies your
  Claude config, the folder's code (from GitHub when it is a GitHub repository: only your own changes are sent; git-ignored files stay home) and its sessions, and brings new sessions back when your last shell closes. `--claude=config`
  is the light mode for an agent. A lease is not trusted: nothing it sends back decides a place on your machine (see [docs/claude.md](docs/claude.md)).
- **Ephemeral by default.** `--home` gives you a persistent home (one at a time); the work directory and Docker's storage are always local and
  ephemeral. `berth exec LEASE` (a shell) prints what survives and what does not.
- **One binary, no dependencies.** Linux and macOS, Intel and Apple Silicon. It talks to the Kubernetes API itself and reads AWS credentials with
  the AWS SDK: no `kubectl`, `aws`, `jq`, `yq` or `tar` needed (`rsync` only for `berth rsync`). Kubeconfigs for EKS (`kube: eks:` in your config) are made on your machine and need only the `eks-auth` tool in the lease.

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
$ bin/berth admin policy apply examples/policy.yaml   # optional: images, tiers and limits per class
$ bin/berth image ls                                  # what you may start
$ bin/berth up IMAGE                                  # says when it is ready; with no images in the policy, just `bin/berth up`
$ bin/berth exec LEASE                                # a shell in it
$ bin/berth down LEASE
```

On a real cluster you need Kubernetes with user-namespace support for pods, `/dev/net/tun` on the nodes, and a container runtime and kernel that
support idmapped mounts. For a shared cluster, install the Helm chart: namespaces, quotas, RBAC, the policy, and admission policies that enforce it
([charts/berth](charts/berth/README.md)).

## Commands

berth speaks Docker's and Compose's words. A *lease* is the pod you work in; an *image* is what runs in it; a *tier* is a size on a platform.

| Command | What it does |
|---|---|
| `berth up IMAGE [--name N] [--tier T] [--home] [--sudo] [--ttl D]` | start a lease and say when it is ready (`ready in 9.4s: berth exec NAME`; the name alone on stdout when captured). Always detached. With no `--name` it is called `<you>-<image>-<4 characters>` |
| `berth run [-d] [--keep S] IMAGE COMMAND...` | a new lease, one command, output streamed, exit code kept, then the lease is removed. `-d` runs it as a job and returns |
| `berth exec [-d] [-e K=V] [-w DIR] LEASE [COMMAND...]` | run a command in a lease; with no command, open a shell. `-d` starts a job and prints its number |
| `berth ps [-a] [-q]` | list your leases: image, tier, platform, status, age, when it ends at the latest |
| `berth down [-v] LEASE...` | end leases. `-v` also deletes your persistent home, after asking |
| `berth top LEASE` · `logs [-f] [--tail N] LEASE [JOB]` · `wait LEASE [JOB]` · `kill LEASE [JOB]` | jobs of a lease. With no JOB: the latest |
| `berth cp [-x PATTERN] SRC DST` · `berth rsync ARGS` | copy and sync; the remote side is `LEASE:PATH` or `:PATH` |
| `berth up IMAGE --claude[=config] [--claude-dir DIR]` · `berth claude [LEASE] [-- ARGS]` · `berth claude pull [LEASE]` · `berth claude push [LEASE]` · `berth git plan [DIR]` · `berth git fetch [LEASE]` | Claude Code in a lease: install, login, config, code and sessions; open it in the project folder; bring sessions back |
| `berth sync [--only DST] [--tar] [LEASE]` | copy the folders your config lists under `sync:` into a running lease again (rsync sends only changes) |
| `berth up IMAGE --init 'cmd'` · `--init-file PATH` | run a command or a script inside the lease when it is ready (also `init:` in `berth config`; `--no-init`, `--init-required`) |
| `berth image ls [--all] [--wide]` (`berth images`) · `image inspect NAME` | the images you may start: default tier, vetted tiers, platforms |
| `berth tier ls [--all] [--wide]` · `tier inspect NAME` | the tiers: platform, CPU and memory per lease, where they run |
| `berth info` | your class, whether sudo is allowed, when a lease ends, which AWS credentials a lease would get (no values) |
| `berth refresh [LEASE] [--only aws\|env\|files\|kube] [--aws-profile NAME]` | send a running lease your AWS session, delegated files and the kubeconfig of your `kube.eks` clusters again; `--aws-profile` switches the lease to another profile (environment variables are fixed when a lease starts) |
| `berth config show\|edit\|check\|FILE` | what your leases receive: AWS, env, files |
| `berth secret create\|ls\|rm NAME` | stored secrets, delivered as env variables named in the config |
| `berth admin policy show\|check\|apply FILE` | the admin policy |
| `berth version` | the version (also `berth -v`) |

`--context NAME` (`-c`) or `BERTH_CONTEXT` names the cluster. A kind cluster that is your current context is used without it; any other must be named.
Coming from an older berth? See the [CHANGELOG](CHANGELOG.md) for the old names.

A lease ends `grace` seconds after its last shell closes, `idle` seconds after it starts if nobody ever attaches, and `ttl` seconds after it
starts whatever happens (also enforced by Kubernetes as `activeDeadlineSeconds`). What berth does to set a lease up (init steps, `sync:` and `--claude`
copies, a `berth cp`, the rsync transport) keeps the lease alive while it runs but is **not a shell**: after `berth up` you still have the whole `idle` time to
enter the lease, and the short `grace` starts only after a session of your own (`berth exec`, a command, a job) has closed. Configuration and policy are YAML:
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
delegation, copy and rsync, jobs and `berth run`, class and tier policy, TTL, the home rule, config and an interactive shell on a pseudo-terminal.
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
