#!/usr/bin/env bash
# Installs charts/berth on a kind cluster and checks what it promises: a restricted user can run leases, and cannot bypass the policy.
#   hack/test-chart.sh [kube-context]        needs: helm, kubectl, yq, bin/berth (make build), the lease image loaded into the cluster
#   env: BERTH_IMAGE (default spike/dev-runner:2), KEEP=1 to leave the release installed,
#        SKIP_LEASES=1 to skip the checks that start a real lease (CI has no lease image); RBAC, admission and the provisioner are still checked
set -uo pipefail
cd "$(dirname "$0")/.."
CTX=${1:-${BERTH_CONTEXT:-kind-berth}}
KC0=${KUBECONFIG:-}   # the caller's kubeconfig (a private one for a throwaway cluster): put back after the per-user ones below
IMAGE=${BERTH_IMAGE:-spike/dev-runner:2}
REL=berth-chart-test
TMP=$(mktemp -d); trap 'rm -rf "$TMP"; [ -n "${KEEP:-}" ] || helm --kube-context "$CTX" uninstall "$REL" -n default >/dev/null 2>&1' EXIT
fails=0
LEASES=1; [ -n "${SKIP_LEASES:-}" ] && LEASES=0

kubectl --context "$CTX" get ns berth-system >/dev/null 2>&1 && { echo "berth-system already exists (hand-made policy?). Delete it first: the chart must own it." >&2; exit 2; }
helm --kube-context "$CTX" install "$REL" charts/berth -n default -f charts/berth/ci/test-values.yaml --set policy.images.base.image="$IMAGE" >/dev/null || exit 1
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
metadata: {name: bypass, namespace: $ns, labels: {berth/tier: "$tier", berth/image: "${IMGN:-base}", berth/lease: bypass, berth/owner: x}}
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
  timeout 180 bin/berth up base --name t1 --no-aws >/dev/null 2>&1; check "berth up as ann (RBAC, quota left alone, admission)" ok $?
  bin/berth exec t1 -- true >/dev/null 2>&1; check "berth exec as ann" ok $?
fi
out=$(bin/berth info 2>&1); grep -q 'class human' <<<"$out"; check "berth info reads class and policy" ok $?
if [ $LEASES = 1 ]; then bin/berth down t1 >/dev/null 2>&1; check "berth down" ok $?; fi
unset BERTH_USER BERTH_CONTEXT; if [ -n "$KC0" ]; then export KUBECONFIG=$KC0; else unset KUBECONFIG; fi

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

echo "== images and tiers: an image runs its own reference in a tier it is vetted for; a tier is where it runs"
# a refusal counts only when this rule fired (its message), not any other
tier_denied() { # message-fragment ; reads a pod from stdin (as ann)
  local out; out=$(kubectl "${ANN[@]}" create --dry-run=server -f - 2>&1); [ $? -ne 0 ] && grep -qF -- "$1" <<<"$out"
}
denied_by() { local want=$1 out; shift; out=$(kubectl "$@" create --dry-run=server -f - 2>&1); [ $? -ne 0 ] && grep -qF -- "$want" <<<"$out"; } # message-fragment kubectl-args... ; a pod on stdin
PIN_SEL='  nodeSelector: {berth/lease-node: "true"}'
PIN_TOL='  tolerations: [{key: berth/lease, operator: Equal, value: "true", effect: NoSchedule}]'
BUSY=docker.io/library/busybox:1.36; ALP=docker.io/library/alpine:3.20
IMGN=busy pod pinned berth-ann "$PIN_SEL
$PIN_TOL" "$BUSY"                                  | admit "${ANN[@]}"; check "image busy in tier pinned: its reference, selector and toleration are admitted" ok ${PIPESTATUS[1]}
IMGN=busy pod pinned berth-ann "$PIN_SEL
$PIN_TOL" "$ALP"   | tier_denied 'runs docker.io/library/busybox:1.36'; check "image busy: another image than its reference is refused" ok $?
IMGN=alp pod pinned berth-ann "$PIN_SEL
$PIN_TOL" "$ALP"   | tier_denied 'is not vetted for tier "pinned" (its tiers: tiny, 4cores)'; check "image alp: a tier it is not vetted for is refused" ok $?
IMGN=alp pod 4cores berth-ann "" "$ALP" 3 6Gi    | admit "${ANN[@]}"; check "image alp in tier 4cores (vetted, any class): admitted" ok ${PIPESTATUS[1]}
IMGN=ghost pod tiny berth-ann                     | tier_denied 'must name an image of the policy (alp, base, busy)'; check "an image label that names no image of the policy is refused" ok $?
pod tiny berth-ann | sed 's#berth/image: "base", ##'  | tier_denied 'must name an image of the policy'; check "no image label is refused" ok ${PIPESTATUS[2]}
pod tiny berth-ann "" spike/other:1                | admit "${ANN[@]}"; check "an image under an allowed prefix is admitted in place of the reference (escape hatch)" ok ${PIPESTATUS[1]}
pod pinned berth-ann "$PIN_TOL"                      | tier_denied "needs that nodeSelector"; check "tier pinned: no node selector is refused" ok $?
pod pinned berth-ann "$PIN_SEL"                      | tier_denied "needs its toleration"; check "tier pinned: no toleration is refused" ok $?
pod pinned berth-ann "$PIN_SEL
  tolerations: [{key: berth/lease, operator: Equal, value: \"true\", effect: NoSchedule}, {key: dedicated, operator: Exists}]" | tier_denied "beyond its own"; check "tier pinned: an extra toleration is refused" ok $?
pod pinned berth-ann "$PIN_SEL
$PIN_TOL
  nodeName: some-node"                               | tier_denied "may not name its node"; check "a lease that names its node is refused" ok $?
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

# the first command creates her namespace and waits for the provisioner; `tier ls` needs no lease image, `up` also starts one
if [ $LEASES = 1 ]; then
  # no BERTH_IMAGE: the lease runs the image the policy names
  timeout 180 env -u BERTH_IMAGE KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth up base --name j1 --no-aws >/dev/null 2>&1; check "first berth up creates the namespace, gets bound, runs a lease from the policy's image" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j1 -o jsonpath='{.items[0].spec.imagePullSecrets[0].name}')" = berth-pull ]; check "the lease pod pulls with the policy's pull secret" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j1 -o jsonpath='{.items[0].spec.containers[0].image}')" = "$IMAGE" ]; check "the lease pod runs the policy's image" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j1 -o jsonpath='{.items[0].metadata.labels.berth/image}/{.items[0].metadata.labels.berth/tier}')" = base/tiny ]; check "the lease pod carries berth/image=base and berth/tier=tiny (the image's default tier)" ok $?
timeout 180 env -u BERTH_IMAGE KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth up base --name j2 --tier 4cores --no-aws >/dev/null 2>&1; check "berth up base --tier 4cores: a vetted tier is admitted and runs" ok $?
[ "$(kubectl "${ADM[@]}" -n berth-jane get pod -l berth/lease=j2 -o jsonpath='{.items[0].metadata.labels.berth/tier}')" = 4cores ]; check "the --tier lease runs in 4cores" ok $?
env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth down j2 >/dev/null 2>&1
else
  timeout 120 env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth tier ls >/dev/null 2>&1; check "first berth command creates the namespace and gets bound" ok $?
fi
[ "$(kubectl "${ADM[@]}" get ns berth-jane -o jsonpath='{.metadata.annotations.berth/subject}')" = "jane@example.com" ]; check "namespace berth-jane carries her subject" ok $?
env -u BERTH_IMAGE KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth image ls --wide 2>&1 | grep -q "$IMAGE"; check "berth image ls --wide shows the image from the policy" ok $?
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
env KUBECONFIG=$JANE BERTH_USER=bob BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth up base --name x --no-aws >/dev/null 2>&1; check "BERTH_USER=bob does not let jane into berth-bob" deny $?
jb() { env KUBECONFIG=$JANE BERTH_CONTEXT=$(yq '.current-context' "$JANE") bin/berth "$@" 2>&1; }
out=$(jb up alp --name x --tier pinned --no-aws); grep -q "image alp is not vetted for tier pinned (its tiers: tiny, 4cores)" <<<"$out"; check "berth up --tier: a tier the image is not vetted for is refused, the vetted ones listed" ok $?
out=$(jb up ghost --name x --no-aws); grep -q "unknown image ghost (images: alp, base, busy)" <<<"$out"; check "berth up: an unknown image is refused, the images listed" ok $?
out=$(jb up x --no-aws --tier tiny); grep -q "unknown image x" <<<"$out"; check "berth up: the first argument is an image, not a tier" ok $?
out=$(jb image ls); grep -q '^base  *tiny  *tiny,4cores,16cores,pinned' <<<"$out"; check "berth image ls shows images (default tier, tiers)" ok $?
out=$(jb tier ls); grep -q '^pinned  *any  *1  *1Gi' <<<"$out" && grep -q 'a lease cannot use more' <<<"$out"; check "berth tier ls shows tiers (platform, size)" ok $?
out=$(jb info); grep -q 'A lease ends 30s after your last shell closes' <<<"$out"; check "berth info says when a lease ends" ok $?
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
out=$(env KUBECONFIG=$CAROL BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth info 2>&1); grep -q 'class agent' <<<"$out"; check "carol (group ci-bots) is class agent" ok $?
out=$(env KUBECONFIG=$CAROL BERTH_IMAGE="$IMAGE" BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth up base --name c1 --no-aws 2>&1); grep -q 'not allowed for class' <<<"$out"; check "berth up: agents are refused tiny (class allowed_tiers)" ok $?
pod tiny berth-carol | admit --kubeconfig="$CAROL"; check "admission: carol's tiny pod is refused (class agent)" deny ${PIPESTATUS[1]}
pod 4cores berth-carol "" "$IMAGE" 3 6Gi 600 | admit --kubeconfig="$CAROL"; check "admission: carol's 4cores pod is allowed" ok ${PIPESTATUS[1]}
IMGN=alp pod 4cores berth-carol "" "$ALP" 3 6Gi 600 | denied_by 'image "alp" is not allowed for class "agent"' --kubeconfig="$CAROL"; check "admission: an image outside the agent class's allowed_images is refused (its own rule)" ok ${PIPESTATUS[1]}
out=$(env KUBECONFIG=$CAROL BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth up alp --name c2 --no-aws 2>&1); grep -q "image alp is not allowed for class 'agent'" <<<"$out"; check "berth up: the client refuses an image the class may not use, naming the ones it may" ok $?
out=$(env KUBECONFIG=$CAROL BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth image ls 2>&1); grep -q '^alp' <<<"$out"; check "berth image ls: an agent does not see images it may not use" deny $?
out=$(env KUBECONFIG=$CAROL BERTH_CONTEXT=$(yq '.current-context' "$CAROL") bin/berth image ls --all 2>&1); grep -q '^alp .*no (not for class agent)' <<<"$out"; check "berth image ls --all lists them, with the reason" ok $?
kubectl --kubeconfig="$CAROL" -n berth-carol patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"11"}}}' >/dev/null 2>&1; check "agent quota above its class (pods 10)" deny $?
kubectl --kubeconfig="$CAROL" -n berth-carol patch resourcequota berth-limits --type merge -p '{"spec":{"hard":{"pods":"10"}}}' --dry-run=server >/dev/null 2>&1; check "agent quota at its class limit" ok $?
out=$(env KUBECONFIG=$DAVE BERTH_CONTEXT=$(yq '.current-context' "$DAVE") bin/berth info 2>&1); grep -q 'match several classes' <<<"$out"; check "dave (two classes) gets an error, not a guess" ok $?
sleep 1; kubectl "${ADM[@]}" delete ns berth-jane --wait=false >/dev/null 2>&1
for i in $(seq 30); do kubectl "${ADM[@]}" get clusterrole berth-namespace-jane >/dev/null 2>&1 || break; sleep 1; done
kubectl "${ADM[@]}" get clusterrole berth-namespace-jane >/dev/null 2>&1; check "deleting the namespace collects its cluster-scoped role" deny $?

echo "== the overlay: admission holds a lease to exactly the overlay shape"
OVIMG=ghcr.io/marble-rnd/berth-tools:test
TBIMG=ghcr.io/marble-rnd/berth-toolbox:test
helm --kube-context "$CTX" upgrade "$REL" charts/berth -n default --reuse-values --set overlay.enabled=true --set overlay.image="$OVIMG" --set toolbox.enabled=true --set toolbox.image="$TBIMG" --set policy.classes.human.sudo=allow >/dev/null; check "the chart upgrades to overlay mode" ok $?
for p in $(kubectl --context "$CTX" get validatingadmissionpolicy -l "app.kubernetes.io/instance=$REL" -o name); do
  for i in $(seq 30); do [ "$(kubectl --context "$CTX" get "$p" -o jsonpath='{.status.observedGeneration}' 2>/dev/null)" ] && break; sleep 1; done
done
sleep 8
kubectl "${ADM[@]}" -n berth-system get cm berth-policy -o jsonpath='{.data.policy\.yaml}' | grep -q "image: $OVIMG"; check "the policy the client reads names the overlay image" ok $?
kubectl "${ADM[@]}" -n berth-system get cm berth-policy -o jsonpath='{.data.policy\.yaml}' | grep -q "image: $TBIMG"; check "the policy the client reads names the toolbox image" ok $?
ONOSTD='[/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-init]'
# denied by the admission policy AND with this rule's message (so a denial cannot pass for another reason)
denies_with() { local want=$1 out; shift; out=$(kubectl "$@" create --dry-run=server -f - 2>&1); [ $? -ne 0 ] && grep -q 'ValidatingAdmissionPolicy' <<<"$out" && grep -qF -- "$want" <<<"$out"; }
# an overlay pod the way the client builds it. Knobs (set per call, in the environment of the call): X_OVIMG X_MAIN X_OVENV X_OVENVFROM X_PREPENV X_MAINENV
# X_MAINENVFROM X_OVMOUNTS X_MAINMOUNTS X_EXTRAINIT X_VOLS X_ANNO (0|1, default the sudo argument)
opod() { # tier ns sudo(0|1)
  local tier=$1 ns=$2 sudo=$3 oimg=${X_OVIMG:-$OVIMG} main=${X_MAIN:-$ONOSTD} anno=${X_ANNO:-$3}
  local cpu=1 mem=1Gi; [ "$tier" = 4cores ] && { cpu=3; mem=4Gi; }
  local annos=""; [ "$anno" = 1 ] && annos='berth/sudo: "true"'
  [ -n "${X_TOOLS:-}" ] && annos="${annos:+$annos, }berth/tools: \"${X_TOOLSANNO:-$X_TOOLS}\""
  [ -n "${X_SHELL:-}" ] && annos="${annos:+$annos, }berth/shell: \"$X_SHELL\""
  # berth-prepare takes the tools and the shell as literal env (it cannot read the pod's annotations); the client sets them equal to the annotations.
  # X_PREPTOOLS / X_SHELLENV override them to test a mismatch ("-" leaves one out).
  local ptools=${X_PREPTOOLS-${X_TOOLSANNO:-${X_TOOLS:-}}} pshell=${X_SHELLENV-${X_SHELL:-}}
  local prepenv="{name: BERTH_LINKS, value: \"\"}, {name: BERTH_WORKDIR, value: /home/runner/work}"
  [ -n "$ptools" ] && [ "$ptools" != - ] && prepenv="$prepenv, {name: BERTH_TOOLS, value: \"$ptools\"}"
  [ -n "$pshell" ] && [ "$pshell" != - ] && prepenv="$prepenv, {name: BERTH_SHELL, value: \"$pshell\"}"
  local an=""; [ -n "$annos" ] && an=", annotations: {$annos}"
  local toolmounts="" toolvol="" t
  if [ -n "${X_TOOLS:-}" ]; then
    toolvol="  - {name: toolbox, image: {reference: ${X_TBIMG:-$TBIMG}, pullPolicy: IfNotPresent}}"
    for t in ${X_TOOLS//,/ }; do toolmounts="$toolmounts    - {name: toolbox, mountPath: /opt/berth-tools/$t, subPath: tools/$t, readOnly: true}"$'\n'; done
  fi
  local ovenv=${X_OVENV:-"[{name: BERTH_SUDO, value: \"$sudo\"}, {name: BERTH_MODE, value: volume}]"}
  local ovmounts=${X_OVMOUNTS:-"[{name: berth, mountPath: /opt/berth}]"}
  cat <<Y
apiVersion: v1
kind: Pod
metadata: {name: bypass, namespace: $ns, labels: {berth/tier: "$tier", berth/image: "${IMGN:-base}", berth/lease: bypass, berth/owner: x}$an}
spec:
  hostUsers: false
  activeDeadlineSeconds: 600
  initContainers:
  - name: berth-overlay
    image: $oimg
    command: [/bundle/libexec/busybox, sh, /bundle/libexec/berth-overlay]
    env: $ovenv
${X_OVENVFROM:+    envFrom: $X_OVENVFROM}
    volumeMounts: $ovmounts
    resources: {limits: {cpu: "1", memory: 256Mi}}
  - name: berth-prepare
    image: $IMAGE
    command: [/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-prepare]
    env: ${X_PREPENV:-"[$prepenv]"}
    volumeMounts:
    - {name: berth, mountPath: /opt/berth, readOnly: true}
    - {name: etc-overlay, mountPath: /etc-overlay}
    - {name: home, mountPath: /home/runner}
    - {name: docker-data, mountPath: /home/runner/.local/share/docker}
    - {name: work, mountPath: /home/runner/work}
    resources: {limits: {cpu: 500m, memory: 128Mi}}
${X_EXTRAINIT:-}
  containers:
  - name: main
    image: $IMAGE
    command: $main
${X_MAINENV:+    env: $X_MAINENV}
${X_MAINENVFROM:+    envFrom: $X_MAINENVFROM}
    volumeMounts:
    - {name: berth, mountPath: /opt/berth, readOnly: true}
    - {name: tools, mountPath: /opt/berth-ro, readOnly: true}
    - {name: home, mountPath: /home/runner}
    - {name: docker-data, mountPath: /home/runner/.local/share/docker}
    - {name: work, mountPath: /home/runner/work}
    - {name: gen, mountPath: /run/berth/gen}
    - {name: tun, mountPath: /dev/net/tun}
    - {name: etc-overlay, mountPath: /etc/passwd, subPath: passwd}
    - {name: etc-overlay, mountPath: /etc/group, subPath: group}
    - {name: etc-overlay, mountPath: /etc/subuid, subPath: subuid}
    - {name: etc-overlay, mountPath: /etc/subgid, subPath: subgid}
    - {name: etc-overlay, mountPath: /etc/profile.d/zz-berth.sh, subPath: zz-berth.sh, readOnly: true}
${toolmounts}${X_MAINMOUNTS:-}
    resources: {limits: {cpu: "$cpu", memory: $mem}}
  volumes:
  - {name: berth, emptyDir: {}}
  - {name: etc-overlay, emptyDir: {}}
  - {name: home, emptyDir: {}}
  - {name: docker-data, emptyDir: {}}
  - {name: work, emptyDir: {}}
  - {name: gen, emptyDir: {medium: Memory}}
  - {name: tun, hostPath: {path: /dev/net/tun, type: CharDevice}}
  - {name: tools, image: {reference: $OVIMG, pullPolicy: IfNotPresent}}
${toolvol}
${X_VOLS:-}
Y
}
# the legitimate pod, for a class that may and a class that may not use sudo. Its berth-prepare has BERTH_LINKS="" as the client sends it when nothing is
# delivered (the API server drops an empty literal): a rule that required a value refused every real lease, which only a real lease showed.
X_PREPENV='[{name: BERTH_LINKS, value: "/home/runner/.aws/config|/run/berth/files/aws"}, {name: BERTH_WORKDIR, value: /home/runner/work}]' opod tiny berth-ann 0 | admit "${ANN[@]}"; check "overlay: berth-prepare with a link to a delivered file is admitted" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 | admit "${ANN[@]}"; check "overlay: the pod the client builds is admitted (sudo off)" ok ${PIPESTATUS[1]}
opod tiny berth-ann 1 | admit "${ANN[@]}"; check "overlay: BERTH_SUDO=1 and the annotation, for a class that allows sudo, is admitted" ok ${PIPESTATUS[1]}
opod 4cores berth-carol 0 | admit --kubeconfig="$CAROL"; check "overlay: an agent's pod without sudo is admitted" ok ${PIPESTATUS[1]}
# sudo
opod 4cores berth-carol 1 | denies_with "sudo is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (sudo is not allowed for class): BERTH_SUDO=1 for a class without sudo" ok ${PIPESTATUS[1]}
X_ANNO=0 opod 4cores berth-carol 1 | denies_with "sudo is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (sudo is not allowed for class): BERTH_SUDO=1 without the annotation" ok ${PIPESTATUS[1]}
X_OVENV='[{name: BERTH_MODE, value: volume}]' opod 4cores berth-carol 0 | denies_with "sudo is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (sudo is not allowed for class): BERTH_SUDO missing counts as asked" ok ${PIPESTATUS[1]}
X_OVENV='[{name: BERTH_SUDO, valueFrom: {secretKeyRef: {name: s, key: k}}}, {name: BERTH_MODE, value: volume}]' opod 4cores berth-carol 0 | denies_with "sudo is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (sudo is not allowed for class): BERTH_SUDO from valueFrom counts as asked" ok ${PIPESTATUS[1]}
X_OVENV='[{name: BERTH_SUDO, valueFrom: {configMapKeyRef: {name: c, key: k}}}, {name: BERTH_MODE, value: volume}]' opod tiny berth-ann 0 | denies_with "berth-overlay takes exactly BERTH_SUDO" "${ANN[@]}"; check "refused by admission (berth-overlay takes exactly): BERTH_SUDO from valueFrom, even for a class that allows sudo" ok ${PIPESTATUS[1]}
X_OVENVFROM='[{configMapRef: {name: evil}}]' opod tiny berth-ann 0 | denies_with "may use envFrom" "${ANN[@]}"; check "refused by admission (envFrom): a ConfigMap carrying BERTH_SUDO on berth-overlay" ok ${PIPESTATUS[1]}
X_MAINENVFROM='[{secretRef: {name: evil}}]' opod tiny berth-ann 0 | denies_with "may use envFrom" "${ANN[@]}"; check "refused by admission (envFrom): a Secret on the main container" ok ${PIPESTATUS[1]}
X_MAINENV='[{name: BERTH_SUDO, value: "1"}]' opod tiny berth-ann 0 | denies_with "BERTH_SUDO belongs to berth-overlay only" "${ANN[@]}"; check "refused by admission (belongs to berth-overlay only): BERTH_SUDO on the main container" ok ${PIPESTATUS[1]}
X_OVENV='[{name: BERTH_SUDO, value: "0"}, {name: BERTH_MODE, value: volume}, {name: BERTH_UID, value: "0"}]' opod tiny berth-ann 0 | denies_with "berth-overlay takes exactly BERTH_SUDO" "${ANN[@]}"; check "refused by admission (berth-overlay takes exactly): an extra variable on berth-overlay" ok ${PIPESTATUS[1]}
X_PREPENV='[{name: BERTH_UID, value: "0"}]' opod tiny berth-ann 0 | denies_with "berth-prepare takes only BERTH_LINKS" "${ANN[@]}"; check "refused by admission (berth-prepare takes only): BERTH_UID on berth-prepare" ok ${PIPESTATUS[1]}
# shape
X_OVIMG=docker.io/library/alpine:3.22 opod tiny berth-ann 0 | denies_with "exactly two init containers" "${ANN[@]}"; check "refused by admission (exactly two init containers): another image in the overlay's init container" ok ${PIPESTATUS[1]}
X_MAIN='[sh, -c, "sleep 1"]' opod tiny berth-ann 0 | denies_with "runs the overlay's berth-init" "${ANN[@]}"; check "refused by admission (runs the overlay's berth-init): another command in the main container" ok ${PIPESTATUS[1]}
X_EXTRAINIT='  - {name: extra, image: '"$IMAGE"', command: [sh, -c, id], resources: {limits: {cpu: 100m, memory: 64Mi}}}' opod tiny berth-ann 0 | denies_with "exactly two init containers" "${ANN[@]}"; check "refused by admission (exactly two init containers): a third init container" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: other, image: {reference: docker.io/library/alpine:3.22, pullPolicy: IfNotPresent}}' opod tiny berth-ann 0 | denies_with "the only image volume" "${ANN[@]}"; check "refused by admission (the only image volume): an image volume of another image" ok ${PIPESTATUS[1]}
# (admission reports the first rule a pod fails: the older shape fails "main runs berth-init" first)
pod tiny berth-ann | denies_with "runs the overlay's berth-init" "${ANN[@]}"; check "refused by admission (runs the overlay's berth-init): the older shape in overlay mode" ok ${PIPESTATUS[1]}
# mounts
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /opt/berth/libexec}' opod tiny berth-ann 0 | denies_with "nothing may be mounted over /opt/berth" "${ANN[@]}"; check "refused by admission (nothing may be mounted over /opt/berth): a ConfigMap over /opt/berth/libexec" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: evil, secret: {secretName: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /opt}' opod tiny berth-ann 0 | denies_with "nothing may be mounted over /opt/berth" "${ANN[@]}"; check "refused by admission (nothing may be mounted over /opt/berth): a Secret over /opt, which would hide it" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /opt/berth-ro/bundle}' opod tiny berth-ann 0 | denies_with "nothing may be mounted over /opt/berth" "${ANN[@]}"; check "refused by admission (nothing may be mounted over /opt/berth): a ConfigMap over the image volume" ok ${PIPESTATUS[1]}
# (a subPath with .. is refused by the API server itself before admission; this one is valid, and would give berth-overlay only part of the volume)
X_OVMOUNTS='[{name: berth, mountPath: /opt/berth, subPath: libexec}]' opod tiny berth-ann 0 | denies_with "berth-overlay mounts only the berth volume" "${ANN[@]}"; check "refused by admission (berth-overlay mounts only the berth volume): a subPath on the init mount" ok ${PIPESTATUS[1]}
X_OVMOUNTS='[{name: berth, mountPath: /opt/berth}, {name: home, mountPath: /home/runner}]' opod tiny berth-ann 0 | denies_with "berth-overlay mounts only the berth volume" "${ANN[@]}"; check "refused by admission (berth-overlay mounts only the berth volume): another volume on berth-overlay" ok ${PIPESTATUS[1]}
X_MAINMOUNTS='    - {name: home, mountPath: /home/runner/../../opt/berth/libexec}' opod tiny berth-ann 0 | denies_with "mount paths must be absolute and clean" "${ANN[@]}"; check "refused by admission (mount paths must be clean): a .. in a mount path" ok ${PIPESTATUS[1]}
X_MAINMOUNTS='    - {name: home, mountPath: /srv//x}' opod tiny berth-ann 0 | denies_with "mount paths must be absolute and clean" "${ANN[@]}"; check "refused by admission (mount paths must be clean): a // in a mount path" ok ${PIPESTATUS[1]}
X_MAINMOUNTS='    - {name: home, mountPath: /srv/x, subPath: a/b}' opod tiny berth-ann 0 | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (only berth's own /etc files may use a subPath): a subPath on the main container" ok ${PIPESTATUS[1]}
X_VOLS='' opod tiny berth-ann 0 | sed 's/- {name: berth, emptyDir: {}}/- {name: berth, configMap: {name: mine}}/' | denies_with "the berth and etc-overlay volumes are emptyDir" "${ANN[@]}"; check "refused by admission (emptyDir volumes): the berth volume as something other than an emptyDir" ok ${PIPESTATUS[2]}

# the login-shell PATH snippet (berth-prepare writes it, the main container mounts it read-only at /etc/profile.d/zz-berth.sh): that exact mount is admitted
# (every overlay pod above carries it), and nothing else may be put at /etc, at /etc/profile.d or under it
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /etc/profile.d}' opod tiny berth-ann 0 | denies_with "nothing may be mounted at /etc or at /etc/profile.d" "${ANN[@]}"; check "refused by admission (/etc/profile.d): a ConfigMap mounted as the whole directory" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /etc}' opod tiny berth-ann 0 | denies_with "nothing may be mounted at /etc or at /etc/profile.d" "${ANN[@]}"; check "refused by admission (/etc): a ConfigMap mounted over /etc" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /etc/profile.d/x.sh, subPath: k, readOnly: true}' opod tiny berth-ann 0 | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (/etc/profile.d): a ConfigMap file next to the snippet" ok ${PIPESTATUS[1]}
X_VOLS='  - {name: evil, configMap: {name: mine}}' X_MAINMOUNTS='    - {name: evil, mountPath: /etc/profile.d/zz-berth.sh, subPath: k, readOnly: true}' opod tiny berth-ann 0 | sed '/- {name: etc-overlay, mountPath: \/etc\/profile.d\/zz-berth.sh/d' | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (/etc/profile.d): the snippet's own name taken by a ConfigMap" ok ${PIPESTATUS[2]}
X_MAINMOUNTS='    - {name: etc-overlay, mountPath: /etc/profile.d/evil.sh, subPath: zz-berth.sh, readOnly: true}' opod tiny berth-ann 0 | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (/etc/profile.d): the snippet mounted at another path" ok ${PIPESTATUS[1]}
X_MAINMOUNTS='    - {name: etc-overlay, mountPath: /etc/profile.d/evil.sh, subPath: passwd, readOnly: true}' opod tiny berth-ann 0 | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (/etc/profile.d): another etc-overlay file placed there" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 | sed 's#subPath: zz-berth.sh, readOnly: true}#subPath: zz-berth.sh}#' | denies_with "only berth's own /etc files" "${ANN[@]}"; check "refused by admission (/etc/profile.d): the snippet mounted writable" ok ${PIPESTATUS[2]}

echo "== the toolbox: tools are mounted one by one, only the ones the class may have"
# ann is a human (every tool allowed), carol an agent (git and curl only)
X_TOOLS=git,jq,uv opod tiny berth-ann 0 | admit "${ANN[@]}"; check "tools: a human's lease with git, jq and uv mounted is admitted" ok ${PIPESTATUS[1]}
X_TOOLS=git,curl opod 4cores berth-carol 0 | admit --kubeconfig="$CAROL"; check "tools: an agent's lease with git and curl is admitted" ok ${PIPESTATUS[1]}
opod tiny berth-ann 0 | admit "${ANN[@]}"; check "tools: a lease with no tools at all is admitted" ok ${PIPESTATUS[1]}
X_TOOLS=bash,zsh,micro,nano,vim opod tiny berth-ann 0 | admit "${ANN[@]}"; check "tools: a lease with the shells and editors mounted (bash, zsh, micro, nano, vim) is admitted" ok ${PIPESTATUS[1]}
X_TOOLS=htop opod tiny berth-ann 0 | admit "${ANN[@]}"; check "tools: htop is admitted for a human's lease" ok ${PIPESTATUS[1]}
X_TOOLS=htop opod 4cores berth-carol 0 | denies_with "tool htop is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (tool not allowed for the class): htop for an agent" ok ${PIPESTATUS[1]}
X_TOOLS=vim opod 4cores berth-carol 0 | denies_with "tool vim is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (tool not allowed for the class): vim for an agent" ok ${PIPESTATUS[1]}
X_TOOLS=emacs opod tiny berth-ann 0 | denies_with "tool emacs is not allowed for class" "${ANN[@]}"; check "refused by admission (unknown tool): emacs is not in the toolbox" ok ${PIPESTATUS[1]}
X_TOOLS=git,uv opod 4cores berth-carol 0 | denies_with "tool uv is not allowed for class \"agent\" (allowed: curl, git" --kubeconfig="$CAROL"; check "refused by admission (tool not allowed for the class): uv for an agent" ok ${PIPESTATUS[1]}
X_TOOLS=kubectl opod 4cores berth-carol 0 | denies_with "tool kubectl is not allowed for class" --kubeconfig="$CAROL"; check "refused by admission (tool not allowed for the class): kubectl for an agent" ok ${PIPESTATUS[1]}
X_TOOLS=git X_TOOLSANNO=git,uv opod tiny berth-ann 0 | denies_with "berth/tools annotation must name exactly the tools" "${ANN[@]}"; check "refused by admission (annotation): the annotation names a tool that is not mounted" ok ${PIPESTATUS[1]}
X_TOOLS=git,uv X_TOOLSANNO=git opod tiny berth-ann 0 | denies_with "berth/tools annotation must name exactly the tools" "${ANN[@]}"; check "refused by admission (annotation): a mounted tool the annotation leaves out" ok ${PIPESTATUS[1]}
X_TOOLS=git X_TBIMG=docker.io/library/alpine:3.22 opod tiny berth-ann 0 | denies_with "the only image volumes a lease may mount" "${ANN[@]}"; check "refused by admission (image volumes): another image as the toolbox" ok ${PIPESTATUS[1]}
X_TOOLS=git opod tiny berth-ann 0 | sed 's#subPath: tools/git, readOnly: true#subPath: tools/git#' | denies_with "a tool is mounted read-only" "${ANN[@]}"; check "refused by admission (a tool is read-only): a writable tool mount" ok ${PIPESTATUS[2]}
X_TOOLS=git opod tiny berth-ann 0 | sed 's#subPath: tools/git#subPath: tools#' | denies_with "a tool is mounted read-only" "${ANN[@]}"; check "refused by admission (subPath tools/NAME): the whole tools directory as one mount" ok ${PIPESTATUS[2]}
X_TOOLS=git opod tiny berth-ann 0 | sed 's#mountPath: /opt/berth-tools/git#mountPath: /opt/berth-tools/other#' | denies_with "a tool is mounted read-only" "${ANN[@]}"; check "refused by admission (a tool is mounted at its own name): tools/git at another path" ok ${PIPESTATUS[2]}
X_TOOLS=git opod tiny berth-ann 0 | sed 's#mountPath: /opt/berth-tools/git#mountPath: /usr/bin#' | denies_with "a tool is mounted read-only" "${ANN[@]}"; check "refused by admission (a tool is mounted at its own name): a tool mounted over /usr/bin" ok ${PIPESTATUS[2]}
X_TOOLS=git X_VOLS='  - {name: evil, emptyDir: {}}' X_MAINMOUNTS='    - {name: evil, mountPath: /opt/berth-tools/ssh}' opod tiny berth-ann 0 | denies_with "nothing may be mounted at /opt/berth-tools except" "${ANN[@]}"; check "refused by admission (/opt/berth-tools): another volume mounted among the tools" ok ${PIPESTATUS[1]}
X_TOOLS=git X_EXTRAINIT= opod tiny berth-ann 0 | sed '/name: berth-prepare/,/resources: {limits: {cpu: 500m/ s#- {name: work, mountPath: /home/runner/work}#- {name: work, mountPath: /home/runner/work}\n    - {name: toolbox, mountPath: /opt/berth-tools/git, subPath: tools/git, readOnly: true}#' | denies_with "berth-prepare mounts only what the client gives it" "${ANN[@]}"; check "refused by admission (berth-prepare mounts): the toolbox given to an init container" ok ${PIPESTATUS[2]}
X_TOOLS=git X_VOLS='' opod tiny berth-ann 0 | sed 's#- {name: toolbox, image: {reference: [^,]*, pullPolicy: IfNotPresent}}#- {name: toolbox, emptyDir: {}}#' | denies_with "the toolbox volume is an image volume" "${ANN[@]}"; check "refused by admission (image volume): the toolbox volume as an emptyDir" ok ${PIPESTATUS[2]}
X_VOLS='  - {name: evil, emptyDir: {}}' X_MAINMOUNTS='    - {name: evil, mountPath: /opt/berth-tools/git}' opod tiny berth-ann 0 | denies_with "nothing may be mounted at /opt/berth-tools except" "${ANN[@]}"; check "refused by admission (/opt/berth-tools): a fake tool from an emptyDir" ok ${PIPESTATUS[1]}

echo "== the login shell: a name from a short list, in the annotation and in berth-prepare's env, and the two agree"
X_SHELL=sh opod tiny berth-ann 0 | admit "${ANN[@]}"; check "shell: a lease that asks for sh is admitted" ok ${PIPESTATUS[1]}
X_SHELL=bash opod tiny berth-ann 0 | admit "${ANN[@]}"; check "shell: a lease that asks for bash (the image's) is admitted" ok ${PIPESTATUS[1]}
X_TOOLS=git,zsh X_SHELL=zsh opod tiny berth-ann 0 | admit "${ANN[@]}"; check "shell: a lease with the zsh tool that asks for zsh is admitted" ok ${PIPESTATUS[1]}
X_SHELL=fish opod tiny berth-ann 0 | denies_with "the berth/shell annotation must be one of bash, zsh or sh" "${ANN[@]}"; check "refused by admission (unknown shell): fish is not on the list" ok ${PIPESTATUS[1]}
X_SHELL=/bin/zsh opod tiny berth-ann 0 | denies_with "the berth/shell annotation must be one of bash, zsh or sh" "${ANN[@]}"; check "refused by admission (a path is not a shell name): /bin/zsh" ok ${PIPESTATUS[1]}
X_SHELLENV=fish opod tiny berth-ann 0 | denies_with "BERTH_SHELL must be one of bash, zsh or sh" "${ANN[@]}"; check "refused by admission (unknown shell in berth-prepare's env): fish" ok ${PIPESTATUS[1]}
X_SHELL=zsh X_SHELLENV=bash opod tiny berth-ann 0 | denies_with "BERTH_SHELL must equal the berth/shell annotation" "${ANN[@]}"; check "refused by admission (the env and the annotation differ): zsh against bash" ok ${PIPESTATUS[1]}
X_SHELLENV=zsh opod tiny berth-ann 0 | denies_with "BERTH_SHELL must equal the berth/shell annotation" "${ANN[@]}"; check "refused by admission (env without the annotation): a hidden shell choice" ok ${PIPESTATUS[1]}
X_SHELL=zsh X_SHELLENV=- opod tiny berth-ann 0 | denies_with "BERTH_SHELL must equal the berth/shell annotation" "${ANN[@]}"; check "refused by admission (annotation without the env): berth-prepare would not see it" ok ${PIPESTATUS[1]}
X_TOOLS=git X_PREPTOOLS=git,uv opod tiny berth-ann 0 | denies_with "BERTH_TOOLS must equal the berth/tools annotation" "${ANN[@]}"; check "refused by admission (berth-prepare's tools differ from the annotation)" ok ${PIPESTATUS[1]}
X_PREPTOOLS=git opod tiny berth-ann 0 | denies_with "BERTH_TOOLS must equal the berth/tools annotation" "${ANN[@]}"; check "refused by admission (berth-prepare's tools without the annotation)" ok ${PIPESTATUS[1]}
X_PREPENV='[{name: BERTH_LINKS, value: ""}, {name: BERTH_SHELLS, value: zsh}]' opod tiny berth-ann 0 | denies_with "berth-prepare takes only BERTH_LINKS" "${ANN[@]}"; check "refused by admission (berth-prepare takes only its four variables): BERTH_SHELLS" ok ${PIPESTATUS[1]}
X_MAINENV='[{name: BERTH_SHELL, value: zsh}]' opod tiny berth-ann 0 | admit "${ANN[@]}"; check "shell: BERTH_SHELL in the main container is just a variable of the person's (admitted; only berth-prepare reads it)" ok ${PIPESTATUS[1]}

echo; [ "$fails" -eq 0 ] && echo "all checks passed" || echo "$fails check(s) FAILED"
exit "$fails"
