#!/usr/bin/env bash
# The overlay exit tests: stock images (debian 13, ubuntu 24.04, alpine 3.22) x both delivery modes (copy, volume), plus sudo on, against a kind cluster
# whose nodes allow user-namespace pods (hack/kind-node). Each pod gets rootless Docker from berth-tools only.
#   overlay/test/run.sh [kind-context]
#   env: TOOLS (berth-tools image, default berth-tools:dev; it must be on the nodes: `kind load docker-image`), NS, WAIT (seconds per pod, 240),
#        TOOLBOX (the berth-toolbox image on the nodes, default berth-toolbox:dev) and TOOL_CASES ("deb13 alp322": the images that also get the tools, volume mode;
#        TOOLSET, default every default tool, is what they ask for), IMAGES (space separated), MODES (copy volume), SUDO_CASES ("deb13:copy alp322:volume"), KEEP=1 (leave the namespace)
cd "$(dirname "$0")"
export CTX=${1:-${CTX:-kind-berth-overlay}} NS=${NS:-berth-overlay-test} TOOLS=${TOOLS:-berth-tools:dev} TOOLBOX=${TOOLBOX:-berth-toolbox:dev}
TOOL_CASES=${TOOL_CASES-"deb13 alp322"}
E=public.ecr.aws/docker/library
IMAGES=${IMAGES:-"deb13=$E/debian:13 ubu24=$E/ubuntu:24.04 alp322=$E/alpine:3.22"}
MODES=${MODES:-"copy volume"}
SUDO_CASES=${SUDO_CASES:-"deb13:copy alp322:volume"}
K="kubectl --context $CTX -n $NS"
kubectl --context "$CTX" get ns "$NS" >/dev/null 2>&1 && { echo "namespace $NS already exists: delete it first" >&2; exit 2; }
kubectl --context "$CTX" create ns "$NS" >/dev/null
[ -n "${KEEP:-}" ] || trap 'kubectl --context "$CTX" delete ns "$NS" --wait=false >/dev/null 2>&1' EXIT
total=0; failed=0
image_of() { for e in $IMAGES; do [ "${e%%=*}" = "$1" ] && echo "${e#*=}"; done; }

run_one() { # name image sudo mode
  local n=$1 img=$2 sudo=$3 mode=$4 t0 tr i ph out rc
  echo "################ $n ($img, mode=$mode, sudo=$sudo)"
  MODE=$mode ./mkpod.sh "$n" "$img" "$sudo" | $K apply -f - >/dev/null || { echo "FAIL  could not create the pod"; failed=$((failed+1)); total=$((total+1)); return; }
  t0=$(date +%s)
  for i in $(seq "${WAIT:-240}"); do ph=$($K get pod "$n" -o jsonpath='{.status.phase}' 2>/dev/null); { [ "$ph" = Running ] || [ "$ph" = Failed ]; } && break; sleep 1; done
  tr=$(date +%s); echo "Running after $((tr-t0))s (phase $ph)"
  for i in $(seq "${WAIT:-240}"); do
    $K exec "$n" -c main -- /opt/berth/libexec/busybox test -e /tmp/berth-ready 2>/dev/null && { echo "READY $(( $(date +%s)-tr ))s after Running"; break; }
    [ "$($K get pod "$n" -o jsonpath='{.status.phase}' 2>/dev/null)" = Failed ] && break
    sleep 1
  done
  if ! $K exec "$n" -c main -- /opt/berth/libexec/busybox test -e /tmp/berth-ready 2>/dev/null; then
    echo "FAIL  the lease never became ready"
    for c in berth-overlay berth-prepare; do echo "--- $c:"; $K logs "$n" -c $c 2>&1 | tail -4; done
    echo "--- main:"; $K logs "$n" -c main 2>&1 | tail -12 | cut -c1-300; $K describe pod "$n" 2>&1 | grep -A8 "^Events" | cut -c1-240
    failed=$((failed+1)); total=$((total+1)); return
  fi
  out=$(./exit-test.sh "$n" "$sudo"); rc=$?
  echo "$out"
  total=$((total+$(printf '%s\n' "$out" | grep -c '^\(PASS\|FAIL\)'))); failed=$((failed+rc))
  $K delete pod "$n" --wait=false >/dev/null 2>&1
}

for mode in $MODES; do for e in $IMAGES; do run_one "${e%%=*}-$mode" "${e#*=}" 0 "$mode"; done; done
for n in $TOOL_CASES; do TOOLSET=${TOOLSET:-git,curl,ssh,rsync,jq,yq,nvm,uv,bash,zsh,micro,nano,vim} run_one "$n-volume-tools" "$(image_of "$n")" 0 volume; done
for c in $SUDO_CASES; do run_one "${c%%:*}-${c##*:}-sudo" "$(image_of "${c%%:*}")" 1 "${c##*:}"; done
echo
echo "$((total-failed)) passed, $failed failed (of $total checks)"
exit "$failed"
