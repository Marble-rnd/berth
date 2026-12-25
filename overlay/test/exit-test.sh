#!/usr/bin/env bash
# usage: exit-test.sh POD [sudo(0|1)]   -> PASS/FAIL lines, run as the lease user through berth-session. env: CTX, NS. Exit status: the number of failures.
p=$1; sudo=${2:-0}
CTX=${CTX:-kind-berth-overlay}; NS=${NS:-berth-overlay-test}
E=public.ecr.aws/docker/library   # Docker Hub rate-limits the CI runners' addresses; the same images are on public ECR
ex() { kubectl --context "$CTX" -n "$NS" exec "$p" -c main -- /opt/berth/libexec/busybox sh /opt/berth/bin/berth-session "$@"; }
fails=0
# the retry helper for registry rate limits, and the compose file, go into the pod through stdin (kubectl cp needs tar, which an image may lack)
put() { kubectl --context "$CTX" -n "$NS" exec -i "$p" -c main -- /opt/berth/libexec/busybox sh -c "cat > $2 && chmod +x $2" < "$(dirname "$0")/$1"; }
put rl.sh /tmp/rl; put compose.yaml /tmp/compose.yaml
t() { # label cmd...   (the command's output is kept for the failure message)
  local label=$1; shift; local out; out=$(timeout 300 kubectl --context "$CTX" -n "$NS" exec "$p" -c main -- /opt/berth/libexec/busybox sh /opt/berth/bin/berth-session "$@" 2>&1); local rc=$?
  if [ $rc -eq 0 ]; then printf 'PASS  %s\n' "$label"; else printf 'FAIL  %s\n        %s\n' "$label" "$(printf '%s' "$out" | tail -4 | tr '\n' '|' | cut -c1-400)"; fails=$((fails+1)); fi
}
t "runs as the lease user (uid 1001, home /home/runner)" sh -c 'test "$(id -u)" = 1001 && test "$(id -un)" = runner && test "$HOME" = /home/runner && test -w /home/runner'
t "no root in the main container (cannot write /etc/passwd)" sh -c '! sh -c ": >> /etc/passwd" 2>/dev/null'
t "docker info says rootless, crun default" sh -c 'docker info >/tmp/info.out 2>&1; grep -q rootless /tmp/info.out && grep -q "Default Runtime: crun" /tmp/info.out || { tail -6 /tmp/info.out; exit 1; }'
t "docker run hello-world" sh -c "/tmp/rl docker run --rm $E/hello-world >/tmp/hello.out 2>&1; grep -q 'Hello from Docker' /tmp/hello.out || { tail -4 /tmp/hello.out; exit 1; }"
t "docker build with RUN apk add" sh -c "rm -rf /tmp/b && mkdir -p /tmp/b && cd /tmp/b && printf 'FROM $E/alpine:3.22\nRUN apk add --no-cache curl >/dev/null && curl --version | head -1\n' > Dockerfile && /tmp/rl docker build -t overlay-b:1 . 2>&1 | tail -3 && docker image inspect overlay-b:1 >/dev/null"
t "container reaches the internet (wget https)" sh -c "/tmp/rl docker run --rm $E/alpine:3.22 wget -q -O- --timeout=20 https://example.com >/tmp/net.out 2>&1; grep -qi 'example domain' /tmp/net.out || { tail -4 /tmp/net.out; exit 1; }"
t "docker compose: two containers talk by service name" sh -c "cd /tmp && E=$E /tmp/rl docker compose -f compose.yaml up --abort-on-container-exit --exit-code-from probe 2>&1 | tee /tmp/compose.out | tail -3; grep -q probe-ok /tmp/compose.out; rc=\$?; E=$E docker compose -f compose.yaml down >/dev/null 2>&1; exit \$rc"
t "the bundle's internals are not on a person's PATH (only docker, sudo, berth-session are)" sh -c '
  bad=""
  for x in dockerd containerd containerd-shim-runc-v2 runc crun rootlesskit slirp4netns newuidmap newgidmap berthcap iptables ip; do
    r=$(command -v "$x" 2>/dev/null) || continue
    case $r in /opt/berth/libexec/*|/opt/berth-ro/*) bad="$bad $x=$r";; esac
  done
  [ -z "$bad" ] || { echo "on PATH:$bad"; exit 1; }
  case "$(command -v docker)" in /opt/berth/bin/docker|/opt/berth-ro/bundle/bin/docker) ;; *) echo "docker is $(command -v docker)"; exit 1;; esac'
if [ "$sudo" = 1 ]; then
  t "sudo works when the lease is allowed it (uid 0, can write /etc)" sh -c 'test "$(sudo id -u)" = 0 && sudo sh -c ": >> /etc/hosts"'
else
  t "sudo is refused when the lease is not allowed it" sh -c '! sudo id 2>/dev/null'
fi
exit "$fails"
