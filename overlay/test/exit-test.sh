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
# Login shells. A stock image's /etc/profile resets PATH, so a login shell (berth exec, bash -lc, su -l) loses docker unless berth-prepare's snippet in
# /etc/profile.d puts it back. These run STRAIGHT in the container, as its user (uid 1001), not through berth-session (which sets PATH itself and so hides
# the problem). bash where the image has it, sh (Alpine's ash) where not.
KX="kubectl --context $CTX -n $NS exec $p -c main --"
lsh=$($KX sh -c 'command -v bash >/dev/null 2>&1 && echo bash || echo sh' 2>/dev/null)
lt() { # label cmd   (cmd runs in a login shell, as uid 1001)
  local label=$1 cmd=$2 out rc
  out=$(timeout 120 $KX "$lsh" -lc "test \"\$(id -u)\" = 1001 || { echo \"not uid 1001\"; exit 1; }; $cmd" 2>&1); rc=$?
  if [ $rc -eq 0 ]; then printf 'PASS  %s\n' "$label"; else printf 'FAIL  %s\n        %s\n' "$label" "$(printf '%s' "$out" | tail -4 | tr '\n' '|' | cut -c1-400)"; fails=$((fails+1)); fi
}
lt "login shell ($lsh -l, uid 1001) finds docker" 'case "$(command -v docker)" in /opt/berth/bin/docker|/opt/berth-ro/bundle/bin/docker) ;; *) echo "docker is: $(command -v docker || echo not found); PATH=$PATH"; exit 1;; esac'
lt "login shell: PATH does not contain libexec" 'case ":$PATH:" in *libexec*) echo "PATH=$PATH"; exit 1;; esac'
lt "login shell: docker reaches the rootless daemon (DOCKER_HOST is set)" 'docker info --format "{{.ServerVersion}}" >/dev/null'
lt "login shell: docker compose is found" 'docker compose version | grep -qi "compose version"'
# an interactive login shell on a pty, the way `berth exec LEASE` starts one
if command -v script >/dev/null 2>&1; then
  out=$(printf 'command -v docker\ndocker compose version\nexit\n' | timeout 120 script -qec "kubectl --context $CTX -n $NS exec -it $p -c main -- $lsh -l" /dev/null 2>&1 | tr -d '\r')
  if printf '%s' "$out" | grep -q -E '/opt/berth(-ro/bundle)?/bin/docker' && printf '%s' "$out" | grep -qi 'compose version'; then printf 'PASS  %s\n' "interactive login shell on a pty finds docker and docker compose"
  else printf 'FAIL  %s\n        %s\n' "interactive login shell on a pty finds docker and docker compose" "$(printf '%s' "$out" | tail -5 | tr '\n' '|' | cut -c1-400)"; fails=$((fails+1)); fi
else
  printf 'SKIP  interactive login shell on a pty (no `script` here)\n'
fi
# $HOME/.local/bin: where `uv tool install`, pipx, `pip install --user` and many installers put commands. It is on PATH from the start (the directory does not exist yet)
# and exactly once in a login shell.
t "PATH: \$HOME/.local/bin is on PATH before it exists, and a command dropped there later is found" sh -c '
  case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) echo "PATH=$PATH"; exit 1;; esac
  ! command -v hello-lb >/dev/null || { echo "already there"; exit 1; }
  mkdir -p "$HOME/.local/bin" && printf "#!/bin/sh\necho hi-lb\n" > "$HOME/.local/bin/hello-lb" && chmod +x "$HOME/.local/bin/hello-lb" && hello-lb | grep -q hi-lb'
t "PATH: \$HOME/.local/bin comes after berth's bin and before the image's PATH, and once" sh -c '
  n=$(echo "$PATH" | tr : "\n" | grep -c "^$HOME/.local/bin$"); [ "$n" = 1 ] || { echo "$n entries: $PATH"; exit 1; }
  case ":$PATH:" in *":/opt/berth/bin:"*":$HOME/.local/bin:"*) ;; *) echo "order: $PATH"; exit 1;; esac'
lt "login shell: a command in \$HOME/.local/bin is found, and the directory is on PATH once" 'hello-lb | grep -q hi-lb && [ "$(echo "$PATH" | tr : "\n" | grep -c "^$HOME/.local/bin$")" = 1 ]'
# The toolbox (docs/toolbox.md): TOOLSET is what the pod asked for (volume mode). Run through berth-session (what berth exec does), in a login shell, and on a pty.
if [ -n "${TOOLSET:-}" ]; then
  has() { case ",$TOOLSET," in *",$1,"*) return 0;; esac; return 1; }
  t "tools: each asked-for tool is on PATH from /opt/berth-tools, and read-only" sh -c '
    for n in $(echo "'"$TOOLSET"'" | tr , " "); do
      b=$(ls /opt/berth-tools/$n/bin | head -1); r=$(command -v "$b") || { echo "$b not found"; exit 1; }
      case $r in /opt/berth-tools/$n/bin/*|$NVM_DIR/current/bin/*) ;; *) echo "$b is $r"; exit 1;; esac
    done
    ! (: > /opt/berth-tools/$(echo "'"$TOOLSET"'" | cut -d, -f1)/x) 2>/dev/null'
  t "tools: only the asked-for tools are there" sh -c 'for d in /opt/berth-tools/*; do n=$(basename $d); case ",'"$TOOLSET"'," in *",$n,"*) ;; *) echo "unexpected $n"; exit 1;; esac; done'
  has git && {
    t "tools: git clone over https works (a CA bundle the image may not have)" sh -c 'rm -rf /tmp/rp && git clone -q --depth 1 https://github.com/Marble-rnd/berth /tmp/rp && git -C /tmp/rp log -1 --format=%h | grep -q .'
    t "tools: git commit" sh -c 'cd /tmp && rm -rf gx && git init -q gx && cd gx && git -c user.name=a -c user.email=a@b commit -q --allow-empty -m x && git log --oneline | grep -q x'
    lt "tools: a login shell finds git" 'command -v git | grep -q /opt/berth-tools/git/bin/git && git --version'
  }
  has curl && t "tools: curl https" sh -c 'curl -sS -o /dev/null -w "%{http_code}" https://example.com | grep -q 200'
  has ssh && t "tools: ssh, ssh-keygen and scp (which finds ssh)" sh -c 'ssh -V 2>&1 | grep -q OpenSSH && ssh-keygen -q -t ed25519 -N "" -f /tmp/k && scp 2>&1 | head -1 | grep -qi usage'
  has rsync && t "tools: rsync between two directories" sh -c 'rm -rf /tmp/rs1 /tmp/rs2 && mkdir -p /tmp/rs1/d && echo x > /tmp/rs1/d/f && rsync -a /tmp/rs1/ /tmp/rs2/ && cat /tmp/rs2/d/f | grep -q x'
  has jq && t "tools: jq" sh -c 'echo "{\"a\":1}" | jq -e ".a == 1" >/dev/null'
  has yq && t "tools: yq" sh -c 'echo "a: 1" | yq -e ".a == 1" >/dev/null'
  has nvm && {
    t "tools: berth exec nvm install (nvm is a function; the launcher runs it)" sh -c 'nvm install --lts >/tmp/nvm.out 2>&1 || { tail -5 /tmp/nvm.out; exit 1; }; nvm --version'
    t "tools: node and npm are found by a later command (not the shell that ran nvm)" sh -c 'node -v | grep -q "^v" && npm -v | grep -q . && node -e "console.log(6*7)" | grep -q 42'
    lt "tools: a login shell finds node after nvm install" 'node -v | grep -q "^v"'
  }
  has bash && t "tools: bash runs a script and starts as a login shell" sh -c 'test "$(bash -c "echo \$((6*7))")" = 42 && bash -lc "echo login-ok" | grep -q login-ok && bash -c "echo \$BASH_VERSION" | grep -q "^5"'
  has zsh && t "tools: zsh loads its modules and functions; no new-user wizard without ~/.zshrc" sh -c '
    h=$(mktemp -d); out=$(HOME=$h zsh -l -i -c "zmodload zsh/datetime && autoload -Uz compinit && echo ZOK" </dev/null 2>&1)
    case $out in *ZOK*) ;; *) echo "$out"; exit 1;; esac
    case $out in *newuser*|*new-user*|*"Z Shell configuration function"*) echo "wizard: $out"; exit 1;; esac'
  # a login zsh gets berth's PATH from /etc/profile.d/zz-berth.sh, straight in the container with an empty environment (berth-session would set PATH itself)
  has zsh && has git && {
    $KX sh -c 'mkdir -p /tmp/zh'
    out=$(timeout 60 $KX env -i HOME=/tmp/zh PATH=/usr/bin:/bin /opt/berth-tools/zsh/bin/zsh -lc 'command -v git' </dev/null 2>&1)
    if printf '%s' "$out" | grep -q /opt/berth-tools/git/bin/git; then printf 'PASS  %s\n' "tools: a login zsh finds the tools (it runs berth's profile snippet)"
    else printf 'FAIL  %s\n        %s\n' "tools: a login zsh finds the tools (it runs berth's profile snippet)" "$(printf '%s' "$out" | tail -3 | tr '\n' '|' | cut -c1-300)"; fails=$((fails+1)); fi
  }
  has micro && t "tools: micro runs" sh -c 'micro -version | grep -q "Version: 2"'
  has nano && t "tools: nano runs and has its syntax files" sh -c 'nano --version | grep -q "GNU nano" && ls /opt/berth-tools/nano/share/nano/*.nanorc | grep -q sh.nanorc'
  has vim && t "tools: vim, vi and view run and find their runtime files" sh -c 'vim --version | grep -q IMproved && vi --version | grep -q IMproved && view --version | grep -q IMproved && vim -es -c "redir! > /tmp/vrt.txt" -c "echo findfile(\"syntax/python.vim\", &rtp)" -c "redir END" -c q && grep -q "/opt/berth-tools/vim/share/vim/.*/syntax/python.vim" /tmp/vrt.txt'
  has htop && t "tools: htop runs and has its terminal descriptions" sh -c 'htop --version | grep -q "htop 3" && ls /opt/berth-tools/htop/share/terminfo/x/xterm-256color >/dev/null'
  has nano && has vim && lt "tools: EDITOR is the first of nano, micro, vim that the lease has (login shells, when the person set none)" 'test "$EDITOR" = nano'
  has uv && t "tools: uv python install, venv and pip install" sh -c 'cd /tmp && rm -rf uvt && mkdir uvt && cd uvt && uv python install 3.12 -q && uv venv -q --python 3.12 v && uv pip install -q --python v/bin/python six && v/bin/python -c "import six"'
  if command -v script >/dev/null 2>&1 && has nvm; then
    out=$(printf 'type nvm | head -1\nnode -v\nexit\n' | timeout 120 script -qec "kubectl --context $CTX -n $NS exec -it $p -c main -- $lsh -l" /dev/null 2>&1 | tr -d '\r')
    if printf '%s' "$out" | grep -qi 'function' && printf '%s' "$out" | grep -Eq 'v[0-9]+\.[0-9]+\.[0-9]+'; then printf 'PASS  %s\n' "tools: an interactive login shell has the nvm function and the installed node"
    else printf 'FAIL  %s\n        %s\n' "tools: an interactive login shell has the nvm function and the installed node" "$(printf '%s' "$out" | tail -5 | tr '\n' '|' | cut -c1-400)"; fails=$((fails+1)); fi
  fi
fi
if [ "$sudo" = 1 ]; then
  t "sudo works when the lease is allowed it (uid 0, can write /etc)" sh -c 'test "$(sudo id -u)" = 0 && sudo sh -c ": >> /etc/hosts"'
else
  t "sudo is refused when the lease is not allowed it" sh -c '! sudo id 2>/dev/null'
fi
exit "$fails"
