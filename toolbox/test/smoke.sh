#!/usr/bin/env bash
# The toolbox smoke test, without Kubernetes: every tool is mounted at /opt/berth-tools/<name> (the path the pod mounts it at) into stock images, and has to run
# there. Needs docker and network (git clone, curl, nvm, uv download things). The image content is read from a directory (default: exported from the image).
#   toolbox/test/smoke.sh [IMAGE]          IMAGE: the toolbox image (default berth-toolbox:dev)
#   env: BASES="debian:13 alpine:3.22 ubuntu:24.04"   QUICK=1 skips the downloads (nvm install, uv python install)
set -u
IMG=${1:-${TOOLBOX:-berth-toolbox:dev}}
E=public.ecr.aws/docker/library
# the platform of this machine, asked for explicitly: a local tag can point at another architecture (an earlier pull with --platform), and then the tools cannot run
case "$(uname -m)" in x86_64|amd64) PLAT=linux/amd64 ;; aarch64|arm64) PLAT=linux/arm64 ;; *) echo "unsupported machine $(uname -m)"; exit 2 ;; esac
BASES=${BASES:-"$E/debian:13 $E/alpine:3.22 $E/ubuntu:24.04"}
W=$(mktemp -d); trap 'docker rm -f berth-toolbox-smoke >/dev/null 2>&1' EXIT
docker create --name berth-toolbox-smoke "$IMG" /none >/dev/null && docker cp berth-toolbox-smoke:/tools "$W/" || { echo "cannot read $IMG"; exit 2; }
total=0; failed=0
mounts=()
for d in "$W"/tools/*/; do n=$(basename "$d"); [ -d "$d/bin" ] && mounts+=(-v "$d:/opt/berth-tools/$n:ro"); done

# what the overlay gives a lease: a passwd entry for uid 1001 (berth-prepare writes it) and, for an image that has no CA bundle, one at SSL_CERT_FILE
mkdir -p "$W/ca"; docker run --rm --platform "$PLAT" "$E/alpine:3.22" cat /etc/ssl/certs/ca-certificates.crt > "$W/ca/ca-certificates.crt"

check() { # label expected-substring command...   (runs in $BASE as uid 1001 with HOME=/tmp/h, as a lease does)
  local label=$1 want=$2; shift 2
  local out; out=$(docker run --rm --platform "$PLAT" --user 1001:1001 -e HOME=/tmp/h -e SSL_CERT_FILE=/ca/ca-certificates.crt -v "$W/ca:/ca:ro" -v "$W/passwd.$BASEN:/etc/passwd:ro" \
    "${mounts[@]}" "$BASE" /bin/sh -c "$*" 2>&1); local rc=$?
  total=$((total+1))
  if [ $rc -eq 0 ] && printf '%s' "$out" | grep -q -- "$want"; then echo "PASS  [$BASEN] $label"; else failed=$((failed+1)); echo "FAIL  [$BASEN] $label (rc=$rc): $(printf '%s' "$out" | tail -3 | tr '\n' ' ' | cut -c1-300)"; fi
}

# the environment a lease gives: every enabled tool's bin on PATH and its env.sh sourced (what berth-session does)
ENVSETUP='for t in /opt/berth-tools/*; do [ -d "$t/bin" ] && PATH="$t/bin:$PATH"; [ -r "$t/env.sh" ] && . "$t/env.sh"; done; export PATH; mkdir -p $HOME;'
for BASE in $BASES; do
  BASEN=$(echo "$BASE" | sed "s#.*/##" | tr : -)
  docker pull -q --platform "$PLAT" "$BASE" >/dev/null 2>&1
  { docker run --rm --platform "$PLAT" "$BASE" cat /etc/passwd; echo "runner:x:1001:1001:berth lease user:/tmp/h:/bin/sh"; } > "$W/passwd.$BASEN"
  check "git version"        "git version"   "$ENVSETUP git --version"
  check "git clone https"    "cloned"        "$ENVSETUP git clone -q --depth 1 https://github.com/Marble-rnd/berth /tmp/r && echo cloned && git -C /tmp/r log -1 --format=%h"
  check "git init + commit"  "initial"       "$ENVSETUP cd /tmp && git init -q x && cd x && git -c user.name=a -c user.email=a@b commit -q --allow-empty -m initial && git log --oneline"
  check "git ssh transport"  "ssh"           "$ENVSETUP GIT_SSH_COMMAND='ssh -V' git ls-remote git@127.0.0.1:x 2>&1 | head -1; echo ssh"
  check "curl https"         "200"           "$ENVSETUP curl -sS -o /dev/null -w '%{http_code}' https://github.com"
  check "curl version"       "curl 8"        "$ENVSETUP curl --version | head -1"
  check "ssh -V"             "OpenSSH_10"    "$ENVSETUP ssh -V"
  check "ssh-keygen"         "SHA256"        "$ENVSETUP ssh-keygen -q -t ed25519 -N '' -f /tmp/k && ssh-keygen -lf /tmp/k.pub"
  check "scp finds ssh"      "usage"         "$ENVSETUP scp 2>&1 | head -1 | tr A-Z a-z"
  check "rsync local"        "b.txt"         "$ENVSETUP mkdir -p /tmp/s/d /tmp/t && echo x > /tmp/s/d/b.txt && rsync -a /tmp/s/ /tmp/t/ && ls /tmp/t/d"
  check "jq"                 '"b":2'         "$ENVSETUP echo '{\"a\":1,\"b\":2}' | jq -c '{b}'"
  check "yq"                 "b: 2"          "$ENVSETUP echo 'a: 1
b: 2' | yq '{\"b\": .b}'"
  check "uv version"         "uv 0"          "$ENVSETUP uv --version"
  check "gh"                 "gh version"    "$ENVSETUP gh --version"
  check "kubectl"            "Client Version" "$ENVSETUP kubectl version --client"
  check "nvm launcher"       "0.42"          "$ENVSETUP nvm --version"
  if [ -z "${QUICK:-}" ]; then
    check "nvm install + node/npm in a later command" "v2" "$ENVSETUP nvm install --lts >/dev/null 2>&1; . /opt/berth-tools/nvm/env.sh; node -v && npm -v && node -e 'console.log(1+1)'"
    check "uv python + venv + pip"  "ok-uv" "$ENVSETUP cd /tmp && uv python install 3.12 -q && uv venv -q --python 3.12 v && uv pip install -q --python v/bin/python six && v/bin/python -c 'import six; print(\"ok-uv\")'"
  fi
done
echo; echo "$((total-failed)) passed, $failed failed (of $total checks)"
exit $failed
