#!/usr/bin/env bash
# usage: mkpod.sh NAME IMAGE [sudo(0|1)]   -> a lease-shaped pod on stdout, the way the client will build it with the overlay
#   env: GRACE and IDLE (the lease timers in seconds, default 600 and 900: the lease must outlive the tests; the timer test sets small ones), TOOLBOX (the berth-toolbox image) and TOOLSET (comma-separated tool names): mount those tools from it, volume mode only; NOPROFILE=1 leaves out the /etc/profile.d mount (to show that the login-shell checks fail without it), NS (default berth-overlay-test), TOOLS (the berth-tools image), MODE (copy|volume), TUNPATH (default /dev/net/tun), NODESELECTOR (yaml map)
ns=${NS:-berth-overlay-test}; tools=${TOOLS:-berth-tools:dev}; tun=${TUNPATH:-/dev/net/tun}; name=$1; image=$2; sudo=${3:-0}; mode=${MODE:-copy}
if [ "$mode" = volume ]; then ro=/opt/berth-ro/bundle; else ro=/opt/berth; fi
toolmounts=""; toolvol=""
if [ -n "${TOOLSET:-}" ]; then
  toolvol="  - {name: toolbox, image: {reference: ${TOOLBOX:-berth-toolbox:dev}, pullPolicy: IfNotPresent}}"
  for t in ${TOOLSET//,/ }; do toolmounts="$toolmounts    - {name: toolbox, mountPath: /opt/berth-tools/$t, subPath: tools/$t, readOnly: true}"$'\n'; done
fi
# the login shell the person chose (SHELLCHOICE: bash, zsh or sh), and the tools: berth-prepare takes both as literal env, admission checks they equal the annotations
annos=""; prepenv=""
[ -n "${TOOLSET:-}" ] && { annos="berth/tools: \"$TOOLSET\""; prepenv="{name: BERTH_TOOLS, value: \"$TOOLSET\"}"; }
[ -n "${SHELLCHOICE:-}" ] && { annos="${annos:+$annos, }berth/shell: \"$SHELLCHOICE\""; prepenv="${prepenv:+$prepenv, }{name: BERTH_SHELL, value: \"$SHELLCHOICE\"}"; }
cat <<Y
apiVersion: v1
kind: Pod
metadata: {name: $name, namespace: $ns, labels: {app: berth-overlay-test}$( [ -n "$annos" ] && echo ", annotations: {$annos}" )}
spec:
  hostUsers: false
$( [ -n "${NODESELECTOR:-}" ] && echo "  nodeSelector: $NODESELECTOR" )
  restartPolicy: Never
  terminationGracePeriodSeconds: 5
  activeDeadlineSeconds: 3600
  securityContext: {fsGroup: 1001, fsGroupChangePolicy: OnRootMismatch}
  initContainers:
  - name: berth-overlay
    image: $tools
    imagePullPolicy: IfNotPresent
    command: [/bundle/libexec/busybox, sh, /bundle/libexec/berth-overlay]
    env: [{name: BERTH_SUDO, value: "$sudo"}, {name: BERTH_MODE, value: "$mode"}]
    securityContext: {runAsUser: 0}
    volumeMounts: [{name: berth, mountPath: /opt/berth}]
  - name: berth-prepare
    image: $image
    imagePullPolicy: IfNotPresent
    command: [/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-prepare]
$( [ -n "$prepenv" ] && echo "    env: [$prepenv]" )
    securityContext: {runAsUser: 0}
    volumeMounts:
    - {name: berth, mountPath: /opt/berth, readOnly: true}
    - {name: etc-overlay, mountPath: /etc-overlay}
    - {name: home, mountPath: /home/runner}
    - {name: docker-data, mountPath: /home/runner/.local/share/docker}
  containers:
  - name: main
    image: $image
    imagePullPolicy: IfNotPresent
    command: [/opt/berth/libexec/busybox, sh, /opt/berth/libexec/berth-init]
    env:
    - {name: HOME, value: /home/runner}
    - {name: USER, value: runner}
    - {name: LOGNAME, value: runner}
    - {name: BERTH_RO, value: "$ro"}
    - {name: BERTH_GRACE, value: "${GRACE:-600}"}
    - {name: BERTH_IDLE, value: "${IDLE:-900}"}
    - {name: BERTH_TTL, value: "3000"}
    securityContext:
      runAsUser: 1001
      runAsGroup: 1001
      allowPrivilegeEscalation: true
      procMount: Unmasked
      seccompProfile: {type: Unconfined}
      appArmorProfile: {type: Unconfined}
    resources: {limits: {cpu: "2", memory: 4Gi}, requests: {cpu: 100m, memory: 256Mi}}
    volumeMounts:
    - {name: berth, mountPath: /opt/berth, readOnly: true}
$( [ "$mode" = volume ] && echo "    - {name: tools, mountPath: /opt/berth-ro, readOnly: true}" )
    - {name: home, mountPath: /home/runner}
    - {name: docker-data, mountPath: /home/runner/.local/share/docker}
    - {name: tun, mountPath: /dev/net/tun}
    - {name: etc-overlay, mountPath: /etc/passwd, subPath: passwd}
    - {name: etc-overlay, mountPath: /etc/group, subPath: group}
    - {name: etc-overlay, mountPath: /etc/subuid, subPath: subuid}
    - {name: etc-overlay, mountPath: /etc/subgid, subPath: subgid}
$( [ -z "${NOPROFILE:-}" ] && echo "    - {name: etc-overlay, mountPath: /etc/profile.d/zz-berth.sh, subPath: zz-berth.sh, readOnly: true}" )
${toolmounts%$'\n'}
  volumes:
  - {name: berth, emptyDir: {}}
$( [ "$mode" = volume ] && echo "  - {name: tools, image: {reference: $tools, pullPolicy: IfNotPresent}}" )
  - {name: etc-overlay, emptyDir: {}}
  - {name: home, emptyDir: {}}
  - {name: docker-data, emptyDir: {}}
  - {name: tun, hostPath: {path: $tun, type: CharDevice}}
${toolvol}
Y
