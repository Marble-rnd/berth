# The image contract

berth works with any image that follows this contract. The reference implementation is the `berth-base` image (being moved into this repository).

**The user.** The pod runs as `runner`, uid and gid 1001, with passwordless sudo (the init container runs as root to prepare volumes, then the
main container starts as this user).

**The start command** is `/opt/berth/berth-init`, the pod's PID 1. It must:

1. create `$XDG_RUNTIME_DIR` (`/tmp/xdg`) and `/tmp/berth-sessions`;
2. if `/run/berth/creds/aws.json` exists, write an AWS config into `$AWS_CONFIG_FILE` (under `/run/berth/gen`) whose `credential_process` prints that
   file; and, for each cluster in `/run/berth/config/delegation.yaml` under `kube.eks`, write a kubeconfig into `$KUBECONFIG`;
3. start `dockerd-rootless.sh` (the daemon reads `/etc/docker/daemon.json`, which berth mounts per lease);
4. when `docker info` answers, create `/tmp/berth-ready`;
5. loop: count live sessions (files named after a process id that is alive, in `/tmp/berth-sessions` for a person's sessions and in `/tmp/berth-setup` for
   berth's own setup sessions); exit 0 after `BERTH_GRACE` seconds with none (`BERTH_IDLE` if no person's session ever came), and after `BERTH_TTL` seconds in
   any case. A setup session keeps the lease alive while it runs and restarts the waiting when it ends, but it is not "a shell": it never turns the idle time
   into the grace.

**`/opt/berth/berth-session`** registers a session and runs a command (a login shell when there is none): it waits for `/tmp/berth-ready`, touches
`/tmp/berth-sessions/$$` (`/tmp/berth-setup/$$` when the environment variable `BERTH_SESSION_KIND=setup` is set, which the client does for init steps, copies,
staging and the rsync transport; the variable is removed before the command runs and an older berth-session ignores it), removes it on exit, then runs the
command in `/home/runner`.

**Environment** the client sets: `PATH`, `USER`, `LOGNAME`, `XDG_RUNTIME_DIR=/tmp/xdg`, `DOCKER_HOST=unix:///tmp/xdg/docker.sock`,
`DOCKERD_ROOTLESS_ROOTLESSKIT_DISABLE_HOST_LOOPBACK=false` (so containers can reach `host.docker.internal`), `BERTH_GRACE`, `BERTH_IDLE`, `BERTH_TTL`,
and the variables you named in your config.

**Docker.** Rootless dockerd, rootlesskit and slirp4netns, with `crun` as the runtime (runc cannot mount sysfs in a user-namespaced pod),
`newuidmap` and `newgidmap` carrying file capabilities rather than the setuid bit (the kernel refuses setuid-root helpers in a user namespace),
and `/etc/subuid` and `/etc/subgid` ranges inside the pod's own 0..65535 mapping (for example `runner:2000:50000`).

**Directories** berth mounts: `/home/runner` (home), `/home/runner/.local/share/docker` (Docker's storage, an emptyDir: overlay storage cannot sit
on the container's own filesystem), the work directory, `/run/berth/gen` (memory), and, when used, `/run/berth/creds`, `/run/berth/files`,
`/run/berth/config`, and `/etc/docker/daemon.json`.

**Tools the client runs inside the lease:** `bash`, `tar` (GNU), coreutils, `setsid`, `tail`, `df`, `find`. `rsync` for `berth rsync`.
