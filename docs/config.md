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
sync:                           # laptop FOLDERS, copied into the lease when it starts (and again by berth sync)
  - { src: ~/.claude, dst: .claude, exclude: [projects, jobs, downloads], max: 200MB }
lease:                          # ask for less than the policy maximum, never more
  ttl: 4h
shell: zsh                      # the login shell berth exec opens: bash, zsh or sh (default: bash when the lease has it, else sh)
```

## Sending it again: `berth refresh` and `berth sync`

A running lease keeps what it started with. `berth refresh [LEASE]` sends again what your config delegates: your AWS session (it is also kept fresh while a
shell is open) and your delegated files (the lease sees the new content within about a minute). `--only aws` or `--only files` sends one of them.
Environment variables cannot be sent again: a process's environment is fixed when it starts, so `--only env` says so, and the answer is a new lease.
A lease that started without delegated files cannot get them later. `refresh` does not touch `sync:` folders: those are sent again by `berth sync`
(below), a separate command, because a folder can be large and you decide when to send it.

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
removed when it is no longer in the config. Files over 256 KiB are skipped, and so is a folder (use `sync:` for those). Paths under `~/.aws`, `~/.kube` and `~/.ssh` get a warning.

## `shell`

The login shell that `berth exec LEASE` opens when you give no command: `bash`, `zsh` or `sh`, a name and never a path. Without it, a lease gives you bash when it has one,
else sh. `berth up --shell NAME` (or `berth run --shell NAME`) chooses for one lease and wins; then comes the environment variable `BERTH_SHELL`; then this setting. A name
berth does not know is refused when it comes from the flag or the variable, and is only a warning here (the config is stored either way). A shell the lease does not have, such
as zsh with `--tools none` on a bare Alpine, falls back to the default and says so in the shell. See [toolbox](toolbox.md#choosing-your-shell).

## `sync`

`files:` carries single small files (up to 256 KiB, through a Secret). A folder goes in `sync:`: it is copied into the lease over your own Kubernetes
connection, as `berth cp` does, and is never stored in the cluster.

```yaml
sync:
  - src: ~/.claude                  # a folder on your machine (or one larger file)
    dst: .claude                    # where it lands: below the lease's home (/home/runner); relative, ~/path or /home/runner/path
    exclude: [projects, jobs, downloads, todos, statsig, shell-snapshots]   # names or globs, matched at any depth, like tar --exclude
    max: 200MB                      # size cap (KB, MB, GB; default 100MB): over it the entry is skipped, not copied
    delete: false                   # true: berth sync (with rsync) also removes lease files that are gone from your machine
    modes: [ephemeral, home]        # which leases get it, like env and files
    tiers: [x86-4]
```

- **When.** `berth up` and `berth run` copy each entry once the lease is ready and before they hand it over. A progress line (`sync: ~/.claude -> .claude: sent
  42 MB (5 MB/s)`) appears when an entry takes more than two seconds; `BERTH_QUIET` silences it. `berth sync [LEASE]` copies them again later;
  `--only .claude` picks one entry by its `dst`, `--tar` skips rsync.
- **Only the changes go over** with `berth sync` when your machine and the lease both have rsync (the lease has it by default: `berth tool ls`). Otherwise the
  folder is copied again with tar, which sends everything but writes the same result. The first copy at `berth up` always uses tar.
- **Where it lands matters with `--home`.** The lease has a work volume at `~/work` (fresh for every lease) next to its home. A `dst` under `work/` is on the
  work volume, so it is copied again for every lease and not kept; any other `dst` (`.claude`, `synced/vinny5`) is in the home, which `--home` keeps.
- **It is a merge.** Files that are in the archive are written (replacing the lease's copy); files that exist only in the lease are never removed, so
  edits made inside a lease survive a later `berth sync`, and so does a persistent home (`--home`) between leases. Only `delete: true` removes files, and
  only when rsync does the copy. A single file replaces the file at `dst`.
- **The cap protects the start.** An entry over `max` (counted after `exclude`) is skipped with a message that names its largest top-level parts, for example
  `sync: ~/.claude is 1.7 GB, over the 200 MB cap; skipped. Largest: projects 710 MB, jobs 456 MB, security 283 MB.` The lease starts anyway. Any other problem
  (a missing `src`, a bad `dst`) is also a warning, never a failed start; `berth sync` exits non-zero when an entry fails.
- **Secrets.** A folder with credentials goes into your own lease only, but think before syncing one: `~/.ssh`, `~/.aws`, `~/.kube` and `~/.gnupg` get a
  warning (berth delivers AWS and kube access itself). File names are never printed beyond the entry's own `src`.
- A folder listed under `files:` is skipped with a message that points here.
- `berth info` lists the entries; `berth config check` lints them.

## `clipboard`

```yaml
clipboard: auto      # auto (default) | off.   BERTH_CLIPBOARD=auto|off in your environment wins over the file
```

A program in a lease copies text with the OSC 52 escape sequence: Claude Code ("sent 449 chars via OSC 52"), vim and tmux do. It only reaches your clipboard if
your terminal acts on the sequence, and many do not: terminals built on VTE (GNOME Terminal, ddterm) ignore it, and iTerm2 asks first.

With `auto`, an interactive `berth exec` (a shell, or any command with a terminal) also puts that text on your clipboard itself, with the tool of your machine:
`pbcopy` on macOS, `wl-copy` on Wayland (`WAYLAND_DISPLAY` set), `xclip` or `xsel` on X11 (`DISPLAY` set), `clip.exe` on WSL. The sequence still goes on to
your terminal unchanged, so a terminal that handles it (kitty, iTerm2 with its clipboard setting on) works as before, and the text may be copied twice.
On Linux the text also goes to the **primary selection**, because VTE terminals (GNOME Terminal, ddterm) paste the clipboard with Ctrl+Shift+V but the primary
selection with Shift+Insert and a middle click. (A copy therefore replaces what you had selected with the mouse.) macOS and `clip.exe` have only one clipboard.
If berth finds no tool, it says so once and leaves the copy to your terminal. `berth info` shows what it will use.

- **A lease can set your clipboard, never read it.** A read request (`ESC ] 52 ; c ; ?`) is passed to your terminal untouched and never answered by berth. Text
  over 512 KiB, an empty copy, and anything that is not valid base64 are ignored (an empty copy never clears the clipboard). Nothing is logged.
- **tmux inside a lease:** tmux sends a plain OSC 52 only with `set -g set-clipboard on` in the lease's `~/.tmux.conf`. berth does not unwrap tmux's DCS
  passthrough, so with `set-clipboard off` and `allow-passthrough on` nothing reaches the clipboard.
- **iTerm2:** its own setting (Settings, General, Selection: applications in the terminal may access the clipboard) still decides what the terminal does
  with the pass-through; berth's copy does not depend on it.
- **YAML note:** an unquoted `clipboard: off` is read by YAML as the boolean false. berth accepts it as `off` (and `true` as `auto`).
- Turn it off with `clipboard: off` or `BERTH_CLIPBOARD=off` if you do not want leases to write to your clipboard.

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
