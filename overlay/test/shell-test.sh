#!/usr/bin/env bash
# usage: shell-test.sh POD PASSWD_RE ZERO_RE [NOTE_RE]   -> PASS/FAIL lines. env: CTX, NS, TOOLSET (the tools the pod mounts)
# The login shell: berth-prepare writes it into the lease user's passwd entry, and berth-session with no command opens exactly that shell, on a pty, as a
# login shell (docs/overlay.md). PASSWD_RE matches the entry's shell field; ZERO_RE matches the base name of $0 in the shell that opened;
# NOTE_RE, when given, must appear in the session (the note berth-prepare leaves when the shell asked for does not exist).
p=$1; pw=$2; zero=$3; note=${4:-}
CTX=${CTX:-kind-berth-overlay}; NS=${NS:-berth-overlay-test}
K="kubectl --context $CTX -n $NS"
fails=0
ok() { printf 'PASS  %s\n' "$1"; }
bad() { printf 'FAIL  %s\n        %s\n' "$1" "$2"; fails=$((fails+1)); }
got=$($K exec "$p" -c main -- /opt/berth/libexec/busybox awk -F: '$3==1001{print $7; exit}' /etc/passwd 2>&1)
if printf '%s' "$got" | grep -Eq "$pw"; then ok "passwd shell of the lease user is $got"; else bad "passwd shell matches $pw" "got: $got"; fi
if ! command -v script >/dev/null 2>&1; then echo "SKIP  no script(1): the pty checks need it"; exit "$fails"; fi
cmds='echo ZERO=${0##*/}\ncommand -v git | sed s/^/GITP=/\necho EDITOR=${EDITOR:-none}\nexit\n'
out=$(printf "$cmds" | timeout 120 script -qec "$K exec -it $p -c main -- /opt/berth/libexec/busybox sh /opt/berth/bin/berth-session" /dev/null 2>&1 | tr -d '\r')
z=$(printf '%s' "$out" | grep -o 'ZERO=[^ $]*' | tail -1 | cut -d= -f2)
if printf '%s' "$z" | grep -Eq "$zero"; then ok "berth-session with no command opens a login shell ($z)"; else bad "the session's shell \$0 matches $zero" "got '$z' in: $(printf '%s' "$out" | tail -5 | tr '\n' '|' | cut -c1-300)"; fi
case ",${TOOLSET:-}," in
  *,git,*)
    g=$(printf '%s' "$out" | grep -o 'GITP=[^ ]*' | tail -1 | cut -d= -f2)
    if [ "$g" = /opt/berth-tools/git/bin/git ]; then ok "the tools are on PATH in that shell"; else bad "git is on PATH in the session's shell" "got '$g'"; fi;;
esac
if [ -n "$note" ]; then
  if printf '%s' "$out" | grep -Eq "$note"; then ok "the session says the shell asked for was not available"; else bad "the note matches $note" "$(printf '%s' "$out" | tail -6 | tr '\n' '|' | cut -c1-400)"; fi
else
  if printf '%s' "$out" | grep -q "you asked for is not in this lease"; then bad "no note when nothing was asked or it exists" "$(printf '%s' "$out" | grep "you asked for" | head -1)"; else ok "no fallback note when the shell exists"; fi
fi
exit "$fails"
