#!/usr/bin/env bash
# Installs charts/berth on a kind cluster and checks what it promises: a restricted user can run leases, and cannot bypass the policy.
#   hack/test-chart.sh [kube-context]        needs: helm, kubectl, yq, bin/berth (make build), the lease image loaded into the cluster
#   env: BERTH_IMAGE (default spike/dev-runner:2), KEEP=1 to leave the release installed,
#        SKIP_LEASES=1 to skip the checks that start a real lease (CI has no lease image); RBAC, admission and the provisioner are still checked
set -uo pipefail
cd "$(dirname "$0")/.."
CTX=${1:-${BERTH_CONTEXT:-kind-berth}}
IMAGE=${BERTH_IMAGE:-spike/dev-runner:2}
REL=berth-chart-test
TMP=$(mktemp -d); trap 'rm -rf "$TMP"; [ -n "${KEEP:-}" ] || helm --kube-context "$CTX" uninstall "$REL" -n default >/dev/null 2>&1' EXIT
fails=0
LEASES=1; [ -n "${SKIP_LEASES:-}" ] && LEASES=0

kubectl --context "$CTX" get ns berth-system >/dev/null 2>&1 && { echo "berth-system already exists (hand-made policy?). Delete it first: the chart must own it." >&2; exit 2; }
helm --kube-context "$CTX" install "$REL" charts/berth -n default -f charts/berth/ci/test-values.yaml --set policy.defaults.image="$IMAGE" >/dev/null || exit 1
# the pull secret: a real cluster gets it from External Secrets; the test values make a plain Secret (pullSecret.secret) with token-1
pullcfg() { printf '{"auths":{"ghcr.io":{"username":"berth","password":"%s"}}}' "$1"; }
# policies take effect a moment after they are created: wait until the API server has observed every one, then a little more
for p in $(kubectl --context "$CTX" get validatingadmissionpolicy -l "app.kubernetes.io/instance=$REL" -o name); do
  for i in $(seq 30); do [ "$(kubectl --context "$CTX" get "$p" -o jsonpath='{.status.observedGeneration}' 2>/dev/null)" ] && break; sleep 1; done
done
sleep 5
tc=$(kubectl --context "$CTX" get validatingadmissionpolicy berth-pods -o jsonpath='{.status.typeChecking}')
[ "$tc" = "{}" ] || [ -z "$tc" ] || { echo "FAIL  the admission policy does not type-check: $tc"; fails=$((fails+1)); }

kubectl --context "$CTX" -n default rollout status deploy/berth-provisioner --timeout=90s >/dev/null 2>&1 || { echo "FAIL  the provisioner did not start (is berth/berth:dev loaded? make chart-test does it)"; fails=$((fails+1)); }

# ann is a user the chart bound to berth-ann; the kubeconfig makes the API see every request as ann
kubectl --context "$CTX" config view --raw --minify --flatten > "$TMP/kc-ann.yaml"
yq -i '.users[0].user.as = "ann@example.com"' "$TMP/kc-ann.yaml"
ANN=(--kubeconfig="$TMP/kc-ann.yaml")
BOT=(--context "$CTX" --as=system:serviceaccount:ci:berth)

check() { # label want(ok|deny) ; reads a command's exit code from $?
  local label=$1 want=$2 rc=$3 got=ok; [ "$rc" -ne 0 ] && got=deny
  if [ "$got" = "$want" ]; then printf 'PASS  %s\n' "$label"; else printf 'FAIL  %s (want %s, got %s)\n' "$label" "$want" "$got"; fails=$((fails+1)); fi
}
pod() { # tier ns [extra spec] [image] [cpu] [mem] [deadline] [hostUsers] [container securityContext]
  local tier=$1 ns=$2 extra=${3:-} image=${4:-$IMAGE} cpu=${5:-1} mem=${6:-1Gi} dl=${7:-600} hu=${8:-false} sc=${9:-}
  cat <<Y
apiVersion: v1
kind: Pod
metadata: {name: bypass, namespace: $ns, labels: {berth/tier: "$tier", berth/lease: bypass, berth/owner: x}}
spec:
  hostUsers: $hu
  activeDeadlineSeconds: $dl
  containers:
  - name: main
    image: $image
    command: [sleep, "10"]
    resources: {limits: {cpu: "$cpu", memory: $mem}}
$sc
$extra
Y
}
# true only when the request was refused by an admission policy, not by RBAC or a conflict such as AlreadyExists. `create` reaches admission directly; `apply` would first need a GET the caller may not have.
policy_denies() { local out; out=$(kubectl "$@" create --dry-run=server -f - 2>&1); [ $? -ne 0 ] && grep -q 'ValidatingAdmissionPolicy' <<<"$out"; }
admit() { kubectl "$@" apply --dry-run=server -f - >/dev/null 2>&1; } # server-side dry run: admission runs, nothing is created

echo "== the chart refuses unsafe combinations"
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set admission.enabled=false >/dev/null 2>&1; check "self-service without admission does not render" deny $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set 'admission.validationActions={Warn}' >/dev/null 2>&1; check "self-service with admission only warning does not render" deny $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml >/dev/null 2>&1; check "self-service with enforced admission renders" ok $?
TUN=/var/lib/berth-dev/net/tun
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set tunDevice.enabled=true -s templates/policy.yaml 2>/dev/null | grep -q "tun_path: $TUN"; check "tunDevice alone sets the policy's tun_path" ok $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set tunDevice.enabled=true --set policy.tun_path=$TUN >/dev/null 2>&1; check "tunDevice with the same tun_path renders" ok $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set tunDevice.enabled=true --set policy.tun_path=/run/x/net/tun >/dev/null 2>&1; check "tunDevice with a different tun_path does not render" deny $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set tunDevice.enabled=true -s templates/admission.yaml 2>/dev/null | grep -q "'/dev/net/tun','$TUN'"; check "admission allows exactly the derived tun path as a hostPath" ok $?
helm template x charts/berth -f charts/berth/ci/test-values.yaml --set policy.tun_path=/var/lib/berth-dev/net/tun -s templates/admission.yaml | grep -q "'/dev/net/tun','/var/lib/berth-dev/net/tun'"; check "admission allows exactly the policy's tun path as a hostPath" ok $?
echo

echo "== a restricted user (RBAC, class, limits; a lease too unless SKIP_LEASES)"
export KUBECONFIG="$TMP/kc-ann.yaml" BERTH_USER=ann BERTH_IMAGE="$IMAGE" BERTH_CONTEXT=$(yq '.current-context' "$TMP/kc-ann.yaml")
if [ $LEASES = 1 ]; then
  timeout 180 bin/berth up tiny t1 --no-aws >/dev/null 2>&1; check "berth up as ann (RBAC, quota left alone, admission)" ok $?
  bin/berth exec t1 -- true >/dev/null 2>&1; check "berth exec as ann" ok $?
fi
out=$(bin/berth limits 2>&1); grep -q 'class human' <<<"$out"; check "berth limits reads class and policy" ok $?
if [ $LEASES = 1 ]; then bin/berth down t1 >/dev/null 2>&1; check "berth down" ok $?; fi
unset KUBECONFIG BERTH_USER BERTH_CONTEXT

echo "== bypassing the client"
pod tiny berth-ann                                                       | admit "${ANN[@]}"; check "valid lease pod (control)" ok ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 1Gi 600 true                            | admit "${ANN[@]}"; check "hostUsers: true" deny ${PIPESTATUS[1]}
pod tiny berth-ann "  hostNetwork: true"                                 | admit "${ANN[@]}"; check "hostNetwork" deny ${PIPESTATUS[1]}
pod tiny berth-ann "  hostPID: true"                                     | admit "${ANN[@]}"; check "hostPID" deny ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 1Gi 600 false "    securityContext: {privileged: true}" | admit "${ANN[@]}"; check "privileged container" deny ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 1Gi 600 false "    securityContext: {capabilities: {add: [SYS_ADMIN]}}" | admit "${ANN[@]}"; check "added capability" deny ${PIPESTATUS[1]}
pod tiny berth-ann "  volumes: [{name: h, hostPath: {path: /etc}}]"      | admit "${ANN[@]}"; check "hostPath /etc" deny ${PIPESTATUS[1]}
pod tiny berth-ann "  volumes: [{name: t, hostPath: {path: /dev/net/tun, type: CharDevice}}]" | admit "${ANN[@]}"; check "hostPath /dev/net/tun" ok ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 4 1Gi                                    | admit "${ANN[@]}"; check "tiny label with 4 CPU" deny ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 8Gi                                    | admit "${ANN[@]}"; check "tiny label with 8Gi" deny ${PIPESTATUS[1]}
pod huge berth-ann                                                       | admit "${ANN[@]}"; check "unknown tier label" deny ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 1Gi 43320                              | admit "${ANN[@]}"; check "deadline above max_ttl+60s" deny ${PIPESTATUS[1]}
pod tiny berth-ann "" "$IMAGE" 1 1Gi 43260                              | admit "${ANN[@]}"; check "deadline at max_ttl+60s" ok ${PIPESTATUS[1]}
pod tiny berth-ann "" busybox                                            | admit "${ANN[@]}"; check "image outside the allowed prefixes" deny ${PIPESTATUS[1]}
pod tiny berth-ann | sed '/activeDeadlineSeconds/d'                     | admit "${ANN[@]}"; check "no activeDeadlineSeconds" deny ${PIPESTATUS[2]}
pod tiny berth-ann | sed 's/hostUsers: false//'                         | admit "${ANN[@]}"; check "hostUsers unset" deny ${PIPESTATUS[2]}
pod tiny berth-bot                                                       | admit "${BOT[@]}"; check "agent class, tiny tier" deny ${PIPESTATUS[1]}
pod 4cores berth-bot "" "$IMAGE" 3 6Gi 600                              | admit "${BOT[@]}"; check "agent class, 4cores" ok ${PIPESTATUS[1]}
pod 4cores berth-bot "" "$IMAGE" 3 6Gi 7400                             | admit "${BOT[@]}"; check "agent deadline above its max_ttl" deny ${PIPESTATUS[1]}

echo "== RBAC: what a person cannot change"
kubectl "${ANN[@]}" -n berth-ann patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"99"}}}' >/dev/null 2>&1; check "raise own quota" deny $?
kubectl "${ANN[@]}" label ns berth-ann berth/class=agent --overwrite >/dev/null 2>&1; check "change own class label" deny $?
kubectl "${ANN[@]}" -n berth-ann delete resourcequota berth-limits --dry-run=server >/dev/null 2>&1; check "delete own quota" deny $?
kubectl "${ANN[@]}" create ns berth-evil --dry-run=server >/dev/null 2>&1; check "create a namespace" deny $?
kubectl "${ANN[@]}" -n berth-bot get pods >/dev/null 2>&1; check "read another principal's namespace" deny $?
kubectl "${ANN[@]}" -n berth-system patch cm berth-policy --type merge -p '{"data":{"x":"y"}}' >/dev/null 2>&1; check "edit the policy" deny $?

echo "== a tier is bound to its image and to where it runs"
# a refusal counts only when this rule fired (its message), not any other
tier_denied() { # message-fragment ; reads a pod from stdin
  local out; out=$(kubectl "${ANN[@]}" create --dry-run=server -f - 2>&1); [ $? -ne 0 ] && grep -q "$1" <<<"$out"
}
PIN_SEL='  nodeSelector: {berth/lease-node: "true"}'
PIN_TOL='  tolerations: [{key: berth/lease, operator: Equal, value: "true", effect: NoSchedule}]'
BUSY=docker.io/library/busybox:1.36; ALP=docker.io/library/alpine:3.20
pod pinned berth-ann "$PIN_SEL
$PIN_TOL" "$BUSY"                                  | admit "${ANN[@]}"; check "tier pinned: its image, selector and toleration are admitted" ok ${PIPESTATUS[1]}
pod pinned berth-ann "$PIN_SEL
$PIN_TOL" "$ALP"   | tier_denied "tier pinned runs the image"; check "tier pinned: another tier's image is refused" ok $?
pod pinned berth-ann "$PIN_TOL" "$BUSY"             | tier_denied "needs that nodeSelector"; check "tier pinned: no node selector is refused" ok $?
pod pinned berth-ann "$PIN_SEL" "$BUSY"             | tier_denied "needs its toleration"; check "tier pinned: no toleration is refused" ok $?
pod pinned berth-ann "$PIN_SEL
  tolerations: [{key: berth/lease, operator: Equal, value: \"true\", effect: NoSchedule}, {key: dedicated, operator: Exists}]" "$BUSY" | tier_denied "beyond its own"; check "tier pinned: an extra toleration is refused" ok $?
pod pinned berth-ann "$PIN_SEL
$PIN_TOL
  nodeName: some-node" "$BUSY"                       | tier_denied "may not name its node"; check "a lease that names its node is refused" ok $?
pod tiny berth-ann '  tolerations: [{operator: Exists}]' | tier_denied "beyond its own"; check "tier tiny: tolerating everything is refused" ok $?
pod tiny berth-ann                                     | admit "${ANN[@]}"; check "tier tiny: a plain lease is still admitted" ok ${PIPESTATUS[1]}

echo "== self-service: a person creates their own namespace"
mkkc() { # user groups... -> kubeconfig path; the API sees every request as that user in those groups
  local f="$TMP/kc-$1.yaml" u=$1; shift
  kubectl --context "$CTX" config view --raw --minify --flatten > "$f"
  yq -i ".users[0].user.as = \"$u\" | .users[0].user.\"as-groups\" = [$(printf '"%s",' "$@" | sed 's/,$//')]" "$f"
  echo "$f"
}
JANE=$(mkkc jane@example.com berth-users); CAROL=$(mkkc carol@example.com berth-users ci-bots); DAVE=$(mkkc dave@example.com berth-users ci-bots contractors)
as() { local kc=$1; shift; KUBECONFIG=$kc BERTH_IMAGE="$IMAGE" BERTH_CONTEXT=$(yq '.current-context' "$kc") "$@"; }
ADM=(--context "$CTX")
nsyaml() { cat <<Y
apiVersion: v1
kind: Namespace
metadata: {name: $1, labels: {$2}, annotations: {$3}}
Y
}

# the first command creates her namespace and waits for the provisioner; `limits` needs no lease image, `up` also starts one
if [ $LEASES = 1 ]; then
  # no BERTH_IMAGE: the lease runs the image the policy names
  timeout 180 env -u BERTH_IMAGE KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth up tiny j1 --no-aws >/dev/null 2>&1; check "first berth up creates the namespace, gets bound, runs a lease from the policy's image" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j1 -o jsonpath='{.items[0].spec.imagePullSecrets[0].name}')" = berth-pull ]; check "the lease pod pulls with the policy's pull secret" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j1 -o jsonpath='{.items[0].spec.containers[0].image}')" = "$IMAGE" ]; check "the lease pod runs the policy's image" ok $?
else
  timeout 120 env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth limits >/dev/null 2>&1; check "first berth command creates the namespace and gets bound" ok $?
fi
[ "$(kubectl "${ADM[@]}" get ns berth-jane -o jsonpath='{.metadata.annotations.berth/subject}')" = "jane@example.com" ]; check "namespace berth-jane carries her subject" ok $?
env -u BERTH_IMAGE KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth limits 2>&1 | grep -q "$IMAGE"; check "berth limits shows the image from the policy" ok $?
kubectl "${ADM[@]}" -n berth-jane get rolebinding berth-user -o jsonpath='{.subjects[*].name}' | grep -qx 'jane@example.com'; check "the provisioner bound only jane" ok $?
if [ $LEASES = 1 ]; then
  env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth exec j1 -- true >/dev/null 2>&1; check "jane can exec in her lease" ok $?
  env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth down j1 >/dev/null 2>&1
fi
kubectl --kubeconfig="$JANE" -n berth-jane auth can-i create pods/exec >/dev/null 2>&1; check "jane may exec in her own namespace (RBAC)" ok $?
kubectl --kubeconfig="$CAROL" -n berth-jane get pods >/dev/null 2>&1; check "another self-service user cannot read jane's namespace" deny $?
nsyaml berth-bob 'berth/owner: bob' 'berth/subject: jane@example.com' | policy_denies --kubeconfig="$JANE"; check "refused by admission: create another person's namespace" ok ${PIPESTATUS[1]}
nsyaml berth-jane2 'berth/owner: jane2' 'berth/subject: jane@example.com' | policy_denies --kubeconfig="$JANE"; check "refused by admission: create a namespace with the wrong name" ok ${PIPESTATUS[1]}
nsyaml evil '' '' | policy_denies --kubeconfig="$JANE"; check "refused by admission: create a namespace outside berth-*" ok ${PIPESTATUS[1]}
nsyaml berth-mallory 'berth/owner: mallory' 'berth/subject: mallory@example.com' | policy_denies --kubeconfig="$JANE"; check "refused by admission: create a namespace for someone else's subject" ok ${PIPESTATUS[1]}
nsyaml berth-jane 'berth/owner: jane, berth/class: agent' 'berth/subject: jane@example.com' | policy_denies --kubeconfig="$JANE"; check "refused by admission: claim a class on her namespace" ok ${PIPESTATUS[1]}
nsyaml berth-jane 'berth/owner: jane, pod-security.kubernetes.io/enforce: privileged' 'berth/subject: jane@example.com' | policy_denies --kubeconfig="$JANE"; check "refused by admission: set a Pod Security label on her namespace" ok ${PIPESTATUS[1]}
nsyaml berth-jane 'berth/owner: jane' 'berth/subject: jane@example.com, scheduler.alpha.kubernetes.io/node-selector: "x=y"' | policy_denies --kubeconfig="$JANE"; check "refused by admission: set another annotation on her namespace" ok ${PIPESTATUS[1]}
env KUBECONFIG=$JANE BERTH_USER=bob BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth up tiny x --no-aws >/dev/null 2>&1; check "BERTH_USER=bob does not let jane into berth-bob" deny $?
kubectl --kubeconfig="$JANE" -n berth-jane patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"99"}}}' >/dev/null 2>&1; check "raise her quota above her class" deny $?
kubectl --kubeconfig="$JANE" -n berth-jane patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"2"}}}' --dry-run=server >/dev/null 2>&1; check "lower her quota" ok $?
kubectl --kubeconfig="$JANE" -n berth-jane patch resourcequota berth-limits --type merge -p '{"spec":{"scopes":["BestEffort"]}}' --dry-run=server >/dev/null 2>&1; check "scope her quota so it limits less" deny $?
kubectl --kubeconfig="$JANE" -n berth-jane delete resourcequota berth-limits --dry-run=server >/dev/null 2>&1; check "delete her quota" deny $?

echo "== private registry: the pull secret reaches every berth namespace"
pulled() { # the token in a berth namespace's copy; empty when there is no copy
  local raw; raw=$(kubectl "${ADM[@]}" -n "$1" get secret berth-pull -o jsonpath='{.data.\.dockerconfigjson}' 2>/dev/null) && [ -n "$raw" ] || return 0
  base64 -d <<<"$raw" | yq -p=json '.auths["ghcr.io"].password' 2>/dev/null
}
waitfor() { local i; for i in $(seq 40); do eval "$1" && return 0; sleep 1; done; return 1; } # a command that succeeds when the wait is over
waitfor '[ "$(pulled berth-ann)" = token-1 ]'; check "copied into a namespace the chart made (berth-ann)" ok $?
waitfor '[ "$(pulled berth-jane)" = token-1 ]'; check "copied into a self-service namespace (berth-jane)" ok $?
kubectl "${ADM[@]}" -n berth-system patch secret berth-pull --type merge -p "{\"data\":{\".dockerconfigjson\":\"$(pullcfg token-2 | base64 -w0)\"}}" >/dev/null
waitfor '[ "$(pulled berth-ann)" = token-2 ] && [ "$(pulled berth-jane)" = token-2 ]'; check "a rotated credential reaches the namespaces" ok $?
kubectl "${ADM[@]}" auth can-i get secrets -n kube-system --as=system:serviceaccount:default:berth-provisioner >/dev/null 2>&1; check "the provisioner cannot read secrets in other namespaces" deny $?
kubectl "${ADM[@]}" auth can-i update secrets -n kube-system --as=system:serviceaccount:default:berth-provisioner >/dev/null 2>&1; check "the provisioner cannot write secrets in other namespaces" deny $?
kubectl "${ADM[@]}" auth can-i update secret/berth-pull -n berth-ann --as=system:serviceaccount:default:berth-provisioner >/dev/null 2>&1; check "the provisioner can update the pull secret in a berth namespace" ok $?
kubectl "${ADM[@]}" auth can-i update secret/other -n berth-ann --as=system:serviceaccount:default:berth-provisioner >/dev/null 2>&1; check "the provisioner cannot update another secret there (RBAC, by name)" deny $?

echo "== the provisioner can only do its own job (admission, whatever its RBAC allows)"
PROV=(--context "$CTX" --as=system:serviceaccount:default:berth-provisioner)
rbyaml() { cat <<Y
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: $1, namespace: $2}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: $3}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: x@example.com}]
Y
}
secyaml() { cat <<Y
apiVersion: v1
kind: Secret
metadata: {name: $1, namespace: $2}
type: $3
data: {.dockerconfigjson: e30=}
Y
}
rbyaml probe berth-ann berth-user | admit "${PROV[@]}"; check "control: it may bind berth-user in a berth namespace" ok ${PIPESTATUS[1]}
secyaml berth-pull berth-ann kubernetes.io/dockerconfigjson | kubectl "${PROV[@]}" replace --dry-run=server -f - >/dev/null 2>&1; check "control: it may update the pull secret in a berth namespace" ok ${PIPESTATUS[1]}
rbyaml probe kube-system berth-user | policy_denies "${PROV[@]}"; check "refused by admission: bind berth-user outside berth namespaces" ok ${PIPESTATUS[1]}
rbyaml probe berth-system berth-user | policy_denies "${PROV[@]}"; check "refused by admission: bind in berth-system" ok ${PIPESTATUS[1]}
rbyaml probe berth-ann berth-pull-sync | admit "${PROV[@]}"; check "control: it may bind berth-pull-sync in a berth namespace" ok ${PIPESTATUS[1]}
rbyaml probe kube-system berth-pull-sync | policy_denies "${PROV[@]}"; check "refused by admission: bind berth-pull-sync outside berth namespaces" ok ${PIPESTATUS[1]}
rbyaml probe berth-ann cluster-admin | admit "${PROV[@]}"; check "it cannot bind cluster-admin (RBAC or admission)" deny ${PIPESTATUS[1]}
secyaml other berth-ann kubernetes.io/dockerconfigjson | policy_denies "${PROV[@]}"; check "refused by admission: write a secret with another name" ok ${PIPESTATUS[1]}
secyaml berth-pull berth-ann Opaque | policy_denies "${PROV[@]}"; check "refused by admission: write the pull secret with another type" ok ${PIPESTATUS[1]}
secyaml berth-pull kube-system kubernetes.io/dockerconfigjson | kubectl "${PROV[@]}" create --dry-run=server -f - >/dev/null 2>&1; check "write the pull secret outside berth namespaces (RBAC or admission)" deny ${PIPESTATUS[1]}

echo "== class from groups"
env KUBECONFIG=$CAROL BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth limits 2>&1 | grep -q 'class agent'; check "carol (group ci-bots) is class agent" ok $?
out=$(env KUBECONFIG=$CAROL BERTH_IMAGE="$IMAGE" BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth up tiny c1 --no-aws 2>&1); grep -q 'not allowed for class' <<<"$out"; check "berth up: agents are refused tiny" ok $?
pod tiny berth-carol | admit --kubeconfig="$CAROL"; check "admission: carol's tiny pod is refused (class agent)" deny ${PIPESTATUS[1]}
pod 4cores berth-carol "" "$IMAGE" 3 6Gi 600 | admit --kubeconfig="$CAROL"; check "admission: carol's 4cores pod is allowed" ok ${PIPESTATUS[1]}
kubectl --kubeconfig="$CAROL" -n berth-carol patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"11"}}}' >/dev/null 2>&1; check "agent quota above its class (pods 10)" deny $?
kubectl --kubeconfig="$CAROL" -n berth-carol patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"10"}}}' --dry-run=server >/dev/null 2>&1; check "agent quota at its class limit" ok $?
out=$(env KUBECONFIG=$DAVE BERTH_CONTEXT=$(yq '.current-context' "$DAVE") bin/berth limits 2>&1); grep -q 'match several classes' <<<"$out"; check "dave (two classes) gets an error, not a guess" ok $?
sleep 1; kubectl "${ADM[@]}" delete ns berth-jane --wait=false >/dev/null 2>&1
for i in $(seq 30); do kubectl "${ADM[@]}" get clusterrole berth-namespace-jane >/dev/null 2>&1 || break; sleep 1; done
kubectl "${ADM[@]}" get clusterrole berth-namespace-jane >/dev/null 2>&1; check "deleting the namespace collects its cluster-scoped role" deny $?

echo "== the overlay: admission holds a lease to exactly the overlay shape"
OVIMG=ghcr.io/marble-rnd/berth-tools:test
helm --kube-context "$CTX" upgrade "$REL" charts/berth -n default --reuse-values --set overlay.enabled=true --set overlay.image="$OVIMG" --set policy.classes.human.sudo=allow >/dev/null; check "the chart upgrades to overlay mode" ok $?
for p in $(kubectl --context "$CTX" get validatingadmissionpolicy -l "app.kubernetes.io/instance=$REL" -o name); do
  for i in $(seq 30); do [ "$(kubectl --context "$CTX" get "$p" -o jsonpath='{.status.observedGeneration}' 2>/dev/null)" ] && break; sleep 1; done
done
sleep 8
kubectl "${ADM[@]}" -n berth-system get cm berth-policy -o jsonpath='{.data.policy\.yaml}' | grep -q "image: $OVIMG"; check "the policy the client reads names the overlay image" ok $?
ONOSTD='[/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-init]'
opod() { # tier ns sudo(0|1) [overlay-image] [main command] [extra init container (yaml lines)] [extra volume (yaml line)] [sudo annotation 0|1]
  local tier=$1 ns=$2 sudo=$3 oimg=${4:-$OVIMG} main=${5:-$ONOSTD} extrainit=${6:-} extravol=${7:-} anno=${8:-$3}
  local cpu=1 mem=1Gi; [ "$tier" = 4cores ] && { cpu=3; mem=4Gi; }
  local an=""; [ "$anno" = 1 ] && an=', annotations: {berth/sudo: "true"}'
  cat <<Y
apiVersion: v1
kind: Pod
metadata: {name: bypass, namespace: $ns, labels: {berth/tier: "$tier", berth/lease: bypass, berth/owner: x}$an}
spec:
  hostUsers: false
  activeDeadlineSeconds: 600
  initContainers:
  - name: berth-overlay
    image: $oimg
    command: [/bundle/libexec/busybox, sh, /bundle/libexec/berth-overlay]
    env: [{name: BERTH_SUDO, value: "$sudo"}, {name: BERTH_MODE, value: volume}]
    resources: {limits: {cpu: "1", memory: 256Mi}}
  - name: berth-prepare
    image: $IMAGE
    command: [/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-prepare]
    resources: {limits: {cpu: 500m, memory: 128Mi}}
$extrainit
  containers:
  - name: main
    image: $IMAGE
    command: $main
    resources: {limits: {cpu: "$cpu", memory: $mem}}
  volumes:
  - {name: tools, image: {reference: $OVIMG, pullPolicy: IfNotPresent}}
$extravol
Y
}
opod tiny berth-ann 0 | admit "${ANN[@]}"; check "overlay: the pod the client builds is admitted (sudo off)" ok ${PIPESTATUS[1]}
opod tiny berth-ann 1 | admit "${ANN[@]}"; check "overlay: a class that allows sudo may ask for it" ok ${PIPESTATUS[1]}
opod 4cores berth-carol 0 | admit --kubeconfig="$CAROL"; check "overlay: an agent's pod without sudo is admitted" ok ${PIPESTATUS[1]}
opod 4cores berth-carol 1 | policy_denies --kubeconfig="$CAROL"; check "refused by admission: sudo for a class that does not allow it" ok ${PIPESTATUS[1]}
opod 4cores berth-carol 1 "$OVIMG" "$ONOSTD" "" "" 0 | policy_denies --kubeconfig="$CAROL"; check "refused by admission: BERTH_SUDO=1 hidden without the annotation" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 docker.io/library/alpine:3.22 | policy_denies "${ANN[@]}"; check "refused by admission: another image in the overlay's init container" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 "$OVIMG" '[sh, -c, "sleep 1"]' | policy_denies "${ANN[@]}"; check "refused by admission: another command in the main container" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 "$OVIMG" "$ONOSTD" '  - name: extra
    image: '"$IMAGE"'
    command: [sh, -c, id]
    resources: {limits: {cpu: 100m, memory: 64Mi}}' | policy_denies "${ANN[@]}"; check "refused by admission: a third init container" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 "$OVIMG" "$ONOSTD" "" '  - {name: other, image: {reference: docker.io/library/alpine:3.22, pullPolicy: IfNotPresent}}' | policy_denies "${ANN[@]}"; check "refused by admission: an image volume of another image" ok ${PIPESTATUS[1]}
pod tiny berth-ann | policy_denies "${ANN[@]}"; check "refused by admission: the older shape (no overlay init containers) in overlay mode" ok ${PIPESTATUS[1]}

echo; [ "$fails" -eq 0 ] && echo "all checks passed" || echo "$fails check(s) FAILED"
exit "$fails"
