# Changelog

All notable changes are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/), and the project will follow
[Semantic Versioning](https://semver.org/) from 1.0.

## [Unreleased]

### Added

- **`eks-auth`** in the toolbox (aws-iam-authenticator 0.7.25, static): the token helper that logs `kubectl` in to EKS with the lease's own AWS session. Off by
  default; a lease gets it, with `kubectl`, when the config names clusters under `kube: eks:`.
- `berth refresh --only kube`: the kubeconfig of your `kube.eks` clusters is made again from your config, so a cluster added later reaches a running lease.
  A plain `berth refresh` does it too, and `berth refresh --aws-profile NAME` makes it again for the new profile (the lookup depends on the account).
- `berth info` has a `Kube:` line (the clusters, and whether a lease gets them). `berth config check` warns about a `kube.eks` entry with a bad name, a
  repeated name or a bad region.
- The line printed at start and by `berth refresh` and `berth info` names the AWS account and role of the credentials a lease receives
  (`aws: delivering profile dev (--aws-profile), account 261743656858, role Developer, expires ...`). It asks AWS (STS) who the credentials belong to and says
  nothing if that fails.
- `berth refresh LEASE --aws-profile NAME` switches a running lease to another AWS profile (the lease and its open shells stay on it). A plain refresh reads the
  profile the lease uses, as before: logging in to another profile in your shell does not change it, and now the account on the line shows which one it is.
- `htop` in the toolbox, on by default with the other tools: an interactive process viewer (htop 3.4, the Alpine build made relocatable like the shells and editors, with its
  terminal descriptions). In a lease it lists the lease's own processes; its CPU and memory bars show the whole node, not the lease's limit. Needs a new `berth-toolbox` image
  (the toolbox grew from 253 MB to 255 MB).
- **The git engine for the code of `--claude`**: for a repository whose remote is on GitHub, the lease clones the **base commit** from GitHub (datacenter to datacenter) and
  only your own work crosses the slow link: the files that differ from the base (changed, new, committed after it) and the removal of files you deleted or `.berthignore`
  leaves out. A private repository uses `GITHUB_TOKEN` or `GH_TOKEN` from your `env:` (read inside the lease, given to git through a credential helper, in no command line and
  no file). When it does not apply (no remote, not GitHub, submodules, Git LFS, shallow clone, the lease has no git, the clone fails) it says why and copies the files, as before.
  `claude: {code: auto|git|copy, git_depth: N}`, `--claude-code`; `berth info` says whether a token is delegated. Your commits GitHub does not have travel as a git
  bundle (the lease's history is yours, on a branch named like yours, or detached); shallow clones and linked worktrees work.
- **Work done in a `--claude` lease is not lost silently**: when a session ends and on `berth down`, berth warns about commits and changed files that exist only in the lease,
  and **`berth git fetch [LEASE]`** brings them to your repository as `refs/remotes/LEASE/*` (branches, `lease-head`, and `berth-wip`, a snapshot commit of the working tree made
  without touching the lease). `claude: {code_paths: [...]}` checks out only part of a big repository in the lease.
- **`berth git plan [DIR]`** shows, without a lease, what the git engine would do for a folder: base, bundle, changed files and their size, removals.
- **`berth claude push [LEASE]`** sends the changes you made since the last time to a `--claude` lease: only what changed, files you reverted are put back, and work done
  in the lease is never discarded (a move that would overwrite it is refused with a message).
- **`.berthignore`**: a file with exactly the syntax and semantics of `.gitignore`, applied after it, in the folder, below it and above it up to the git top level. It leaves out
  more (`docs/`, `*.mp4`) and brings back what `.gitignore` ignores (`!.env.local`, `!dist/`). It applies wherever `gitignore: true` does: `sync:` entries, `berth sync` and
  the `--claude` code copy; outside a git repository it works alone. A `!` rule that brings back a file that looks like a secret prints one warning. The matcher agrees with
  `git check-ignore` on 47 cases.
- **`berth sync --dry-run` and `--list`**: what each sync entry would send (files, size, about how much after gzip, the cap, what `.berthignore` changed, the largest parts; every file
  with `--list`), without copying, with or without a lease.
- **A second start with a persistent home sends only what changed**, for `sync:` entries and the `--claude` config pack and sessions: berth lists the destination in the
  lease with one small `find`/`stat` command (no rsync needed, under a second for 20,000 files), compares size and modification time with what it is about to send, and sends only
  the files that are missing or differ: `claude: config: 90 MB checked, 0 changed (nothing sent)`. The `--claude` code copy is not part of it: it goes to the per-lease work volume, which is empty at every start. Nothing is removed in the lease; a first start is the full copy; if the
  listing cannot be had the copy is the full one; `BERTH_DELTA=off`. `berth sync` sends rsync `-az` (compressed).
- **Big uploads go over several connections at once** (`BERTH_STREAMS=1..8`, default 4 for copies of 4 MB or more): one exec connection is capped at about 0.8 MB/s over a
  VPN and four of them carry about four times as much (measured on the real cluster: 0.79, 1.66, 3.78, 3.73 MB/s aggregate for 1, 2, 4, 8 streams). The files are split into
  groups of about the same size, each group is its own gzip tar on its own connection into the same folder; the destination is made or refused once up front; one failing
  stream fails the copy. Applies to `berth cp`, `sync:` copies, and the `--claude` config pack, code and sessions. Downloads still use one stream.
- **`--claude` sessions go newest first within their own cap**: `claude: {sessions: recent|all|none, sessions_max: 150MB}` and `--claude-sessions recent|all|none`. A folder
  whose transcripts pass the cap used to be skipped whole (with a message that named the project key as its "largest part"); now the newest sessions that fit are sent
  and the message says how many stayed on your laptop (`claude: sessions: sent the 7 newest of 41 (212 MB); 34 older ones (227 MB) stay on your laptop ...`). When not even the newest
  fits, the three largest are named. `sessions: all` ignores the cap with a warning.
- **Transfers are gzip compressed**, both ways (`berth cp`, `sync:`, `--claude`, the pull-back): 2 to 10 times smaller for text and source over a 1 to 5 MB/s connection.
  The progress line shows `sent 742 MB (1.9 MB/s on the wire, 2.4x smaller)`; mostly already-compressed folders are sent as they are; `BERTH_COMPRESS=off` turns it off.
  Downloads are decompressed under a size cap. No lease-side change is needed (the lease's `tar` reads gzip).
- **`berth up|run IMAGE --claude`: Claude Code in a lease**, with `--claude=config` (install, login and config only, for an agent), `--claude-dir DIR` and
  `--no-claude-pullback`; `berth claude [LEASE] [-- ARGS]` opens claude in the lease's copy of the project folder, and `berth claude pull [LEASE] [--claude-dir DIR]`
  brings sessions back by hand. The lease gets the official installer's Claude Code in your version (`claude: {version: auto|latest|X.Y.Z}`), your login as a private
  copy (or `CLAUDE_CODE_OAUTH_TOKEN` from `env:`; `claude: {credentials: false}` to skip), a config pack from `~/.claude` (settings, CLAUDE.md, skills, agents, commands,
  rules, plugins; your home path rewritten for the lease inside JSON files) and a trimmed `~/.claude.json` with the project folder trusted, then the folder's code (what
  git does not ignore, plus `.git`) and its sessions, renamed to the lease folder's key. New sessions come back when the last shell closes, on `berth down` and after
  `berth run`, merged so that nothing on your machine is deleted or shortened. **A lease is not trusted**: where sessions return to is recorded on your machine
  when the lease starts (never read from the lease), and what comes back is limited to the file shapes Claude Code writes, with size caps, private modes and writes
  through an `os.Root`. See docs/claude.md.
- **`gitignore: true` on `sync:` entries**: send only the files git does not ignore.
- **`init:` in `berth config`, and `berth up|run --init`, `--init-file`, `--init-required`, `--no-init`: steps that run inside a lease when it is ready**
  (after the tools, files and `sync:` folders, before `ready:`). A step is a `run` command line or a `script` file from your laptop, with `name`, `creates`
  (skip when a path exists in the lease), `required`, `timeout` (default 10 minutes, at most 2 hours), `modes` and `tiers`. Output is streamed with the step's
  name; a failing step is a warning (with its last 20 lines) unless required, in which case the start stops and the lease is kept. A step runs as its own
  process group through `berth-session` (so it counts as a session) and everything it started is ended at its timeout or on Ctrl-C. POSIX `sh` only; command
  text and script content never appear in a program's arguments. `berth info` lists the steps and `berth config check` lints them.
- Clipboard bridge: text a lease copies with OSC 52 (Claude Code, vim, tmux) is also put on your clipboard by berth, with `pbcopy`, `wl-copy`, `xclip`,
  `xsel` or `clip.exe`, for terminals that ignore OSC 52 (GNOME Terminal and ddterm). The sequence still reaches your terminal unchanged. A lease can set
  your clipboard but never read it. `clipboard: auto|off` in `berth config`, `BERTH_CLIPBOARD`, and a `Clipboard:` line in `berth info`.

- **`sync:` in `berth config`, and `berth sync`.** Laptop folders are copied into a lease when it starts (`src`, `dst` below the lease's home, `exclude`, a `max`
  size cap that skips an oversized folder with a message naming its largest parts, `modes`, `tiers`, `delete`). `berth sync [LEASE] [--only DST] [--tar]` copies
  them again, with rsync (only the changes) when both sides have it. It is a merge: nothing in the lease is removed unless `delete: true` and rsync does the copy.
  `berth info` lists the entries, `berth config check` lints them, and a folder under `files:` now says to use `sync:`.
- `berth cp` shows its progress when a copy takes more than two seconds (`sent 742 MB (5 MB/s)`): one updating line on a terminal, one plain line otherwise;
  `BERTH_QUIET` silences it.
- **`shell:` in `berth config`, `berth up --shell NAME` (also `berth run`) and `BERTH_SHELL`: choose the login shell `berth exec LEASE` opens** (`bash`, `zsh` or `sh`; the flag wins, then the variable, then the config; the default stays bash when the lease has it, else sh). `berth-prepare` resolves the name (the image first, then the toolbox) and writes it into the lease user's `/etc/passwd` entry, and `berth-session` with no command opens exactly that shell as a login shell, so `su`, `sudo -i` and everything else that reads the entry agree. A shell the lease does not have falls back to the default, and `berth up` and a line in the login shell say so. `berth info` shows the shell you would get. Admission: a new `berth/shell` annotation (only bash, zsh or sh), and `berth-prepare` may now carry `BERTH_SHELL` and `BERTH_TOOLS` as literal values that must equal the `berth/shell` and `berth/tools` annotations. The client no longer guesses a shell of its own. See [docs/toolbox.md](docs/toolbox.md#choosing-your-shell).
- **The toolbox: tools mounted into a lease instead of baked into images** ([docs/toolbox.md](docs/toolbox.md)). A new image, `berth-toolbox` (`toolbox/`, versioned with berth), holds `git`, `curl`, `ssh` (the OpenSSH client), `rsync`, `jq`, `yq`, `nvm`, `uv`, `bash`, `zsh`, `micro`, `nano`, `vim`, `gh` and `kubectl`. Each tool runs on glibc and musl images alike (the programs that need libraries are the Alpine build, copied out with its libraries and loader and made relocatable; the rest are static), so the base images can be bare `debian:13` or `alpine:3.22`. A lease gets the tools it asks for, one read-only mount each at `/opt/berth-tools/NAME`.
- **Shells and editors in the toolbox: `bash`, `zsh`, `micro`, `nano` and `vim`**, on by default. Alpine-built and made relocatable like git and curl, with a small terminfo directory each (a bare Alpine has no terminfo database), zsh's modules and functions, and vim's and nano's runtime files; `micro` is the upstream static binary. `vi`, `view` and `ex` come with vim. zsh starts through a `ZDOTDIR` shim (its module and function paths cannot come from the environment) that runs berth's profile snippet in a login shell and then your own startup files; a home with no zsh startup file gets a minimal `.zshrc` instead of the new-user questions. Login shells set `EDITOR` to the first of nano, micro and vim the lease has, unless you set one. See [docs/toolbox.md](docs/toolbox.md#shells-and-editors).
- **`$HOME/.local/bin` is always on PATH** in a lease: in `berth exec CMD`, detached jobs, `berth run`, rsync sessions and login shells (bash, zsh, sh). It is where `uv tool install`, `pipx`, `pip install --user` and many installers put commands. It need not exist when the lease starts; it comes after berth's own bin and the tools and before the image's PATH, and is never added twice.
- **`berth up IMAGE --tools SPEC`** (also `berth run`): `all`, `none`, `a,b,c` (exactly these) or `+x,-y` (the defaults, changed). The default tools are git, curl, ssh, rsync, jq, yq, **nvm and uv**, the shells **bash and zsh** and the editors **micro, nano and vim**. `nvm` brings `curl`, a note says so. `berth exec LEASE nvm install 22` works (nvm runs as a launcher outside a login shell, and every install or `nvm use` re-points `$HOME/.nvm/current`, so `node`, `npm` and `npx` are found by every later command, jobs included); on Alpine nvm installs the unofficial musl builds of Node. `uv` keeps its Pythons and cache in the home.
- **Policy:** a top-level `toolbox: {image}` section, and `tools: {allowed, default}` in `defaults` and in a class (a class's list replaces the one in `defaults`, each of the two separately; absent means every tool allowed and the default set). `berth admin policy check` warns about unknown tools, a default outside `allowed`, and `tools:` with no toolbox.
- **Chart:** `toolbox.enabled` (default false) and `toolbox.image`. Admission pins the toolbox image, allows a tool mount only as a read-only `/opt/berth-tools/NAME` from `tools/NAME` in the main container for a tool the class may ask for, checks the new `berth/tools` annotation names exactly the tools mounted, and refuses any other mount at or under `/opt/berth-tools`.
- **`berth tool ls` and `berth tool inspect NAME`**; `berth info` shows the default tools and what your class may ask for.
- `make dev-images` also builds the toolbox, `make toolbox-test` runs every tool on stock Debian, Alpine and Ubuntu containers, and `make check-kind` runs the toolbox tests (smoke test, lease pods on debian13 and alpine322, and an end-to-end test through the client).
- `berth rsync` says plainly when the lease has no rsync and what to do (the rsync tool, `berth cp`, or install it with `--sudo`).

### Changed (breaking)
- **Images and tiers are separate objects in the policy.** A tier is size and placement only (`cpu`, `memory`, `node_selector`, `tolerations`; its platform is the `kubernetes.io/arch` it selects). An image, under the new top-level `images:`, has a name, a pinned `image:` reference, a default `tier:` and the `tiers:` it is vetted for. **Removed, with no shim:** the tier's `image:` and the scope-level `image:` in `defaults`, `classes.C`, `defaults.tiers.T` and `classes.C.tiers.T`; `berth policy check` and the chart refuse them and say what to write. The built-in tiny/4cores/16cores stay for a cluster with no policy at all; a policy with `images:` defines its own `tiers:`.
- **`berth up IMAGE [--tier T]`**: the first argument is an image name, not a tier. No `--tier` takes the image's default tier; a tier the image is not vetted for is refused, with the vetted ones listed. (The lease name is `--name`: see the command line below.)
- **`allowed_images`** (in `defaults` and in a class, like `allowed_tiers`): the images a class may start; no list means all.
- Pods carry the labels `berth/image` and `berth/tier`. Admission checks that the image is one the class may start, that every container runs exactly that image's reference, that the tier is one of the image's tiers and allowed for the class, that the limits are at most the tier's, and that the node selector and tolerations are the tier's and no more. `admission.allowedImagePrefixes` stays as an escape hatch (an image under a prefix is accepted in place of the reference), for local builds and team registries.
- `BERTH_IMAGE` (kind clusters only) now replaces the reference only: the image and tier names are still chosen and checked.
- `berth image ls` and `berth tier ls` replace the table of `berth limits` (see the command line below).
- **The command line speaks Docker and Compose.** Old names are removed, with no aliases (a removed command says what replaced it):

  | Before | Now |
  |---|---|
  | `berth up IMAGE NAME` | `berth up IMAGE --name NAME` (always detached: `-d` is refused; prints the lease's name; with no `--name` the name is `<you>-<image>-<4 characters>`) |
  | `berth shell [NAME]` | `berth exec LEASE` (no command opens a shell) |
  | `berth exec [NAME] -- CMD` | `berth exec [-e K=V] [-w DIR] LEASE CMD...` (flags go before LEASE; a leading `--` is still accepted) |
  | `berth run [NAME] [-C DIR] [--keep S] -- CMD` (a detached job) | `berth exec -d [-w DIR] LEASE CMD...` |
  | (new) | `berth run [-d] [--keep S] IMAGE CMD...`: a new lease, one command, output streamed, exit code kept, then the lease is removed |
  | `berth ls` | `berth ps [-a] [-q]` (columns NAME, IMAGE, TIER, PLATFORM, STATUS, AGE, ENDS; leases that have ended show with `-a`) |
  | `berth down [NAME]` | `berth down [-v] LEASE...` (several leases; `-v` also deletes your persistent home, after asking, `-y` skips the question) |
  | `berth jobs [LEASE]` | `berth top LEASE` |
  | `berth logs [-f] [LEASE] JOB` | `berth logs [-f] [--tail N] LEASE [JOB]` (no JOB: the latest job) |
  | `berth wait [LEASE] JOB`, `berth kill [LEASE] JOB` | `berth wait LEASE [JOB]`, `berth kill LEASE [JOB]` |
  | `berth limits [--all]` | `berth image ls [--all] [--wide]` (also `berth images`), `berth tier ls [--all] [--wide]`, `berth info`; plus `berth image inspect NAME`, `berth tier inspect NAME` |
  | `berth aws` | `berth info` (it prints the credentials a lease would get, never the values) |
  | `berth refresh [NAME]` (AWS only) | `berth refresh [LEASE] [--only aws\|env\|files]`: also re-sends delegated files (the lease sees them within about a minute). Environment variables cannot change in a running lease; `--only env` says so |
  | `berth secret set NAME`, `secret delete NAME` | `berth secret create NAME`, `berth secret rm NAME` |
  | `berth policy show\|check\|apply` | `berth admin policy show\|check\|apply` |
  | `BERTH_ALLOW_REMOTE=1` | removed: name the cluster with `--context NAME` (`-c`) or `BERTH_CONTEXT`. With neither, the current kubectl context is used only when it is a kind cluster |

  The lease name is now a required argument of `exec`, `down`, `top`, `logs`, `wait` and `kill`; there is no "the only running lease" guess (`refresh`, `cp` and `rsync` still accept it).
- `berth up` prints `class …, image …, tier …; ends … after your last session closes, … after it starts if you never open one, … at the latest` instead of `limits: class=… grace=… idle=… ttl=…`.
- `berth exec -e NAME=VALUE` and `berth run -e` pass values to the command through a private file in the lease that is sourced and removed, never in an argument list: they do not show in `ps`, in a job's command file or in `berth top`. `-e NAME` takes the value from your environment.
- New: `berth version`, `--ttl` on `berth up`, `berth tier inspect`, `berth image inspect`, `-c` for `--context`. `berth provisioner` is hidden from the help.

### Removed
- The shell variant of the client (`contrib/bash`): it only knew the baked-in image shape and the old command surface. The Go client is the only client.

### Fixed

- **`kube: eks:` works on bare images.** It was made inside the lease with the `aws` CLI, which no lease has, so it was skipped (`kube: delegation needs aws and
  yq in the image; skipped`) and never refreshed. berth now asks EKS from your machine (`DescribeCluster`, with the lease's AWS session), writes the kubeconfig
  with `eks-auth` as the login step and puts it in the lease at start and on refresh. One line per cluster says what happened; a cluster that is not in the
  lease's AWS account is named as such, with the way out. No token or credential is ever written into the kubeconfig.

- A lease's AWS credentials Secret lost its owner (the pod) when an open shell refreshed it every five minutes: the Secret, holding a live AWS session, stayed
  behind after the lease ended. The refresh now updates the Secret in place. `berth up` and `berth down` also remove the credentials, files and environment
  Secrets of ended leases that were left behind (no owner, no pod, older than 15 minutes) and say so in one line.

- The message when a `--home` lease takes over the home from an idle one said it was "waiting out its grace period" although the old pod is deleted at once; it now says
  `ending your idle --home lease X (no sessions) so this one can use the home`.
- **A copy's warnings no longer break its progress line.** The lease's `tar` stderr used to be printed in the middle of `claude: config: sent 12 MB (411 KB/s)`. It is now
  written on lines of its own (the progress line is cleared first), each distinct warning once, and `time stamp ... in the future` (harmless) summarised as
  `3 files had a time stamp in the future`; on GNU tar that warning is turned off.
- **A new lease no longer ends 30 seconds after `berth up` finishes.** The sessions berth opens to set a lease up (init steps, `sync:` and `--claude` copies, staging
  of `-e` variables, the rsync transport, the pull-back) counted as "a shell was used and closed", so a lease nobody entered within the 30 s grace after setup
  was ended instead of waiting the `idle` time (5 minutes). They are now registered as setup sessions (`berth-session` with `BERTH_SESSION_KIND=setup`, set by the
  client): they keep the lease alive while they run, are never the first shell, and the full `idle` time counts from their end. A session of your own
  (`berth exec`, a command, a job) still gives the usual grace. The fix is in the overlay image (`berth-init`, `berth-session`): a new client with an old overlay
  behaves as before, and an old client with a new overlay too.
- **A lease image no longer needs bash.** Detached jobs (`exec -d`, `top`, `logs`, `wait`, `kill`), `berth cp` in both directions, the banner of an interactive `berth exec LEASE` and the session count ran as `bash -c` and failed with `bash: not found` on a bare Alpine (and `--tools none`). All of them are POSIX `sh` scripts now (no `[[ ]]`, `${x/y/z}`, `printf %q` or here-strings), tested under dash, busybox ash and in Alpine and Debian containers. The login shell is still `bash -l` when there is a bash (the toolbox's or the image's), else `sh -l`.
- `berth cp` works when the destination does not exist and tells you at once when it cannot: a path that cannot be created used to fail only after the whole upload.
- Login shells lost berth's tools: in overlay mode `berth shell` starts `bash -l`, and a stock image's `/etc/profile` resets PATH, so `docker: command not found` in an interactive shell (`berth exec`, not a login shell, worked, which is why the tests missed it). `berth-prepare` now writes `/etc/profile.d/zz-berth.sh`, mounted read-only, which puts berth's `bin` (and `DOCKER_HOST`) back in every login shell: `berth shell`, `bash -lc`, `su -l`. Admission allows exactly that mount and nothing else at `/etc`, `/etc/profile.d` or under it. Needs the new berth-tools image: with an older one nothing breaks, but the PATH is not fixed, and on Ubuntu a login shell prints one `is a directory` line.

### Changed
- `berth up` ends with `ready in 9.4s: berth exec NAME`: the whole time of the start. A start of 15 s or more also says where it went, for the phases of 2 s or more:
  `ready in 56s (waiting for a node 41s, copying 9s, init 4s): berth exec NAME`. The lease's name alone on stdout is printed only when stdout is not a terminal (`L=$(berth up IMAGE)`,
  a pipe), where a script needs it; on a terminal the ready line has the name.
- A lease that cannot be created because your quota is used up says so in plain words: `your quota allows 16 CPU and 32Gi; your leases use 16 CPU, 32Gi: t-16 (x86-16). This one asks
  for 16 CPU, 32Gi. End a lease with berth down NAME, or pick a smaller tier (berth tier ls).` (the API server's `exceeded quota: ...` text is no longer shown).
- While a lease waits to be scheduled, berth says what it waits for in plain words and says it again when that changes: a node being started, a home volume that ties the lease to its zone
  (`in zone us-east-2c (your home volume lives there)`), no node with the CPU free, the lease pool at its CPU limit (from Karpenter's events on the pod, with the pool's numbers when you may read
  them), or no node type that can hold the tier. Taints and selectors are never mentioned. The scheduler's own text appears after 3 minutes (it was 90 s) and in the error when berth gives up.
- `berth git plan` works when your kubeconfig points at a cluster you did not name: it uses the built-in settings and says `cluster config not read (name a cluster with --context to
  include your settings)`. Every command that acts on a cluster still refuses an unnamed non-kind cluster.
- `berth up` says what it is doing while it waits for a node, in plain words ("waiting for a node: a new one is being started for this lease (usually about a minute)", "getting the new node ready"), not the scheduler's raw message. The raw reason appears only if the wait runs past 90 seconds, or if `up` gives up.

## [0.1.0-rc.7] - 2026-12-25

### Added
- The overlay, client side. A policy with `overlay: {image, mode}` makes `berth up` build the lease from the tier's own stock image plus the berth-tools image (two init containers; rootless Docker and berth's start scripts are added at start, nothing baked into the image). `berth up --sudo` asks for sudo; the policy allows it per class (`sudo: allow`, default deny, class beats defaults); the client refuses before creating anything, and `berth limits` shows it. The chart gets `overlay.enabled` (off by default for now), renders `overlay:` into the policy, and its admission policy holds a lease to exactly the overlay shape (the two init containers with berth's commands and the overlay image, one `main` container running `berth-init`, no other image volume) and refuses a sudo request from a class that does not allow it. Without an `overlay:` section the older shape (images with berth baked in) is built as before. In overlay mode `berth-prepare` replaces the `init-home` step (work directory, file links), and `BERTH_HOST_GATEWAY` replaces the per-lease daemon ConfigMap. See docs/overlay.md.
- Overlay admission is fail-closed: no `envFrom` in any container; `berth-overlay` takes only literal `BERTH_SUDO` and `BERTH_MODE`, `berth-prepare` only `BERTH_LINKS` and `BERTH_WORKDIR`; sudo counts as asked unless `BERTH_SUDO` is an explicit `0`; the init containers' mounts are pinned, nothing may be mounted over `/opt/berth` (or `/` or `/opt`) but berth's own mounts, paths with `..` or `//` are refused, and the `berth` volume is an emptyDir.
- `berth-tools` (`overlay/`): the overlay as an image, `ghcr.io/marble-rnd/berth-tools`, public, amd64 and arm64 built natively. Rootless Docker (engine, CLI, compose, buildx, crun, rootlesskit, slirp4netns), the helpers it needs (`newuidmap` and `newgidmap` with file capabilities, a static `ip` and `iptables`), a capability-gated `sudo`, and the start scripts, all static, so the same files run on glibc and musl images. Layout split into `bin` (what a person finds on PATH: `docker`, `sudo`, `berth-session`) and `libexec` (the daemon's own tools, kept off PATH so they never shadow an image's `ip` or `iptables`). Two delivery modes, copy and read-only image volume. `overlay/NOTICE` lists every component, its licence and where its source is. Tests (`overlay/test/run.sh`) run debian 13, ubuntu 24.04 and alpine 3.22 in both modes, plus sudo on, on kind; `.github/workflows/overlay.yml` builds, tests and publishes it. See [docs/overlay.md](docs/overlay.md). The client does not build this pod yet.

## [0.1.0-rc.6] - 2026-12-25

### Added
- Tiers are policy data. A top-level `tiers:` section defines each tier's size (`cpu`, `memory`), `image`, `node_selector` and `tolerations`, with free-form names (`arm-tiny`, ...). The client reads them: `berth up [tier]`, `berth limits`, `allowed_tiers` and the lint take any tier the policy defines, and the pod gets the tier's image, node selector and tolerations. With no `tiers:` section the built-in `tiny`, `4cores` and `16cores` apply as before.
- Admission holds a pod to its tier: the tier's image (or an allowed prefix), its node selector and tolerations, no extra tolerations (Kubernetes' own not-ready and unreachable ones aside), and no `nodeName`, which would skip the scheduler and the taints. In the chart, `policy.tiers` is laid over the `tiers` sizes; a built-in tier is removed with `tiers.NAME: null`.

### Changed
- A tier's `image` takes precedence over `image:` in a class or in `defaults`, which remain as the fallback. `tier` names in a person's own config are only checked for spelling; whether the tier exists is the policy's to say.

### Fixed
- The chart's ExternalSecret now writes the values the External Secrets controller would default (`conversionStrategy`, `decodingStrategy`, `metadataPolicy`, `deletionPolicy`, `engineVersion`, `mergePolicy`), so Argo CD no longer shows it as OutOfSync.
- `berth up` waits out a missing tun device on a node Karpenter has just added (the DaemonSet makes it a few seconds after the node joins): that mount error gets the same long grace as "no node yet". Other mount errors keep the 30 s grace.

## [0.1.0-rc.5] - 2026-12-24

### Changed
- `tunDevice.enabled` is the only setting for the tun device: the chart derives the policy's `tun_path` from `tunDevice.hostDir` (default `/var/lib/berth-dev`), and a `policy.tun_path` that differs is refused. `policy.tun_path` alone is still how you name a device you made yourself.

## [0.1.0-rc.4] - 2026-12-24

### Added
- `tun_path` in the policy, and the chart's `tunDevice` DaemonSet: on a real node a user-namespace pod cannot mount `/dev/net/tun` (devtmpfs cannot be idmapped), so the device is made on the node's root disk (`/var/lib/berth-dev/net/tun`) and the lease mounts it from there. Admission allows exactly that path. Not `/run`: it is mounted `nodev`, so the device mounts but cannot be opened. Found and verified on EKS (AL2023, kernel 6.18); kind was never affected.

### Fixed
- `berth up` no longer gives up after 30 seconds on an unschedulable pod: on an autoscaled cluster that is the normal first state. It waits up to 4 minutes for a node and says what it is waiting for; the overall start timeout is 10 minutes.

## [0.1.0-rc.3] - 2026-12-24

### Added
- Private lease images: `image_pull_secrets` in the policy, and the provisioner copies the named Secrets from `berth-system` into every berth namespace and keeps them equal to the source, so a rotated credential propagates. The client adds them to lease pods. The chart gets `pullSecret` with three sources: a plain Secret (`secret.create`), an ExternalSecret, or one you make yourself. The provisioner gets write access to Secrets one namespace at a time (`berth-pull-sync`), not cluster-wide. The provisioner now also runs without self-service when only `pullSecret` is on. A new admission policy, `berth-provisioner-scope`, limits what the provisioner itself may create (role bindings only in `berth-<name>` namespaces and only to `berth-user` or `berth-pull-sync`; only the pull secret as a Secret), and its Secret access is limited to the pull secret by name.
- Chart: `pullSecret.externalSecret` makes an External Secrets `ExternalSecret` that builds a registry credential (`berth-system/berth-pull`, a dockerconfigjson) from a secret store such as Vault, for pulling lease images from a private registry. Off by default.

### Changed
- The lease image is part of the policy: `image:` in `defaults`, a class or a tier (the most specific wins). The client takes it from there; `berth limits` shows it. `BERTH_IMAGE` is now honored only on a kind cluster, to try an image that is not in a policy yet, and is ignored (with a note) elsewhere. The built-in default image is gone: a policy without an image makes `berth up` say so. The chart's admission policy allows exactly the images the policy names, plus `admission.allowedImagePrefixes`.
- A cluster that is not kind is used when you name it (`BERTH_CONTEXT` or `--context`). Before, any non-kind cluster needed `BERTH_ALLOW_REMOTE=1`, even a named one. When you name nothing and the current kubectl context is not kind, berth still refuses, now saying which context it is and how to confirm it; `BERTH_ALLOW_REMOTE=1` still confirms the current context. The shell client follows the same rule.

## [0.1.0-rc.2] - 2026-12-21

### Changed
- The license is now Apache-2.0 (was MIT): the `LICENSE` file, the image label and the chart annotation.

### Fixed
- The release job listed the chart package twice and failed to create the GitHub release (found with v0.1.0-rc.1, which has a chart and image but no release).

## [0.1.0-rc.1] - 2026-12-21

First public pre-release.

### Added
- CI/CD for the provisioner image and the chart: `ci.yml` builds the image and runs the chart test on kind; `release.yml` publishes a multi-arch image to GHCR with an SBOM, a provenance attestation and a vulnerability scan, and on a `v*` tag also the chart (OCI), binaries and a GitHub release. See `docs/releasing.md`.
- Self-service principals: the first `berth up` creates `berth-<name>` (name from the person's email), a provisioner binds only that person to it, and admission limits what a person may create and set. People are not listed anywhere.
- Class from identity-provider groups (`classes.C.groups` in the policy), read live from the cluster; two matching classes is an error.
- `berth provisioner`, and a `Dockerfile` for the binary.
- Helm chart `charts/berth`: principal namespaces, quotas, RBAC, the policy, and admission policies (ValidatingAdmissionPolicy) that refuse lease pods beyond the policy. `hack/test-chart.sh` checks it on a cluster.
- `hack/kind-node`: a kind node image without the DMI overmounts that stop user-namespace pods from starting.
- `berth up` names why a pod cannot start (image pull, not schedulable, sandbox failure) after 30 seconds, removes the dead lease, and no longer waits silently.
- The `--home` rule is a Kubernetes Lease taken atomically, so two `up --home` cannot both win.
- The `berth` client: `up`, `shell`, `exec`, `ls`, `down`, `cp`, `rsync`, `run`, `jobs`, `logs`, `wait`, `kill`, `config`, `secret`, `limits`, `policy`, `aws`, `refresh`.
- Rootless Docker in an unprivileged pod (`hostUsers: false`).
- Policy per principal class and tier: timers with maxima, allowed tiers, quota.
- Credentials delegation (AWS session, named environment variables, named files) that never touches the home.
- Static binaries for Linux and macOS (amd64, arm64); end-to-end tests that run on Linux and macOS.
- A shell variant of the client in `contrib/bash`.
