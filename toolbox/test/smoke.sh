#!/usr/bin/env bash
# The toolbox smoke test, without Kubernetes: every tool is mounted at /opt/berth-tools/<name> (the path the pod mounts it at) into stock images, and has to run
# there. Needs docker and network (git clone, curl, nvm, uv download things). The image content is read from a directory (default: exported from the image).
#   toolbox/test/smoke.sh [IMAGE]          IMAGE: the toolbox image (default berth-toolbox:dev)
#   env: BASES="debian:13 alpine:3.22 ubuntu:24.04"   QUICK=1 skips the downloads (nvm install, uv python install)
#   needs python3 for the editors: toolbox/test/pty-run.py types into them on a pseudo-terminal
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

# ptyedit LABEL TERM EXPECT KEYS CMD...: run CMD (an editor, on /edit/FILE) on a pseudo-terminal in the container, type KEYS, and see that the file holds EXPECT afterwards.
# The directory /edit is shared with this machine, so the file is read from here; no terminfo or "unknown terminal" complaint may appear on the screen either.
ptyedit() {
  local label=$1 term=$2 want=$3 keys=$4; shift 4
  local file=${*: -1}; file=${file#/edit/}
  file=${PTY_RESULT:-$file}   # the file to read afterwards, when the keys write their answer to another one
  rm -f "$W/edit/$file" "$W/edit/$(basename "${*: -1}")"; mkdir -p "$W/edit"; chmod 777 "$W/edit"
  local out; out=$(python3 "$(dirname "$0")/pty-run.py" "$keys" docker run --rm -it --platform "$PLAT" --user 1001:1001 -e HOME=/tmp/h -e TERM="$term" -e SSL_CERT_FILE=/ca/ca-certificates.crt -v "$W/ca:/ca:ro" -v "$W/passwd.$BASEN:/etc/passwd:ro" \
    -v "$W/edit:/edit" "${mounts[@]}" "$BASE" /bin/sh -c "$ENVSETUP exec $*" 2>&1); local rc=$?
  total=$((total+1))
  if [ $rc -eq 0 ] && grep -q -- "$want" "$W/edit/$file" 2>/dev/null && ! printf '%s' "$out" | grep -q -i -E 'error opening terminal|unknown terminal|cannot find terminfo|unknown syntax'; then echo "PASS  [$BASEN] $label"
  else failed=$((failed+1)); echo "FAIL  [$BASEN] $label (rc=$rc, file: $(head -c 80 "$W/edit/$file" 2>&1 | tr '\n' '|'))"; fi
}

# ptyshow LABEL TERM KEYS CMD...: run CMD (a full-screen program that draws and then quits on a key) on a pseudo-terminal in the container, type KEYS, and see that it
# exits 0, drew the words in WANT (a grep -E pattern) and no terminfo complaint appeared on the screen.
ptyshow() {
  local label=$1 term=$2 want=$3 keys=$4; shift 4
  local out; out=$(python3 "$(dirname "$0")/pty-run.py" "$keys" docker run --rm -it --platform "$PLAT" --user 1001:1001 -e HOME=/tmp/h -e TERM="$term" -v "$W/passwd.$BASEN:/etc/passwd:ro" \
    "${mounts[@]}" "$BASE" /bin/sh -c "$ENVSETUP exec $*" 2>&1); local rc=$?
  total=$((total+1))
  # what the screen says in words: the colour and cursor codes between the words are taken out, the lines joined
  local plain; plain=$(printf '%s' "$out" | sed -E 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/\x1b\(B//g; s/\x1b[=>]//g' | tr '\r\n' '  ')
  if [ $rc -eq 0 ] && printf '%s' "$plain" | grep -a -q -E -- "$want" && ! printf '%s' "$out" | grep -a -q -i -E 'error opening terminal|unknown terminal|cannot find terminfo|error: '; then echo "PASS  [$BASEN] $label"
  else failed=$((failed+1)); echo "FAIL  [$BASEN] $label (rc=$rc, screen: $(printf '%s' "$plain" | tr -c '[:print:]' ' ' | tr -s ' ' | tail -c 330))"; fi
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
  check "eks-auth version"   "0.7.25"        "$ENVSETUP aws-iam-authenticator version"
  # signing is offline: the token needs no network, only credentials (static keys here)
  check "eks-auth token (env keys)" "k8s-aws-v1." "$ENVSETUP AWS_ACCESS_KEY_ID=AKIAFAKEFAKEFAKE AWS_SECRET_ACCESS_KEY=fakefakefakefakefakefakefakefakefake AWS_SESSION_TOKEN=t aws-iam-authenticator token -i smoke --region us-east-2 | grep -o 'k8s-aws-v1[.]' | head -1"
  # a lease has its credentials as a credential_process in a generated config: the exec block of berth's kubeconfig relies on exactly this
  check "eks-auth token (lease-style credential_process)" "ExecCredential k8s-aws-v1." "$ENVSETUP printf '{\"Version\":1,\"AccessKeyId\":\"AKIAPROC\",\"SecretAccessKey\":\"fakefakefakefakefakefakefakefake\",\"SessionToken\":\"t\",\"Expiration\":\"2031-01-01T00:00:00Z\"}' > /tmp/h/creds.json && printf '[default]\\ncredential_process = cat /tmp/h/creds.json\\n' > /tmp/h/aws-config && out=\$(AWS_CONFIG_FILE=/tmp/h/aws-config AWS_PROFILE=default AWS_EC2_METADATA_DISABLED=true aws-iam-authenticator token -i smoke --region eu-west-1) && { echo \$out | grep -o ExecCredential | head -1; echo \$out | grep -o 'k8s-aws-v1[.]' | head -1; } | tr '\\n' ' '"
  check "nvm launcher"       "0.42"          "$ENVSETUP nvm --version"
  check "bash version"       "5.2"           "$ENVSETUP bash --version | head -1"
  check "bash script"        "42"            "$ENVSETUP bash -c 'echo \$((6*7))'"
  check "bash login shell"   "login-ok"      "$ENVSETUP bash -lc 'echo login-ok'"
  check "zsh version"        "zsh 5.9"       "$ENVSETUP zsh --version"
  check "zsh modules and functions" "mod-ok fn-ok" "$ENVSETUP zsh -c 'zmodload zsh/datetime && echo mod-ok && autoload -Uz compinit && compinit -u -d /tmp/h/zcd && echo fn-ok' | tr '\n' ' '"
  check "zsh no setup wizard" "zsh-ok"       "$ENVSETUP out=\$(zsh -l -i -c 'echo zsh-ok' </dev/null 2>&1); case \$out in *newuser*|*new-user*|*'Z Shell configuration function'*) echo WIZARD; exit 1;; esac; echo \$out"
  check "zsh uses the person's own .zshrc" "mine-ok" "$ENVSETUP echo 'echo mine-ok' > /tmp/h/.zshrc; zsh -i -c true </dev/null 2>&1"
  check "micro version"      "Version: 2"    "$ENVSETUP micro -version | head -1"
  check "nano version"       "GNU nano"      "$ENVSETUP nano --version | head -1"
  check "vim version"        "IMproved 9"    "$ENVSETUP vim --version | head -1"
  check "htop version"       "htop 3.4"      "$ENVSETUP htop --version | head -1"
  check "htop terminfo"      "ok"            "$ENVSETUP ls /opt/berth-tools/htop/share/terminfo/x/xterm-256color >/dev/null && echo ok"
  check "vi, view, ex"       "IMproved"      "$ENVSETUP vi --version | head -1; view --version | head -1; ex --version | head -1"
  check "vim runtime files"  "/opt/berth-tools/vim/share/vim/" "$ENVSETUP vim -es -c 'redir! > /tmp/vrt' -c 'echo findfile(\"syntax/python.vim\", &rtp)' -c 'redir END' -c q; cat /tmp/vrt"
  check "nano syntax files"  "sh.nanorc"     "$ENVSETUP ls /opt/berth-tools/nano/share/nano/"
  check "terminfo for xterm-256color and tmux-256color" "ok" "$ENVSETUP ls /opt/berth-tools/nano/share/terminfo/x/xterm-256color /opt/berth-tools/nano/share/terminfo/t/tmux-256color >/dev/null && echo ok"
  # the editors on a pseudo-terminal: type text, save, quit; the file has to hold it (python3 and docker -t on this machine)
  if command -v python3 >/dev/null 2>&1; then
    ptyedit "nano edits and saves (xterm-256color)"  xterm-256color 'hello' '["hello", "\u000f", "\r", "\u0018"]' nano /edit/f.txt
    ptyedit "nano edits and saves (tmux-256color)"   tmux-256color  'hello' '["hello", "\u000f", "\r", "\u0018"]' nano /edit/f.txt
    ptyedit "vim edits and saves"                    xterm-256color  'hello' '["ihello", "\u001b", ":wq\r"]' vim /edit/f.txt
    ptyedit "vi edits and saves"                     xterm-256color  'hello' '["ihello", "\u001b", ":wq\r"]' vi /edit/f.txt
    ptyshow "htop draws its screen (PID and CPU columns) and quits with q (xterm-256color)" xterm-256color 'PID.*CPU' '["q"]' htop
    ptyshow "htop on tmux-256color"                  tmux-256color  'PID.*CPU' '["q"]' htop
    # in a container the list holds the container's own processes only: the first, PID 1, is htop itself (its command is cut at 80 columns: /opt/berth-to...)
    ptyshow "htop lists the container's own processes (PID 1 is htop itself)" xterm-256color 'PID USER.* 1 +(runner|1001) .*/opt/berth-to' '["q"]' htop
    ptyedit "micro edits and saves"                  xterm-256color  'hello' '["hello", "\u0013", "\u0011"]' micro /edit/f.txt
    PTY_RESULT=f.txt ptyedit "vim has syntax colouring for a .py file" xterm-256color '1/python' '["ihello", "\u001b", ":w\r", ":redir! > /edit/f.txt | echo exists(\"g:syntax_on\") . \"/\" . &filetype | redir END\r", ":q\r"]' vim /edit/s.py
  else
    echo "SKIP  [$BASEN] the editors on a pty (no python3)"
  fi
  if [ -z "${QUICK:-}" ]; then
    check "nvm install + node/npm in a later command" "v2" "$ENVSETUP nvm install --lts >/dev/null 2>&1; . /opt/berth-tools/nvm/env.sh; node -v && npm -v && node -e 'console.log(1+1)'"
    check "uv python + venv + pip"  "ok-uv" "$ENVSETUP cd /tmp && uv python install 3.12 -q && uv venv -q --python 3.12 v && uv pip install -q --python v/bin/python six && v/bin/python -c 'import six; print(\"ok-uv\")'"
  fi
done
echo; echo "$((total-failed)) passed, $failed failed (of $total checks)"
exit $failed
