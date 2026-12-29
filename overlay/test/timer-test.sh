#!/usr/bin/env bash
# usage: timer-test.sh IMAGE   -> PASS/FAIL lines. env: CTX, NS, TOOLS (see run.sh), GRACE (6) and IDLE (24) in seconds, WAIT (240).
# When does a lease end? (overlay/scripts/berth-init, docs/overlay.md)
#   - after the last USER session closes (berth exec, a shell, a command, a job): GRACE seconds later;
#   - with no user session ever: IDLE seconds after the lease started, counted from the end of the last SETUP session (berth's own: init steps, copies,
#     staging, the rsync transport: berth-session with BERTH_SESSION_KIND=setup), which keep the lease alive while they run but are not "a shell";
#   - an older berth-session that ignores the kind registers everything as a user session (the old behaviour, no crash).
# One pod per scenario, started together and run in parallel; each scenario waits for its pod to end and reads when from the container's finishedAt.
cd "$(dirname "$0")"
img=${1:?image}
export CTX=${CTX:-kind-berth-overlay} NS=${NS:-berth-overlay-test} TOOLS=${TOOLS:-berth-tools:dev}
G=${GRACE:-6}; I=${IDLE:-24}
K="kubectl --context $CTX -n $NS"
BB=/opt/berth/libexec/busybox
out=$(mktemp -d)
pods="tm-setup tm-user tm-long tm-mixed tm-old"

for n in $pods; do
  GRACE=$G IDLE=$I MODE=volume ./mkpod.sh "$n" "$img" 0 | $K apply -f - >/dev/null || { echo "FAIL  could not create pod $n"; exit 1; }
done
ready() { local n=$1 i; for i in $(seq "${WAIT:-240}"); do $K exec "$n" -c main -- $BB test -e /tmp/berth-ready 2>/dev/null && return 0; sleep 1; done; return 1; }
# each scenario waits for its own pod and starts at once: a pod's idle clock runs from the moment it is ready, so waiting for the slowest pod first could spend it

# a session in pod $1 of kind $2 (user|setup) running the rest of the arguments; exactly how berth runs them (the client's AsSetup wraps with sh and the variable)
sess() { local n=$1 kind=$2; shift 2
  if [ "$kind" = setup ]; then $K exec "$n" -c main -- $BB sh -c 'BERTH_SESSION_KIND=setup exec "$@"' _ $BB sh /opt/berth/bin/berth-session "$@"
  else $K exec "$n" -c main -- $BB sh /opt/berth/bin/berth-session "$@"; fi; }
phase() { $K get pod "$1" -o jsonpath='{.status.phase}' 2>/dev/null; }
# waits for the pod to end; echoes the seconds between $2 (an epoch) and the container's finish time; "never" after $3 seconds
ends_after() { local n=$1 t0=$2 max=${3:-120} i fin
  for i in $(seq "$max"); do [ "$(phase "$n")" = Running ] || break; sleep 1; done
  [ "$(phase "$n")" = Running ] && { echo never; return; }
  fin=$($K get pod "$n" -o jsonpath='{.status.containerStatuses[?(@.name=="main")].state.terminated.finishedAt}' 2>/dev/null)
  echo $(( $(date -d "$fin" +%s) - t0 )); }
inrange() { [ "$1" != never ] && [ "$1" -ge "$2" ] && [ "$1" -le "$3" ]; }
report() { # file label ok detail
  if [ "$3" = 1 ]; then printf 'PASS  %s\n' "$2" >> "$1"; else printf 'FAIL  %s\n        %s\n' "$2" "$4" >> "$1"; fi; }

# (a) setup only: alive well past GRACE, ends about IDLE after the setup ended (before the fix: GRACE after it)
( f=$out/a; ready tm-setup || { report "$f" "pod tm-setup became ready" 0 "never"; exit; }; sess tm-setup setup sleep 3 >/dev/null 2>&1; t0=$(date +%s)
  sleep $((G+8)); ph=$(phase tm-setup)
  report "$f" "a setup session that ended is not a shell: the lease is alive ${G}s+8 after it (grace is ${G}s)" "$([ "$ph" = Running ] && echo 1 || echo 0)" "phase $ph"
  e=$(ends_after tm-setup "$t0"); report "$f" "...and it ends about IDLE (${I}s) after the setup ended" "$(inrange "$e" $((I-4)) $((I+6)) && echo 1 || echo 0)" "ended after $e s, want $((I-4))..$((I+6))" ) &

# (b) a user session: ends GRACE after it closes
( f=$out/b; ready tm-user || { report "$f" "pod tm-user became ready" 0 "never"; exit; }; sess tm-user user sleep 2 >/dev/null 2>&1; t0=$(date +%s)
  e=$(ends_after tm-user "$t0" 60); report "$f" "a user session that closed: the lease ends about GRACE (${G}s) later" "$(inrange "$e" $((G-4)) $((G+6)) && echo 1 || echo 0)" "ended after $e s, want $((G-4))..$((G+6))" ) &

# (c) a setup session longer than IDLE keeps the lease alive; IDLE is counted from its end
( f=$out/c; ready tm-long || { report "$f" "pod tm-long became ready" 0 "never"; exit; }; sess tm-long setup sleep $((I+16)) >/dev/null 2>&1 & p=$!
  sleep $((I+8)); ph=$(phase tm-long)
  report "$f" "a setup session running longer than IDLE (${I}s) keeps the lease alive" "$([ "$ph" = Running ] && echo 1 || echo 0)" "phase $ph after $((I+8))s"
  wait $p; t0=$(date +%s); e=$(ends_after tm-long "$t0"); report "$f" "...and the idle time counts from its end (about ${I}s later)" "$(inrange "$e" $((I-4)) $((I+6)) && echo 1 || echo 0)" "ended after $e s, want $((I-4))..$((I+6))" ) &

# (d) a setup session during a user session changes nothing: the grace starts when the user session ends
( f=$out/d; ready tm-mixed || { report "$f" "pod tm-mixed became ready" 0 "never"; exit; }; sess tm-mixed user sleep 14 >/dev/null 2>&1 & p=$!
  sleep 3; sess tm-mixed setup sleep 2 >/dev/null 2>&1
  sleep 6; ph=$(phase tm-mixed)
  report "$f" "a user session open longer than GRACE keeps the lease (a setup session alongside it)" "$([ "$ph" = Running ] && echo 1 || echo 0)" "phase $ph"
  wait $p; t0=$(date +%s); e=$(ends_after tm-mixed "$t0" 60); report "$f" "...and the lease ends about GRACE (${G}s) after the user session closed" "$(inrange "$e" $((G-4)) $((G+6)) && echo 1 || echo 0)" "ended after $e s, want $((G-4))..$((G+6))" ) &

# (e) an older berth-session ignores the kind: no crash, the command runs, and everything counts as before (a user session: GRACE after it)
( f=$out/e; ready tm-old || { report "$f" "pod tm-old became ready" 0 "never"; exit; }; $K exec -i tm-old -c main -- $BB sh -c 'cat > /tmp/old-session' < ./berth-session.pre-fix
  o=$($K exec tm-old -c main -- $BB sh -c 'BERTH_SESSION_KIND=setup exec "$@"' _ $BB sh /tmp/old-session sh -c 'echo old-ran; sleep 2' 2>&1); rc=$?; t0=$(date +%s)
  report "$f" "an older berth-session given the kind still runs the command (no crash)" "$([ $rc -eq 0 ] && [ "$o" = old-ran ] && echo 1 || echo 0)" "rc=$rc out=$o"
  e=$(ends_after tm-old "$t0" 60); report "$f" "...and behaves as before: the lease ends about GRACE (${G}s) after it" "$(inrange "$e" $((G-4)) $((G+6)) && echo 1 || echo 0)" "ended after $e s, want $((G-4))..$((G+6))" ) &

wait
for k in a b c d e; do [ -e "$out/$k" ] || { printf 'FAIL  scenario %s produced no result\n' "$k"; fails=$((fails+1)); continue; }; cat "$out/$k"; done | tee "$out/all"
fails=$(grep -c '^FAIL' "$out/all")
for n in $pods; do $K delete pod "$n" --wait=false >/dev/null 2>&1; done
exit "$fails"
