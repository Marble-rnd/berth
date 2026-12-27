# Configuration: what your leases receive

Each person has one YAML document, stored in the ConfigMap `berth-delegation` in their namespace. Edit it with `berth config edit`, load a file
with `berth config FILE`, show it with `berth config show`, lint it with `berth config check`. It applies to leases started after you save.
Unknown keys and mistakes produce warnings; the config is stored anyway.

```yaml
aws:
  region: us-east-2             # sets AWS_REGION and AWS_DEFAULT_REGION in the lease
  tiers: [4cores, 16cores]      # which tiers get AWS credentials (default: all); source: none turns them off
kube:
  eks:                          # kubeconfig for these clusters is prepared in the lease (needs AWS credentials)
    - { name: staging, region: us-east-2 }
env:                            # the name is an allow-list entry
  - { name: GITHUB_TOKEN }
  - { name: NPM_TOKEN, modes: [ephemeral, home], tiers: [4cores, 16cores] }
files:                          # laptop files, delivered read-only to /run/berth/files
  - { src: ~/.npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }
lease:                          # ask for less than the policy maximum, never more
  ttl: 4h
shell: zsh                      # the login shell berth exec opens: bash, zsh or sh (default: bash when the lease has it, else sh)
```

## Sending it again: `berth refresh`

A running lease keeps what it started with. `berth refresh [LEASE]` sends again what your config delegates: your AWS session (it is also kept fresh while a
shell is open) and your delegated files (the lease sees the new content within about a minute). `--only aws` or `--only files` sends one of them.
Environment variables cannot be sent again: a process's environment is fixed when it starts, so `--only env` says so, and the answer is a new lease.
A lease that started without delegated files cannot get them later.

## `aws`

The credentials themselves are **not** chosen here: pass `berth up --aws-profile NAME` or set `AWS_PROFILE`. Profile names belong to a laptop.
`berth info` shows which credentials a lease would get, without printing them. See [architecture](architecture.md#credentials) for the order.

## `env`

`name` is an allow-list entry. Its value comes from your shell when it is set at `berth up` (`from: auto` or `shell`), else from a secret stored with
`berth secret create NAME` (`from: auto` or `secret`). `modes` (`ephemeral`, `home`) and `tiers` narrow where it is delivered. If neither has a
value you get a warning and the lease starts without it. Names that berth manages (`PATH`, `HOME`, `USER`, `AWS_*`, `BERTH_*`, ...) are refused.

## `files`

`src` is a file on your machine (`~` is expanded). It is copied into a Secret and mounted read-only at `/run/berth/files/<name>` (`name` defaults
to the file name without its leading dot). `env` names a variable that points at the copy (npm reads `NPM_CONFIG_USERCONFIG`). `link` also creates a
symlink in the lease's home, for tools that ignore the variable; a real file already there is never replaced, and a link berth made earlier is
removed when it is no longer in the config. Files over 256 KiB are skipped. Paths under `~/.aws`, `~/.kube` and `~/.ssh` get a warning.

## `shell`

The login shell that `berth exec LEASE` opens when you give no command: `bash`, `zsh` or `sh`, a name and never a path. Without it, a lease gives you bash when it has one,
else sh. `berth up --shell NAME` (or `berth run --shell NAME`) chooses for one lease and wins; then comes the environment variable `BERTH_SHELL`; then this setting. A name
berth does not know is refused when it comes from the flag or the variable, and is only a warning here (the config is stored either way). A shell the lease does not have, such
as zsh with `--tools none` on a bare Alpine, falls back to the default and says so in the shell. See [toolbox](toolbox.md#choosing-your-shell).

## `lease`

`grace`, `idle` and `ttl` as `30`, `30s`, `5m` or `8h`. The environment variables `BERTH_GRACE`, `BERTH_IDLE` and `BERTH_TTL` win over the config.
A value above the policy maximum is clamped, with a note.

## Environment variables of the client

`BERTH_CONTEXT` (kubeconfig context), `BERTH_SHELL` (the login shell, like `shell:`), `BERTH_USER` (the principal; default `$USER`), `BERTH_WORKDIR` (default
`/home/runner/work`; must be under `/home/runner`), `BERTH_WORK_SIZE`, `BERTH_HOME_SIZE`, `BERTH_HOME_SC`, `BERTH_HOME_ACCESS`,
`BERTH_HOST_GATEWAY`, `BERTH_JOB_KEEP`, `BERTH_QUIET`, and `BERTH_MAX_PODS`, `BERTH_MAX_CPU`, `BERTH_MAX_MEM`,
`BERTH_MAX_STORAGE` (quota used when the policy sets none).

**The lease image** is named by the person (`berth up IMAGE`) and comes from the policy's `images:` (see [policy.md](policy.md)): the person never gives a
reference. `BERTH_IMAGE` is honored only on a kind cluster, where it replaces the reference only (the image and tier names are still checked); anywhere
else it is ignored and `berth up` says so.

**Which cluster berth acts on.** A kind cluster is always fine. Any other cluster is used when you name it (`--context NAME`, short `-c NAME`, or `BERTH_CONTEXT`; the flag wins).
If you name nothing and your current kubectl context is not kind, berth refuses and says which context it was: it is easy to be in staging or
production without noticing, and `berth up` creates a namespace and a pod. (`BERTH_ALLOW_REMOTE` no longer exists: name the cluster.)
