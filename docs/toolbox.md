# The toolbox: berth-toolbox

A lease runs **your image**, and the image can be bare: `debian:13`, `alpine:3.22`, `ubuntu:24.04`. The programs people reach for first (`git`, `curl`, `ssh`,
`rsync`, `jq`, `yq`, Node through `nvm`, Python through `uv`, the shells `bash` and `zsh`, the editors `micro`, `nano` and `vim`, and the process viewer `htop`) come from the **toolbox**, an image called `berth-toolbox`
(`ghcr.io/marble-rnd/berth-toolbox`, public, versioned with berth), and are mounted into the lease when it starts. Nothing is installed into your image,
and a lease sees only the tools it asked for.

```console
$ berth up debian13                      # the default tools: git curl ssh rsync jq yq nvm uv bash zsh micro nano vim htop
$ berth up alpine322 --tools git,uv      # exactly these
$ berth up debian13 --tools +gh,-nvm     # the defaults, with gh added and nvm taken away
$ berth up debian13 --tools none         # the image alone
$ berth tool ls                          # what there is, what is on by default, what your class may ask for
$ berth exec work nvm install 22         # Node into your home; node, npm and npx are found by every later command
$ berth exec work uv python install 3.12
```

## The tools

| tool | what | notes |
|---|---|---|
| `git` | git 2.49 | HTTPS and SSH transport; a CA bundle is supplied when the image has none |
| `curl` | curl 8.14 | |
| `ssh` | OpenSSH client 10.0 | `ssh`, `scp`, `sftp`, `ssh-keygen`, `ssh-add`, `ssh-agent`, `ssh-keyscan` |
| `rsync` | rsync 3.5 | also what `berth rsync` needs inside the lease |
| `jq`, `yq` | jq 1.8, yq 4.55 | |
| `nvm` | nvm 0.42 | needs `curl` (added with it). Versions live in your home: `$HOME/.nvm` |
| `uv` | uv 0.14 (`uv`, `uvx`) | Python versions, venvs and packages, in your home |
| `bash` | bash 5.2 | a shell; `berth exec LEASE` opens it (`bash -l`) when the lease has it and you chose no other. See [Shells and editors](#shells-and-editors) |
| `zsh` | zsh 5.9 | with its modules and functions (completion, prompts). A home with no `~/.zshrc` gets a minimal one, without the new-user questions |
| `micro` | micro 2.0 | a small editor with familiar keys: Ctrl-S saves, Ctrl-Q quits |
| `nano` | nano 8.4 | with its syntax files |
| `vim` | vim 9.1 | with its runtime files (syntax, indent, file types); `vi`, `view` and `ex` are the same program |
| `htop` | htop 3.4 | an interactive process viewer. It lists the processes **of your lease** only (a lease has its own process view); its CPU and memory bars show the whole node, not your lease's limit. Settings are kept in `~/.config/htop` |
| `gh`, `kubectl` | gh 2.108, kubectl 1.38 | static Go programs, off by default |
| `eks-auth` | aws-iam-authenticator 0.7 | logs `kubectl` in to EKS clusters with the lease's own AWS session (it signs the token; nothing needs the `aws` CLI). Off by default; a lease gets it, with `kubectl`, when your config has `kube: eks:` (see [config](config.md#kube)) |

Not in the toolbox: the `aws` CLI (AWS CLI v2 ships only a glibc build: a lease on a musl image could not run it).

**On by default:** git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop. The policy changes that per class (below).

## One build for every image: the libc strategy

A lease image can be glibc (Debian, Ubuntu) or musl (Alpine), and a tool must run on both without using the image's own libraries. Three kinds of tool:

- **static programs**: `jq`, `yq`, `uv`, `gh`, `kubectl`, `eks-auth`, `micro` (Go and Rust releases linked statically) and the shell scripts (`nvm`). They run anywhere.
- **programs that need libraries** (`git`, `curl`, `ssh`, `rsync`, `bash`, `zsh`, `nano`, `vim`, `htop`): the **Alpine (musl) build, copied out with every library it links and the musl loader, and made
  relocatable** (`toolbox/scripts/bundle.sh`). Each ELF file gets `patchelf --set-interpreter /opt/berth-tools/<tool>/lib/ld-musl-<arch>.so.1` and an `$ORIGIN`
  rpath, so it runs under *its own* loader and libraries, on a glibc kernel userland as well as a musl one. The loader's path is fixed because the pod mounts
  each tool at exactly `/opt/berth-tools/<tool>`. musl also does DNS and `/etc/passwd` lookups itself, so none of glibc's NSS plug-ins is needed.
- **a small wrapper** where a program needs to be told where it lives: `git` (exec path, templates, CA bundle), `curl` (CA bundle), `scp` and `sftp` (where `ssh` is),
  and `bash`, `zsh`, `nano`, `vim` and `htop` (where the terminal descriptions and their runtime files are).
  The wrappers are plain `sh` scripts that `exec` the real binary.

The alternative, separate glibc and musl builds of each tool, would have doubled the image and the test matrix. The cost of the chosen one is that every
tool carries its own copy of the libraries it needs (the image is about 255 MB: most of it `kubectl`, `uv` and `gh`, which are single large static files, then `micro`, `vim` with its
runtime files and `git`).

Node itself is not in the toolbox: `nvm` downloads it. On **glibc** images the official build runs, once a glibc `libatomic` is there (a bare Debian lacks it, and the
`nvm` tool brings one, used only when the image has none). On **Alpine** nvm asks for the unofficial **musl** builds of Node
(`NVM_NODEJS_ORG_MIRROR=https://unofficial-builds.nodejs.org/download/release`, set by the tool when it sees `/etc/alpine-release`), which need `libstdc++` and
`libgcc`; the tool brings those too and puts them on `LD_LIBRARY_PATH` only when the image has no `libstdc++` of its own. Those builds are the Node project's
experimental musl builds: they have been installed and run in the tests, but they are not a supported platform of Node.

## The pod

The toolbox is one **image volume** (`toolbox`) next to the overlay's (`tools`). Each tool the lease asked for is mounted from it **on its own**, read-only, by
the main container only:

```yaml
- {name: toolbox, mountPath: /opt/berth-tools/git, subPath: tools/git, readOnly: true}
```

so a lease with `--tools git,uv` has `/opt/berth-tools/git` and `/opt/berth-tools/uv` and nothing else under `/opt/berth-tools`. (They are under
`/opt/berth-tools`, beside `/opt/berth`, because `/opt/berth` is a read-only mount and a mount point cannot be created inside one.) The pod also carries the
annotation `berth/tools: "git,uv"` (sorted), which `berth ps` and admission read. Tools need the overlay in **volume** mode and a kubelet that supports `subPath` on image volumes
(checked on Kubernetes 1.37 with containerd 2.x, kind and EKS-like; older versions are untested).

**`$HOME/.local/bin`** is always on PATH too, with or without the toolbox: it is where `uv tool install`, `pipx`, `pip install --user` and many installers put commands.
It is added in `berth-session` and in the login-shell snippet, after berth's own bin and the tools and before the image's PATH, whether or not the directory exists yet (it
appears when the first command is installed), and only once when both run. A command installed there is found by `berth exec LEASE CMD`, by login shells, by detached jobs and by
`berth run`.

**PATH and environment.** `berth-session` (what `berth exec`, `berth run` and detached jobs start through) and the login-shell snippet
(`/etc/profile.d/zz-berth.sh`) add `/opt/berth-tools/<tool>/bin` of every mounted tool to PATH, in front of the image's own PATH: a lease gets the tool it asked for,
whatever the image has. A tool may also ship an `env.sh`, which both source:

- `nvm/env.sh`: `NVM_DIR=$HOME/.nvm`, `NVM_SYMLINK_CURRENT=true` and `$NVM_DIR/current/bin` on PATH. nvm is a shell function, not a program, so the tool also has a
  `bin/nvm` **launcher** that sources `nvm.sh` and runs the function for one command. That is why `berth exec LEASE nvm install 22` works. Every `nvm install` and
  `nvm use` re-points `$NVM_DIR/current`, so `node`, `npm` and `npx` are found by any later command, detached jobs included. In an **interactive login shell** the
  snippet sources `nvm.sh` itself, so `nvm use 20` changes that shell. *Limit:* a version chosen with `nvm use` in one shell is the default for later commands only
  because `current` points at it; there is one current version per home, not per shell.
- `uv/env.sh`: `UV_LINK_MODE=copy` (the home and the work directory are different volumes, so uv cannot hard-link from its cache into an environment).

Because versions and caches live in the home, `--home` keeps them between leases; an ephemeral home downloads them again each time (Node is about 30 MB, a Python
about 40 MB).

## Shells and editors

- **Terminal descriptions.** A bare Alpine has no terminfo database, so a shell or editor on it would fall back to a dumb terminal. `bash`, `zsh`, `nano`, `vim` and `htop` each
  carry a small terminfo directory (`xterm`, `xterm-256color`, `screen`, `tmux`, `tmux-256color`, `linux`, `vt100`, `rxvt`, `alacritty`, `kitty`, `foot`, `wezterm` and a few more)
  and their wrappers add it to `TERMINFO_DIRS` after the image's own directories. A terminal that is in none of those still needs the image's database
  (`ncurses-term` on Debian). `micro` needs none.
- **bash.** The default login shell: `berth exec LEASE` with no command opens `bash -l` when the lease has a bash (the image's, else the toolbox's), else `sh -l`
  (see [Choosing your shell](#choosing-your-shell) to change it). Login shells read `/etc/profile` and so berth's profile snippet. Berth itself never needs bash in a
  lease: its scripts (jobs, `cp`, the banner) are POSIX `sh`, which every image has.
- **zsh.** The binary finds its modules and functions through `module_path` and `fpath`, which zsh cannot take from the environment, so its wrapper starts it with `ZDOTDIR`
  pointing at a small startup shim in the tool. The shim sets the two paths, runs berth's profile snippet in a login shell, puts `ZDOTDIR` back to *your* directory
  (your own `ZDOTDIR`, else your home) and runs your `.zshenv`; after that zsh reads your startup files as usual. **If you have none** (no `.zshenv`, `.zprofile`, `.zshrc` or `.zlogin`), zsh would
  ask its new-user questions; it gets a minimal `.zshrc` from the tool instead (history in `~/.zsh_history`, emacs keys, completion, a short prompt), until you create your own.
  A zsh run with `-f` (no startup files at all) cannot load its modules. `zsh -l` is the usual way to start it: `berth exec LEASE zsh -l`.
- **Making zsh your shell.** Put `shell: zsh` in `berth config`, or start the lease with `berth up IMAGE --shell zsh`. See below.
- **EDITOR.** Login shells set `EDITOR` to the first of `nano`, `micro`, `vim` that the lease has, if it is not set already, so `git commit` and `crontab -e` have an editor.
  Set your own in `~/.profile` (it wins), or leave out the ones you do not want with `--tools`.
- **nano** reads `/etc/nanorc` and `~/.nanorc`; a lease image has no `/etc/nanorc`, so the tool's wrapper passes its own rc file (nano's defaults plus the syntax files) unless you have a
  `~/.nanorc` or `~/.config/nano/nanorc` (add `include "/opt/berth-tools/nano/share/nano/*.nanorc"` to yours). **vim** gets `VIM` and `VIMRUNTIME` from its wrapper; with no `~/.vimrc` it
  loads vim's `defaults.vim` (syntax on, file-type detection). **micro** keeps its settings in `~/.config/micro`; truecolor is off unless you set `MICRO_TRUECOLOR=1`.

## Choosing your shell

`berth exec LEASE` with no command opens the login shell of the lease user, the program named in that user's `/etc/passwd` entry. `berth-prepare` writes the entry when the
lease starts, so a lease has one answer and everything that reads the entry agrees (`su`, `sudo -i`, tmux). By default it is **bash when the lease has one, else sh**.
You can ask for a different one by name, `bash`, `zsh` or `sh` (never a path):

| where | how | wins over |
|---|---|---|
| one lease | `berth up IMAGE --shell zsh` (also `berth run`) | everything below |
| your shell session | `export BERTH_SHELL=zsh` | the config |
| every lease | `shell: zsh` in `berth config edit` | the default |

`berth info` says which shell a lease started now would give you. The program is looked for in the image first (`/bin`, `/usr/bin`, `/usr/local/bin`), then in the toolbox when the
lease has that tool, so zsh on a bare Debian or Alpine needs the `zsh` tool, which is on by default (`--tools none` or `-zsh` turns it off). **When the lease has no such shell** (say
`--shell zsh --tools none` on Alpine), `berth up` tells you where zsh would have come from, the lease opens its default shell, and a login shell prints one line saying so.
Only a login shell is changed: `berth exec LEASE CMD` runs `CMD` as you typed it, and `berth exec LEASE zsh -l` still starts zsh whatever the choice.

## Policy

```yaml
overlay: {image: ghcr.io/marble-rnd/berth-tools:0.2.0, mode: volume}
toolbox: {image: ghcr.io/marble-rnd/berth-toolbox:0.2.0}     # the chart writes both from values
defaults:
  tools: {allowed: [git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop, gh, kubectl, eks-auth], default: [git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop]}
classes:
  agent:
    tools: {allowed: [git, curl, jq], default: [git]}        # a class's list replaces the one in defaults, each of the two separately
```

- `allowed` is what a class may ask for; absent means every tool. `default` is what a lease gets with no `--tools`; absent means git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop.
  A default the class may not ask for is left out. `berth admin policy check` warns about unknown names, a default outside `allowed`, and a `tools:` block with no
  `toolbox:` section.
- `--tools SPEC`: `all` (everything the class may ask for), `none`, `a,b,c` (exactly these), or `+x,-y` (the defaults, changed). A bare `--tools` and a mix of
  `git,+gh` are errors. A tool another one needs comes with it (`nvm` needs `curl`) and a note says so; a tool the class may not have is refused before anything is
  created, with the list of the ones it may.
- A cluster whose policy has no `toolbox:` section has no tools: `berth up` works as before, `--tools none` is accepted and anything else says so.
- **Admission** (the chart's `berth-pods` policy, when `toolbox.enabled`): the only image volumes are `tools` (the overlay image) and `toolbox` (the toolbox image,
  pinned by reference); a tool mount is read-only at `/opt/berth-tools/NAME` from `tools/NAME`, in the main container only; every tool is one the class may ask for;
  every mount of the toolbox is such a tool mount; the `berth/tools` annotation names exactly the tools mounted; and **nothing else** may be mounted at or under `/opt/berth-tools`.

The chart: `toolbox.enabled` (default **false**: leases then have what their image has) and `toolbox.image` (empty means
`ghcr.io/marble-rnd/berth-toolbox:<appVersion>`; pin by digest like `overlay.image`). Needs `overlay.enabled` and `overlay.mode: volume`.

## Building and testing

```console
$ docker build -t berth-toolbox:dev toolbox/                        # amd64 or arm64, whatever this machine is; --build-arg STRICT_PINS=0 to try a new version
$ toolbox/test/smoke.sh berth-toolbox:dev                           # every tool (the editors and shells on a pseudo-terminal: needs python3) on stock debian:13, alpine:3.22 and ubuntu:24.04 containers; QUICK=1 skips the downloads
$ kind load docker-image berth-toolbox:dev --name <cluster>
$ TOOLBOX=berth-toolbox:dev TOOLS=berth-tools:dev overlay/test/run.sh kind-<cluster>   # the same, in lease pods (debian and alpine get the tools)
```

`make toolbox-test` runs the smoke test on the dev image; `make check-kind` runs all of it, and the end-to-end test through the client (`TestToolsInOverlayMode`).

Versions and checksums are in `toolbox/versions.env` (a Go test keeps the catalogue the client shows equal to it). Downloads without a pinned checksum are
refused. The eight programs from Alpine are pinned by the base image digest and the exact package versions (`apk add git=2.49.1-r0`); when Alpine moves on, the
build fails, which is the signal to bump them and re-run the tests. Their libraries come from the same snapshot and are listed in
`share/licenses/alpine-packages.txt` inside the image. Components, licences and sources: `toolbox/NOTICE`.

**Multi-architecture.** Nothing in the build is x86-specific: the Dockerfile reads `TARGETARCH`, `bundle.sh` takes the loader name from `uname -m`, and every
download has an amd64 and an arm64 pin. Build each architecture natively (as the overlay does) and publish one multi-architecture image. Only x86 has been built and run
so far; the arm64 build, and the tools on a Graviton node, are still to be checked.
