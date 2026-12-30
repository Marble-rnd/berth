# The overlay: berth-tools

A lease runs **your image**: `debian:13`, `ubuntu:24.04`, `alpine`, `node`, `python`, anything with a Linux userland. What berth adds at the start of the
lease is the **overlay**, an image called `berth-tools` (`ghcr.io/marble-rnd/berth-tools`, public, multi-architecture: amd64 and arm64, versioned with berth:
`berth-tools:0.2.0` goes with berth 0.2.0). It holds rootless Docker and what it needs, and berth's start scripts. Nothing is installed into your image,
and nothing is installed at start: the pieces are static binaries, so the same files run on glibc and on musl.

This page is the contract between berth and the pod it builds. The client builds it (`internal/lease/overlay.go`) when the cluster's policy has an
`overlay:` section, and the chart's admission policy allows exactly it; `overlay/test/` runs the same shape against stock images without the client.

## What is in it

Everything is static. Sizes are for amd64; the arm64 image has the same files.

`/bundle/bin` is what a person finds on their PATH:

- `docker`: the Docker CLI (29.9)
- `sudo`: a 46 KB program that works only if the lease was allowed it (see Sudo)
- `berth-session`: what `berth exec` runs: registers the session, sets the PATH, starts your command or, with none, the lease user's login shell (the passwd shell berth-prepare wrote)

`/bundle/libexec` is for the daemon and the init containers, and is **not** on a person's PATH, so none of these names can shadow a tool of your image:

- `dockerd`, `containerd`, `containerd-shim-runc-v2`, `runc` (BuildKit asks for one), `docker-init`, `docker-proxy`
- `crun`: the runtime containers inside the lease use
- `rootlesskit`, `dockerd-rootless.sh`, `slirp4netns`: rootless Docker and its user-mode network
- `ip` (iproute2, with `tuntap`), `iptables` and friends (legacy): what the Docker bridge needs
- `newuidmap`, `newgidmap`: map a range of ids; they carry file capabilities set at start, not the setuid bit
- `busybox`: runs the scripts in places with no shell, and supplies applets a minimal image lacks (they go last on PATH)
- `berthcap`: sets file capabilities, because minimal images have no `setcap`
- `berth-init`, `berth-prepare`, `berth-overlay`: the start scripts

`/bundle/cli-plugins` has `docker-compose` and `docker-buildx` (the Docker CLI finds them through `~/.docker/config.json`, written at start).
`/bundle/etc` has `daemon.json` and a CA bundle (minimal images have none, and `dockerd` needs one). `/bundle/share/licenses` has the NOTICE with the
licence and source of every component, and the licence texts.

What it does **not** have: `git`, `curl`, `ssh`, `rsync`, `jq`, `yq`, `gh`, `kubectl`, `aws`, compilers, or any language runtime. Those come from your image,
or from the **toolbox** (`--tools`, see [toolbox.md](toolbox.md)): git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop, gh and kubectl, mounted into the lease on request.

## The pod

The init containers and mounts, in order:

1. **`berth-overlay`**: runs in the berth-tools image, as root. Lays the bundle into the `berth` volume (`/opt/berth`), installs the busybox applets,
   and gives `newuidmap` and `newgidmap` their file capabilities. With `BERTH_SUDO=1` it gives `sudo` its capabilities too.
2. **`berth-prepare`**: runs in **your image**, as root, with the `berth` volume mounted read-only. It is the only thing that touches `/etc`: it writes
   copies of `passwd`, `group`, `subuid` and `subgid` (adding the lease user if the image has no uid 1001) into the `etc-overlay` volume, and prepares
   the home volume. It needs nothing from your image: no shell, no `useradd` (it runs the bundled busybox).
3. **the main container**: your image, as **uid 1001, never root**. It runs `/opt/berth/libexec/busybox sh /opt/berth/libexec/berth-init`, which starts
   rootless Docker and ends the lease when the last shell is gone (the sessions berth opens for its own setup are not shells: see [image-contract.md](image-contract.md)). The `etc-overlay` files are mounted over `/etc/passwd`, `/etc/group`, `/etc/subuid`,
   `/etc/subgid`, and a snippet is mounted read-only at `/etc/profile.d/zz-berth.sh` (see "Login shells").

The pod needs: `hostUsers: false`; `procMount: Unmasked`; seccomp and AppArmor `Unconfined`; `allowPrivilegeEscalation: true` (the file capabilities
need `no_new_privs` off); `/dev/net/tun` mounted at `/dev/net/tun` (on a real node that is a file on the node's root disk, see the chart README); `fsGroup`
1001; emptyDir volumes `berth`, `etc-overlay`, `home` (at `/home/runner`) and `docker-data` (at `/home/runner/.local/share/docker`: Docker's storage cannot
sit on the container's own filesystem).

### Delivery modes

- **copy** (works everywhere): the whole bundle (about 370 MB) is copied into the `berth` volume.
- **volume**: the bundle is mounted read-only as an OCI **image volume** at `/opt/berth-ro`, and only what needs capabilities or must exist before that
  mount is copied (about 1.4 MB). No copy, and the layers are shared between leases on a node, so a lease starts in a few seconds. It needs the kubelet's
  `ImageVolume` support and a containerd that has it (kubelet 1.37 and containerd 2.x have it: checked on kind and on EKS 1.37).

The mode is told to the scripts with `BERTH_MODE` (init container 1) and `BERTH_RO` (the main container: `/opt/berth` in copy mode, `/opt/berth-ro/bundle`
in volume mode). The two modes pass the same tests.

## Environment

| variable | where | meaning |
|---|---|---|
| `BERTH_MODE` | init 1 | `copy` (default) or `volume` |
| `BERTH_SUDO` | init 1 | `1` gives `sudo` its capabilities; anything else leaves it unable to work |
| `BERTH_USER`, `BERTH_UID` | init 2 | the lease user (default `runner`, 1001). An image whose uid 1001 already belongs to someone is used as it is |
| `BERTH_RO` | main | the read-only bundle root (see above) |
| `BERTH_IDLE`, `BERTH_GRACE`, `BERTH_TTL` | main | seconds to wait for the first shell (300; berth's own setup sessions are not a shell, the wait restarts when they end), seconds with no shell before the lease ends (30), hard limit (28800) |
| `HOME`, `USER`, `LOGNAME` | main | `/home/runner`, `runner`, `runner` |
| `DOCKERD_ROOTLESS_ROOTLESSKIT_NET` | main | defaults to `slirp4netns` |

The image's own `PATH` is kept. `berth-session` builds a person's PATH as the toolbox tools the lease asked for, `bin`, **`$HOME/.local/bin`** (where `uv tool install`, `pipx` and `pip install --user` put commands; always there, whether or not the directory exists yet, never twice), then the image's PATH, then the busybox applets; `berth-init` gives the daemon
`libexec` as well.

### Login shells

A stock image's `/etc/profile` **resets PATH** (Debian, Ubuntu and Alpine all do), so a login shell (`berth exec LEASE`, `bash -lc`, `su -l`, a tmux or ssh-style
shell) would lose `docker` and the rest of `bin`, even though `berth exec` (not a login shell) finds them. `berth-prepare` therefore writes
`zz-berth.sh` into the `etc-overlay` volume, and the main container mounts it read-only at `/etc/profile.d/zz-berth.sh`. Login shells source
`/etc/profile.d/*.sh` after the reset (`zz-` sorts last), and the snippet puts back exactly what `berth-session` builds: `/opt/berth/bin`, the read-only
bundle's `bin` (volume mode), and `/opt/berth/sbin` last. It is idempotent, POSIX `sh`, looks at which directories exist (the same file serves both modes),
and also sets `DOCKER_HOST`, `XDG_RUNTIME_DIR` and, for an image with no CA bundle, `SSL_CERT_FILE`, so `su -l` (which clears the environment) still reaches the
rootless daemon.

What a base image must provide for this: an `/etc/profile` that sources `/etc/profile.d/*.sh`. Debian 13, Ubuntu 24.04 and Alpine 3.22 do. A pod made with an
older berth-tools image (whose `berth-prepare` does not write the file) still starts: kubelet makes the missing `subPath` an empty directory, so
nothing breaks, but the login-shell PATH is not fixed, and on Ubuntu a login shell prints one `is a directory` line (Debian and Alpine print nothing). Measured
with the published berth-tools image from before this fix. Update berth-tools to fix it.

## Delegated credentials

`berth-init` turns the credentials berth delivers (`/run/berth/creds/aws.json`) into an AWS config in `/run/berth/gen` (a memory volume, never the home), a
`credential_process` that prints the delivered file; the pod's environment points `AWS_CONFIG_FILE` and `KUBECONFIG` there. Kubeconfigs for the EKS clusters named
in the delegation config need the `aws` CLI and `yq`, which the overlay does not carry (`yq` is a toolbox tool; the `aws` CLI is not in the toolbox yet): without them `berth-init` says
`kube: delegation needs aws and yq in the image; skipped` and carries on.

## What an image must provide

A Linux userland with a C library of any kind: that is all. Not needed: a shell (the scripts run on the bundled busybox), `useradd`, `sudo`, `ip`,
`iptables`, a CA bundle, a `passwd` or `group` file (a missing one is created). A login shell for a person is what the passwd entry says: `bash` when the lease has one, else `sh`, or the shell the person chose (`shell:`, `--shell`: see [toolbox](toolbox.md#choosing-your-shell)).
Not supported yet: a read-only root filesystem that stops `berth-prepare` writing the home skeleton, and images whose files `berth-prepare` cannot read as root.

## Sudo

Off by default. `berth-overlay` gives `bin/sudo` the file capabilities `cap_setuid,cap_setgid` only when the lease is allowed sudo: the capability on that one
file *is* the policy. Without it `sudo` fails, a copy of it fails, a person cannot set capabilities, and `/opt/berth` is read-only. The main container never
runs as root. With it, `sudo` gives uid 0 *inside the lease's user namespace* (not on the node), `apt-get install` and `apk add` work, and there are no
password prompts, no sudoers files and no `sudo -l`.

## The client and the cluster

**Policy.** The cluster owner turns the overlay on with a top-level section in the policy (the chart writes it from `overlay.enabled`, and `overlay.image`
defaults to `ghcr.io/marble-rnd/berth-tools:<the chart's appVersion>`):

```yaml
overlay:
  image: ghcr.io/marble-rnd/berth-tools:0.1.0
  mode: volume          # or copy
defaults: {sudo: deny}  # the default
classes:
  human: {sudo: allow}
```

Without an `overlay:` section a lease is built the older way and needs an image with berth baked in (`dev-runner`); this stays for now so existing clusters
keep working. The lease image is the policy image the person names (`berth up IMAGE`), as before: with the overlay it can be any stock image.

**What the overlay replaces** in the pod the client builds:

- the `init-home` init container: `berth-prepare` now makes the home and work directories, copies the skeleton files and links delivered files into place
  (`BERTH_LINKS`, `BERTH_WORKDIR`), with the bundled busybox, so it needs no shell in the image;
- the `docker-config` ConfigMap: the daemon's configuration is the bundle's `etc/daemon.json`, and the lease's `host-gateway-ip` reaches it as
  `BERTH_HOST_GATEWAY` (so containers still reach `host.docker.internal`);
- the container's `PATH` setting: the image's own `PATH` is kept, and `berth-session` adds `bin` to a person's PATH;
- the start command: the main container runs `busybox sh /opt/berth/libexec/berth-init`. A link `/opt/berth/berth-session` keeps the path `berth exec` and
  `berth exec` use.

What stays: the tier's size and placement (the tier is separate from the image), pull secrets, the `tun` device (from `tun_path`), delivered credentials, files and delegation, the home
volume (`--home` is still the persistent claim), the work volume, the deadline, `hostUsers: false`.

**Sudo.** `berth up --sudo` asks for it. The client refuses before it creates anything if the class does not allow it (`sudo: allow` in the class or
in the defaults; the class wins) and if the cluster has no overlay. A lease that asked carries `BERTH_SUDO=1` on its first init container and the
annotation `berth/sudo: "true"`. `berth info` shows whether your class may.

**Admission** (the chart's `berth-pods` policy, with the overlay on): a lease has exactly two init containers, `berth-overlay` in exactly the overlay image
and `berth-prepare`, with exactly berth's commands; one container, `main`, running exactly `berth-init`; the only image volume it may mount is the overlay
image; the images of `main` and `berth-prepare` are the named image's reference (the `berth/image` label); and a pod that asks for sudo (the annotation, or `BERTH_SUDO=1` in any container)
is refused unless its class allows it, so the check holds for someone who does not use the client. These rules need Kubernetes 1.31 or newer (the chart
refuses to render otherwise); `mode: volume` also needs the kubelet's `ImageVolume` support (Kubernetes 1.33 or newer).

The environment and the mounts are pinned too, because `berth-overlay` is the one process that reads `BERTH_SUDO` (it gives `sudo` its capabilities) and `berth-prepare`
runs as root in the person's image:

- **No `envFrom` in any container** (admission cannot see which keys a ConfigMap or Secret would inject). `berth-overlay` takes exactly two literal variables,
  `BERTH_SUDO` (`0` or `1`) and `BERTH_MODE`, and `berth-prepare` only `BERTH_LINKS`, `BERTH_WORKDIR`, `BERTH_SHELL` (bash, zsh or sh, equal to the `berth/shell` annotation) and
  `BERTH_TOOLS` (equal to the `berth/tools` annotation), never from `valueFrom`; no other container may set
  `BERTH_SUDO` at all.
- **Sudo fails closed.** It counts as asked unless `BERTH_SUDO` is an explicit literal `0` on `berth-overlay`: a missing value, a `valueFrom`, or the
  `berth/sudo` annotation all mean "asked", so the class check cannot be skipped by hiding the request.
- **Mounts.** `berth-overlay` mounts only the `berth` volume at `/opt/berth`, with no `subPath`; `berth-prepare` only the client's own mounts, `berth` read-only;
  nothing may be mounted over `/`, `/opt`, `/opt/berth` or `/opt/berth-ro` except berth's own mounts (read-only where berth makes them read-only); only berth's
  four `/etc` files and the read-only `/etc/profile.d/zz-berth.sh` may use a `subPath`, and `subPathExpr` never; nothing may be mounted at `/etc` or
  `/etc/profile.d`, or under it, except that one snippet; mount paths must be absolute and clean (no `..`, `//`, `/./`, trailing `/`); the `berth` and
  `etc-overlay` volumes are emptyDir volumes; the only image volume is the overlay's, named `tools` (none in copy mode). The one mount the API server adds by
  itself, the service account token, is allowed as that exact read-only mount.

**Tools.** With a `toolbox:` section in the policy, a lease may also mount tools from the berth-toolbox image (a second image volume, `toolbox`, one read-only
`subPath` mount per tool at `/opt/berth-tools/NAME`, and the annotation `berth/tools`); admission pins that image and allows only the tools the class may ask for.
The contract is in [toolbox.md](toolbox.md).

## Building and testing

```console
$ docker build -t berth-tools:dev overlay/                      # amd64 or arm64, whatever this machine is; --build-arg STRICT_PINS=0 to try a new version
$ kind load docker-image berth-tools:dev --name <cluster>       # a kind cluster from hack/kind-node: user-namespace pods need it
$ overlay/test/run.sh kind-<cluster>                            # debian 13, ubuntu 24.04, alpine 3.22 x copy and volume, plus sudo on
```

Versions and per-architecture checksums are in `overlay/versions.env`; a download without a pinned checksum is refused. `.github/workflows/overlay.yml`
builds both architectures natively, runs the tests on kind, and on main and tags publishes `ghcr.io/marble-rnd/berth-tools` with an SBOM, a Trivy scan
and a provenance attestation. Components, licences and where to get their source: `overlay/NOTICE`.
