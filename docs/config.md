# Configuration: what your leases receive

Each person has one YAML document, stored in the ConfigMap `berth-delegation` in their namespace. Edit it with `berth config edit`, load a file
with `berth config FILE`, show it with `berth config show`, lint it with `berth config check`. It applies to leases started after you save.
Unknown keys and mistakes produce warnings; the config is stored anyway.

```yaml
aws:
  region: us-east-2             # sets AWS_REGION and AWS_DEFAULT_REGION in the lease
  tiers: [4cores, 16cores]      # which tiers get AWS credentials (default: all); source: none turns them off
kube:
  eks:                          # kubeconfig for these clusters is made on your machine and put in the lease (kubectl and eks-auth are added to it)
    - { name: staging, region: us-east-2 }
env:                            # the name is an allow-list entry
  - { name: GITHUB_TOKEN }
  - { name: NPM_TOKEN, modes: [ephemeral, home], tiers: [4cores, 16cores] }
files:                          # laptop files, delivered read-only to /run/berth/files
  - { src: ~/.npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }
sync:                           # laptop FOLDERS, copied into the lease when it starts (and again by berth sync)
  - { src: ~/.claude, dst: .claude, exclude: [projects, jobs, downloads], max: 200MB }
  - { src: ~/work/vinny5, dst: work/vinny5, gitignore: true }   # only the files git does not ignore
lease:                          # ask for less than the policy maximum, never more
  ttl: 4h
shell: zsh                      # the login shell berth exec opens: bash, zsh or sh (default: bash when the lease has it, else sh)
```

## Sending it again: `berth refresh` and `berth sync`

A running lease keeps what it started with. `berth refresh [LEASE]` sends again what your config delegates: your AWS session (it is also kept fresh while a
shell is open) and your delegated files (the lease sees the new content within about a minute). `--only aws`, `--only files` or `--only kube` sends one of them.
Environment variables cannot be sent again: a process's environment is fixed when it starts, so `--only env` says so, and the answer is a new lease.
**Which account the lease acts as.** The AWS session is read again from the profile the lease uses, not from the shell you run `refresh` in: logging in to another
profile (`aws sso login --profile dev`) does not change what a lease running as `workers` receives. `berth up` prints the profile with its AWS account and role
(`aws: delivering profile dev (--aws-profile), account 261743656858, role Developer, expires ...`), `berth info` shows it for a lease started now, and
`berth refresh` says it again. To move a running lease to another profile: `berth refresh LEASE --aws-profile dev`. The lease stays on that profile, also
for the refresh that an open shell does every five minutes. Profiles with long-lived keys are refused, as at start. A lease that started without an AWS
session cannot get one later.

A lease that started without delegated files cannot get them later. `refresh` does not touch `sync:` folders: those are sent again by `berth sync`
(below), a separate command, because a folder can be large and you decide when to send it.

## `aws`

The credentials themselves are **not** chosen here: pass `berth up --aws-profile NAME` or set `AWS_PROFILE`. Profile names belong to a laptop.
`berth info` shows which credentials a lease would get, without printing them. See [architecture](architecture.md#credentials) for the order.

## `env`

`name` is an allow-list entry. Its value comes from your shell when it is set at `berth up` (`from: auto` or `shell`), else from a secret stored with
`berth secret create NAME` (`from: auto` or `secret`). `modes` (`ephemeral`, `home`) and `tiers` narrow where it is delivered. If neither has a
value you get a warning and the lease starts without it. Names that berth manages (`PATH`, `HOME`, `USER`, `AWS_*`, `BERTH_*`, ...) are refused.

## `kube`

```yaml
kube:
  eks:
    - { name: staging, region: us-east-2 }     # region defaults to us-east-2
    - { name: prod,    region: eu-west-1 }
```

A lease gets a kubeconfig for each cluster named here, so `kubectl` works in it. It is made **on your machine**, not in the lease: berth asks EKS for the
cluster's address and certificate authority (`DescribeCluster`, with the AWS session the lease receives), writes a kubeconfig with one context per cluster
(named like the cluster; the first one is current) and puts it at `/run/berth/gen/kube-config`, which is the lease's `KUBECONFIG`. The login step of that
kubeconfig is `aws-iam-authenticator` from the toolbox tool `eks-auth`: it signs a short-lived token with the lease's own AWS credentials each time `kubectl`
needs one. No token and no credential is written into the file, and nothing in the lease needs the `aws` CLI.

- **Tools.** `kubectl` and `eks-auth` are added to the lease when your config names clusters (a line says so: `tools: kubectl, eks-auth added (kube.eks in your
  config needs them)`). If your class may not use them, `--tools none` is given, the cluster has no toolbox, or the lease has no AWS session, kube is skipped
  with a one-line reason and the lease starts anyway.
- **The account decides.** The lookup runs as the profile the lease runs as. A cluster that belongs to another AWS account is "not found": the message
  names the account and the profile and says what to do (`berth up --aws-profile PROFILE`, or `berth refresh --aws-profile PROFILE` for a running lease).
  `berth info` shows the account of the credentials a lease would get.
- **One line per cluster**, and one failure never fails the start: `kube: staging ok (https://...; context staging)`, or the reason (not found in this account,
  `eks:DescribeCluster` denied, EKS did not answer within 10 s).
- **A cluster you add later** reaches a running lease with `berth refresh` (or `berth refresh --only kube`): the kubeconfig is made again from your config. A
  cluster you remove leaves it. The lease must have started with the tools (`berth refresh` says so when it did not).
- **First start.** The lookups run in parallel and add about a second (up to 10 s per cluster when EKS is slow).
- You may see `kube: delegation needs aws and yq in the image; skipped` in a lease's startup log: that is the older step inside the lease, which a bare
  image cannot run. It is expected and harmless: berth makes the kubeconfig itself.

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
    gitignore: false                # true: only the files git does not ignore (tracked, and untracked but not in .gitignore); ignored when src is not a git repository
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
- **`gitignore: true`** sends what git would not ignore: tracked files and untracked ones that are not in `.gitignore` (no `node_modules`, `dist` or logs, without a list of
  excludes), adjusted by **`.berthignore`** (next paragraph). `exclude:` still applies on top, `.git` itself is not sent, and `delete:` does not apply (the list limits
  what rsync may remove). Outside a git work tree the option works with `.berthignore` alone; with neither it has no effect and the whole folder is copied, with a note.
- **`.berthignore`** is a file in the folder you copy, with **exactly the syntax and semantics of `.gitignore`** (comments, `!` to bring back, a trailing `/` for folders only,
  a `/` at the start or in the middle to anchor, `*`, `?`, `[...]`, `**`, `\` escapes; the matcher is checked against `git check-ignore` on 47 cases). It is applied **after**
  `.gitignore`, so in a folder that has both, `.berthignore` wins. It can be in the folder, in any folder below it (deeper files override shallower ones, as with `.gitignore`)
  and in the folders above it up to the git top level, so a `.berthignore` at the root of a repository applies when you copy a package inside it. Two things it does that
  `exclude:` cannot, and that travel with the repository:
  ```
  # .berthignore
  docs/            # tracked, but a lease does not need it
  *.mp4
  !.env.local      # .gitignore ignores .env*, but this lease needs this one
  !dist/           # bring a whole ignored folder back
  ```
  As in git, a file inside an excluded folder cannot be brought back unless the folder itself is (`!dist/`, not `!dist/app.js`); a folder that a `!` rule brings back sends all of
  it except what a rule excludes. When a `!` rule brings back a file that looks like a secret (`.env*`, `*.pem`, `*.key`, `id_rsa*`, `*.p12`, `credentials*`), berth prints one
  warning line naming up to five of them (it does not stop the copy: the files go to your own lease). The cap counts what is left after `.berthignore`. `berth sync --dry-run`
  shows the effect before you copy:
  ```
  berth sync --dry-run           # every entry: files, size (and about how much after gzip), the cap, what .berthignore changed, the ten largest parts
  berth sync --list              # the same, and every file, marked when .berthignore brought it back
  berth sync --dry-run LEASE     # only the entries that apply to that lease
  ```
  It copies nothing and does not need a running lease. The same selection is used by the `--claude` code copy.
- **A second start sends only what differs.** `berth sync` sends only the changes with rsync (`rsync -az`), when this machine and the lease both have it. The copy a lease makes
  when it starts needs no rsync: when the destination folder already holds files (a lease with a persistent home, `--home`), berth asks the lease for a list of them with
  one small command (`find` and `stat`: size and modification time of each file, gzip compressed, under a second for 20,000 files) and sends only the files that are
  missing or differ in size or time, the quick check rsync makes. It says what it skipped: `sync: ~/proj -> work/proj: 115 MB checked, 3 changed (3 files, 210 KB sent)`.
  Nothing is ever removed in the lease (a file deleted there comes back, a file made there stays). Folders and symlinks go along only when some file is sent; the mode is not
  compared (the lease's umask changes it). If the listing cannot be had (no `find` or `stat` that knows `-c`, a name with a newline, a listing over 32 MB) the copy is the full
  one: never a silent skip. A first start, with nothing in the destination, is the full copy it always was. `BERTH_DELTA=off` turns the check off.
- **The cap protects the start.** An entry over `max` (counted after `exclude`) is skipped with a message that names its largest top-level parts, for example
  `sync: ~/.claude is 1.7 GB, over the 200 MB cap; skipped. Largest: projects 710 MB, jobs 456 MB, security 283 MB.` The lease starts anyway. Any other problem
  (a missing `src`, a bad `dst`) is also a warning, never a failed start; `berth sync` exits non-zero when an entry fails.
- **Secrets.** A folder with credentials goes into your own lease only, but think before syncing one: `~/.ssh`, `~/.aws`, `~/.kube` and `~/.gnupg` get a
  warning (berth delivers AWS and kube access itself). File names are never printed beyond the entry's own `src`.
- A folder listed under `files:` is skipped with a message that points here.
- `berth info` lists the entries; `berth config check` lints them.

## `claude`

What `berth up IMAGE --claude` brings to a lease: login, config pack, version and size cap. See [claude.md](claude.md) for what moves, what does not, and how sessions
come back.

```yaml
claude:
  credentials: true      # copy ~/.claude/.credentials.json (mode 0600); false: log in inside the lease. A CLAUDE_CODE_OAUTH_TOKEN under env: is used instead
  max: 300MB             # cap for the config pack and the code, each
  sessions: recent       # recent (the newest sessions that fit under sessions_max) | all (send everything, ignoring the cap) | none. Flag: --claude-sessions
  sessions_max: 150MB    # cap for the sessions in recent mode: transcripts are big
  version: auto          # auto (the claude on your machine) | latest | stable | 2.1.358
  code: auto             # auto | git | copy: how the code gets there. git: the lease clones the base commit from GitHub, only your own work is sent. Flag: --claude-code
  # git_depth: 1         # a shallow clone in the lease instead of a partial one with the full history
  # code_paths: [apps/api, libs/shared]   # only these paths of the repository are checked out in the lease and sent
  config: [settings.json, CLAUDE.md, skills, agents, commands, rules, keybindings.json, "statusline*.sh", plugins]   # names under ~/.claude; the default list
```

The code of a GitHub repository does not travel from your laptop: the lease clones it from GitHub and berth sends only the difference (see [claude.md](claude.md#the-git-engine)).
A private repository needs `GITHUB_TOKEN` (or `GH_TOKEN`) under `env:`.

## Transfers: compression and warnings

Everything berth sends to a lease or fetches from one as a tar stream (`berth cp`, `sync:` copies, the `--claude` pack, code and sessions, the sessions coming back)
is **gzip compressed** at level 1: the connection to a lease carries 1 to 5 MB/s, text, JSON and source shrink 2 to 10 times, and compressing is far faster than that
(over 50 MB/s). The progress line shows both numbers: `sent 742 MB (1.9 MB/s on the wire, 2.4x smaller)`. A copy that is mostly already compressed (more than 80% of its
bytes in `.zip`, `.png`, `.mp4`, `.gz`, `.jar`, ...) is sent as it is. `BERTH_COMPRESS=off` turns compression off for a debugging session. The lease needs nothing
for this (its `tar` reads gzip); a download decompresses with a cap, so a small stream can never become a huge one on your disk. The `max:` caps count the
uncompressed size.

**Big copies go over several connections at once.** One exec connection to a lease is capped at about 0.8 MB/s over a VPN (a window of 128 KB over a 165 ms round
trip), whatever the line speed, and connections add up: measured on the real cluster, 1 stream 0.79 MB/s, 2 streams 1.66, 4 streams 3.78, 8 streams 3.73 aggregate.
So a copy of 4 MB or more (a folder: `berth cp`, a `sync:` copy, the `--claude` pack, code and sessions) is split into up to **4 groups of files of about the same size**
and each group travels as its own gzip tar on its own connection, all unpacking into the same folder. `BERTH_STREAMS=1..8` sets the number (1 is the single stream there
always was). Smaller copies use one stream, never more streams than files are used, and a single huge file cannot be split, so it gets a stream of its own. The
destination is made (or refused) once, before any byte is sent, and the progress line adds up all the streams: `sent 742 MB (3.8 MB/s on the wire, 2.4x smaller, 4 streams)`.
If one stream fails, the others are stopped and the copy fails with that error: a copy never reports success with a part missing. Every stream is a setup session.
Uploads are split this way; downloads (`berth cp` from a lease, the sessions coming back) still use one stream.

A warning from the lease's `tar` never lands in the middle of the progress line: it is printed on a line of its own, once, with a count at the end. A file whose time
is ahead of the lease's clock (`time stamp ... is 6813 s in the future`) is harmless; on a lease with GNU tar berth turns that warning off, and a busybox tar does not
print it. Real errors are always shown.

## `init`

Commands and scripts run **inside the lease**, as the lease user, when the lease is ready: after its tools, delegated files and `sync:` folders are in place and
before `berth up` prints `ready:` (and before `berth run` runs its command). Use them for what every lease of yours needs: installing a tool, running
`npm ci` in a synced repository, setting git up.

```yaml
init:
  - { name: claude, run: "curl -fsSL https://claude.ai/install.sh | bash", creates: ~/.local/bin/claude }
  - { run: "cd work/vinny5 && npm ci", timeout: 15m, modes: [ephemeral, home], tiers: [x86-4] }
  - { script: ~/bin/lease-init.sh, required: true }
```

- **`run`** is a command line for `sh -c`, **`script`** a file on your laptop (up to 256 KiB). Exactly one of them. A script that starts with `#!` is run
  directly; any other is run with `sh`. Only POSIX `sh` is certain: a lease image may have no bash. A script's content is read when you run `berth up`, sent
  to the lease and removed afterwards; it is never stored in the cluster. Neither the script nor a command line is passed as a program argument (it would
  show in `ps`).
- **Where and how.** The working directory is the lease's home. `PATH` has the lease's tools (git, node through nvm, uv), `~/.local/bin` and what the image
  has; the environment variables you delegate with `env:` are set. Standard input is empty. A step is a session: the lease is not ended while it runs.
- **Output.** Each line is shown as it arrives, with the step's name in front (`claude: ...`; a step without a `name` is `init[N]`), and one line says how
  it ended: `init: claude: ok (12s)`, `skipped (~/.local/bin/claude exists)`, or `failed (exit 3, 4s): continuing` with the last 20 lines of its output
  again under it. With `BERTH_QUIET` only failures and their last lines are shown.
- **A failing step is a warning.** The next step runs and the lease starts. With `required: true` a failure stops the start with a non-zero exit and **the
  lease is kept**, so you can `berth exec LEASE` and look; `berth down LEASE` removes it.
- **`creates`** is a path in the lease (`~` is its home, a relative path is relative to it). If it exists, the step is skipped. With `berth up --home` the
  home survives between leases, so a step that installs something once costs nothing the second time.
- **`timeout`** is `30s`, `5m` or `1h`; the default is 10 minutes, the longest 2 hours. When it runs out, the step and everything it started are ended and
  the step counts as failed. A step cannot hold `berth up` for ever.
- **`modes` and `tiers`** narrow which leases run the step, as for `env:` and `files:`.
- **Ctrl-C** while a step runs ends the step in the lease. `berth up` keeps the lease and says so; `berth run`, which owns its lease, removes it.
- **Secrets.** The text of `run:` is stored in your config in the cluster, like everything else in this file: never put a secret in it. Read a delegated
  variable instead (`run: "npm config set //registry/:_authToken=$NPM_TOKEN"` with `NPM_TOKEN` under `env:`).
- **On the command line:** `berth up IMAGE --init 'cmd'` and `--init-file PATH` (both repeatable, and run in the order you type them), `--init-required` (makes
  those steps required) and `--no-init` (leaves out the steps of your config; the ones on the command line still run). The same flags work on `berth run`
  (before the image). Steps from your config run first. `berth info` lists the config's steps, and `berth config check` lints them.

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

`grace` (after your last session closes), `idle` (after the lease starts, if you never open a session) and `ttl` as `30`, `30s`, `5m` or `8h`. What berth runs in a
new lease for its own setup (init steps, `sync:` and `--claude` copies, staging, a `berth cp`, the rsync transport) is not one of your sessions: it keeps the
lease alive while it runs, and the `idle` time (not the short `grace`) counts from its end. The environment variables `BERTH_GRACE`, `BERTH_IDLE` and `BERTH_TTL` win over the config.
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
