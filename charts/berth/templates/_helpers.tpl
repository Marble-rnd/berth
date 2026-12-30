{{- define "berth.labels" -}}
app.kubernetes.io/name: berth
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/instance: {{ .Release.Name }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{/* berth.dur: a duration the way the policy allows it (seconds, or 30s / 5m / 8h), normalised to the unit form CEL's duration() reads. */}}
{{- define "berth.dur" -}}
{{- if or (kindIs "float64" .) (kindIs "int" .) (kindIs "int64" .) -}}
{{- printf "%ds" (int64 .) -}}
{{- else if regexMatch "^[0-9]+$" (toString .) -}}
{{- printf "%ss" . -}}
{{- else if regexMatch "^[0-9]+[smh]$" (toString .) -}}
{{- . -}}
{{- else -}}
{{- fail (printf "invalid duration %q: use seconds, or 30s, 5m, 8h" .) -}}
{{- end -}}
{{- end -}}

{{/* berth.maxttl: max_ttl for a class and tier, with the client's precedence:
     classes.C.tiers.T > classes.C > defaults.tiers.T > defaults > built-in 24h. class "*" means "a class the policy does not list". */}}
{{- define "berth.maxttl" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $classes := $p.classes | default dict -}}
{{- $defs := $p.defaults | default dict -}}
{{- $cls := dict -}}
{{- if ne .class "*" -}}{{- $cls = get $classes .class | default dict -}}{{- end -}}
{{- $out := "" -}}
{{- range $s := list (get ($cls.tiers | default dict) .tier) $cls (get ($defs.tiers | default dict) .tier) $defs -}}
{{- if and (not $out) $s -}}
{{- $v := get $s "max_ttl" -}}
{{- if $v -}}{{- $out = $v -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- include "berth.dur" ($out | default "24h") -}}
{{- end -}}

{{/* berth.allowed: the tiers a class may use, as a JSON list: classes.C.allowed_tiers > defaults.allowed_tiers > every tier. */}}
{{- define "berth.allowed" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $classes := $p.classes | default dict -}}
{{- $defs := $p.defaults | default dict -}}
{{- $list := $defs.allowed_tiers | default (keys (include "berth.tiers" .root | fromYaml) | sortAlpha) -}}
{{- if ne .class "*" -}}
{{- $c := get $classes .class | default dict -}}
{{- if $c.allowed_tiers -}}{{- $list = $c.allowed_tiers -}}{{- end -}}
{{- end -}}
{{- $list | toJson -}}
{{- end -}}

{{/* berth.quota: one quota field for a class: classes.C.quota > defaults.quota > the client's built-in. */}}
{{- define "berth.quota" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $c := get ($p.classes | default dict) .class | default dict -}}
{{- $cq := $c.quota | default dict -}}
{{- $dq := ($p.defaults | default dict).quota | default dict -}}
{{- $builtin := dict "pods" "3" "cpu" "32" "memory" "64Gi" "storage" "100Gi" -}}
{{- $v := get $cq .field -}}
{{- if not $v -}}{{- $v = get $dq .field -}}{{- end -}}
{{- if not $v -}}{{- $v = get $builtin .field -}}{{- end -}}
{{- toString $v -}}
{{- end -}}

{{/* berth.classVariables: the admission variables that decide a requester's class. Groups the cluster reports for the requester pick it
     (policy classes.C.groups); with no match, the namespace's berth/class label (set by an admin); then human. Two matching classes is an
     error. The client (Policy.ClassFor and Manager.Setup) decides the same way. */}}
{{- define "berth.classVariables" -}}
{{- $p := .Values.policy | default dict -}}
{{- $classes := $p.classes | default dict -}}
{{- $pairs := list -}}
{{- range $name := keys $classes | sortAlpha -}}
{{- $c := get $classes $name | default dict -}}
{{- if $c.groups -}}{{- $pairs = append $pairs (printf "'%s': %s" $name ($c.groups | toJson | replace "\"" "'")) -}}{{- end -}}
{{- end -}}
- name: groups
  expression: {{ "has(request.userInfo.groups) ? request.userInfo.groups : []" | toJson }}
- name: classGroups
  expression: {{ printf "{%s}" (join ", " $pairs) | toJson }}
- name: matched
  expression: {{ "variables.classGroups.filter(c, variables.classGroups[c].exists(g, g in variables.groups))" | toJson }}
- name: class
  expression: {{ "size(variables.matched) == 1 ? variables.matched[0] : (size(variables.matched) == 0 ? (has(namespaceObject.metadata.labels) && 'berth/class' in namespaceObject.metadata.labels ? namespaceObject.metadata.labels['berth/class'] : 'human') : '')" | toJson }}
- name: exempt
  expression: {{ printf "(has(request.userInfo.username) && request.userInfo.username in %s) || variables.groups.exists(g, g in %s)" (include "berth.exemptUsers" . | replace "\"" "'") (.Values.admission.exemptGroups | default list | toJson | replace "\"" "'") | toJson }}
{{- end -}}

{{- define "berth.exemptUsers" -}}
{{- $u := .Values.admission.exemptUsers | default list -}}
{{- if .Values.selfService.enabled -}}{{- $u = append $u (printf "system:serviceaccount:%s:berth-provisioner" .Release.Namespace) -}}{{- end -}}
{{- $u | toJson -}}
{{- end -}}

{{/* berth.userRules: what a person may do in their own namespace. quotaWrite lets them set their quota (admission bounds the values by class). */}}
{{- define "berth.userRules" -}}
- apiGroups: [""]
  resources: [pods]
  verbs: [create, get, list, watch, delete]
- apiGroups: [""]
  resources: [pods/exec, pods/attach]
  verbs: [get, create]   # client-go's WebSocket exec starts with a GET
- apiGroups: [""]
  resources: [pods/log]
  verbs: [get]
- apiGroups: [""]
  resources: [configmaps, secrets, persistentvolumeclaims]
  verbs: [create, get, list, watch, update, patch, delete]
- apiGroups: [""]
  resources: [resourcequotas]
  verbs: {{ ternary "[create, get, list, watch, update, patch]" "[get, list, watch]" (.quotaWrite | default false) }}
- apiGroups: [""]
  resources: [events]
  verbs: [get, list, watch]
- apiGroups: [coordination.k8s.io]
  resources: [leases]
  verbs: [create, get, list, watch, update, patch, delete]
{{- end -}}

{{/* "true" (a non-empty string) when lease pods pull from a private registry; the empty string otherwise. */}}
{{- define "berth.pullEnabled" -}}
{{- if or .Values.pullSecret.enabled .Values.pullSecret.secret.create .Values.pullSecret.externalSecret.enabled -}}true{{- end -}}
{{- end -}}

{{/* berth.tunPath: where the lease mounts the tun device from, or "" for the client's default (/dev/net/tun). With tunDevice on, the chart makes the
     device itself, so the path follows from tunDevice.hostDir and a policy.tun_path that says otherwise is refused: two settings for one fact. */}}
{{- define "berth.tunPath" -}}
{{- $own := (.Values.policy | default dict).tun_path | default "" -}}
{{- if .Values.tunDevice.enabled -}}
{{- $dev := printf "%s/net/tun" (trimSuffix "/" .Values.tunDevice.hostDir) -}}
{{- if and $own (ne $own $dev) -}}
{{- fail (printf "policy.tun_path (%s) contradicts tunDevice, which makes the device at %s: set only tunDevice, or turn tunDevice off and keep tun_path" $own $dev) -}}
{{- end -}}
{{- $dev -}}
{{- else -}}
{{- $own -}}
{{- end -}}
{{- end -}}

{{/* berth.tiers: the tier definitions as YAML. The sizes in `tiers` (the built-in tiny, 4cores and 16cores) with `policy.tiers` laid over them field by
     field, so `policy.tiers.tiny.node_selector` adds a placement and keeps the size, and a new tier brings its own. A built-in tier is removed with `tiers.NAME: null`.
     The names go into CEL expressions and into the client's policy, so they are checked here. */}}
{{- define "berth.tiers" -}}
{{- $m := mergeOverwrite (deepCopy (.Values.tiers | default dict)) (deepCopy ((.Values.policy | default dict).tiers | default dict)) -}}
{{- range $name, $d := $m -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" $name) -}}{{- fail (printf "tier name %q: use lower case letters, digits and '-'" $name) -}}{{- end -}}
{{- if or (not $d.cpu) (not $d.memory) -}}{{- fail (printf "tier %s needs cpu and memory (the container limits)" $name) -}}{{- end -}}
{{- if $d.image -}}{{- fail (printf "tier %s: image was removed from tiers. Define it under policy.images (NAME: {image, tier, tiers}) and list this tier there" $name) -}}{{- end -}}
{{- end -}}
{{- toYaml $m -}}
{{- end -}}

{{/* berth.q: a CEL string literal. */}}
{{- define "berth.q" -}}
{{- printf "'%s'" (toString . | replace "\\" "\\\\" | replace "'" "\\'") -}}
{{- end -}}

{{/* berth.tolMatch: CEL that is true when the pod toleration `x` equals the tier toleration given (operator defaults to Equal, as Kubernetes does). */}}
{{- define "berth.tolMatch" -}}
{{- $op := .operator | default "Equal" -}}
{{- printf "(has(x.key) ? x.key : '') == %s && (has(x.operator) ? x.operator : 'Equal') == %s && (has(x.value) ? x.value : '') == %s && (has(x.effect) ? x.effect : '') == %s" (include "berth.q" (.key | default "")) (include "berth.q" $op) (include "berth.q" (.value | default "")) (include "berth.q" (.effect | default "")) -}}
{{- end -}}

{{/* berth.overlayImage: the berth-tools image when the overlay is on, "" when it is off (the policy then has no overlay: and leases use images
     with berth baked in). overlay.image empty means the one released with this chart. */}}
{{- define "berth.overlayImage" -}}
{{- if .Values.overlay.enabled -}}
{{- .Values.overlay.image | default (printf "ghcr.io/marble-rnd/berth-tools:%s" .Chart.AppVersion) -}}
{{- end -}}
{{- end -}}

{{/* berth.sudoAllowed: "true" or "false": whether a class may ask for sudo. classes.C.sudo > defaults.sudo > deny. ("*" is the defaults, for a class
     the policy does not list.) */}}
{{- define "berth.sudoAllowed" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $v := (($p.defaults | default dict).sudo | default "deny") -}}
{{- if ne .class "*" -}}
{{- $c := get ($p.classes | default dict) .class | default dict -}}
{{- if $c.sudo -}}{{- $v = $c.sudo -}}{{- end -}}
{{- end -}}
{{- eq $v "allow" -}}
{{- end -}}

{{/* berth.images: policy.images as YAML, checked: a name, a reference, a default tier that is one of its tiers, and only tiers that exist. The
     scope-level `image` fields (defaults, classes, tiers) were removed with the shape that used them, so they fail here with what to do instead. */}}
{{- define "berth.images" -}}
{{- $p := .Values.policy | default dict -}}
{{- $tiers := include "berth.tiers" . | fromYaml -}}
{{- $m := deepCopy ($p.images | default dict) -}}
{{- $defs := $p.defaults | default dict -}}
{{- if $defs.image -}}{{- fail "policy.defaults.image was removed: define images under policy.images and name one with `berth up NAME`" -}}{{- end -}}
{{- range $c, $cs := ($p.classes | default dict) -}}
{{- if (default dict $cs).image -}}{{- fail (printf "policy.classes.%s.image was removed: define images under policy.images, and restrict a class with allowed_images" $c) -}}{{- end -}}
{{- end -}}
{{- range $name, $d := $m -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]*[a-z0-9])?$" $name) -}}{{- fail (printf "image name %q: use lower case letters, digits and '-'" $name) -}}{{- end -}}
{{- if not $d.image -}}{{- fail (printf "policy.images.%s needs image (the reference)" $name) -}}{{- end -}}
{{- if not $d.tiers -}}{{- fail (printf "policy.images.%s needs tiers (the tiers it is vetted for)" $name) -}}{{- end -}}
{{- if not (has $d.tier $d.tiers) -}}{{- fail (printf "policy.images.%s.tier %q (the default) must be one of its tiers: %s" $name ($d.tier | default "") (join ", " $d.tiers)) -}}{{- end -}}
{{- range $t := $d.tiers -}}
{{- if not (hasKey $tiers $t) -}}{{- fail (printf "policy.images.%s lists tier %q, which is not defined (tiers: %s)" $name $t (join ", " (keys $tiers | sortAlpha))) -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- toYaml $m -}}
{{- end -}}

{{/* berth.allowedImages: the image names a class may start, as a JSON list: classes.C.allowed_images > defaults.allowed_images > every image. */}}
{{- define "berth.allowedImages" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $defs := $p.defaults | default dict -}}
{{- $list := $defs.allowed_images | default (keys (include "berth.images" .root | fromYaml) | sortAlpha) -}}
{{- if ne .class "*" -}}
{{- $c := get ($p.classes | default dict) .class | default dict -}}
{{- if $c.allowed_images -}}{{- $list = $c.allowed_images -}}{{- end -}}
{{- end -}}
{{- $list | toJson -}}
{{- end -}}

{{/* berth.toolNames: the tools the toolbox image holds (keep in step with config.Tools; a Go test compares them). */}}
{{- define "berth.toolNames" -}}
{{- list "bash" "curl" "eks-auth" "git" "gh" "htop" "jq" "kubectl" "micro" "nano" "nvm" "rsync" "ssh" "uv" "vim" "yq" "zsh" | sortAlpha | toJson -}}
{{- end -}}

{{/* berth.toolboxImage: the berth-toolbox image when tools are on, "" when they are off. Tools are image volumes mounted into an overlay lease, so
     they need the overlay on, in volume mode. toolbox.image empty means the one released with this chart. */}}
{{- define "berth.toolboxImage" -}}
{{- if .Values.toolbox.enabled -}}
{{- if not .Values.overlay.enabled -}}{{- fail "toolbox.enabled needs overlay.enabled: tools are mounted into an overlay lease" -}}{{- end -}}
{{- if ne (.Values.overlay.mode | default "volume") "volume" -}}{{- fail "toolbox.enabled needs overlay.mode volume: tools are image volumes" -}}{{- end -}}
{{- .Values.toolbox.image | default (printf "ghcr.io/marble-rnd/berth-toolbox:%s" .Chart.AppVersion) -}}
{{- end -}}
{{- end -}}

{{/* berth.toolsAllowed: the tools a class may ask for, as a JSON list: classes.C.tools.allowed > defaults.tools.allowed > every tool. Names are checked. */}}
{{- define "berth.toolsAllowed" -}}
{{- $p := .root.Values.policy | default dict -}}
{{- $names := include "berth.toolNames" .root | fromJsonArray -}}
{{- $list := $names -}}
{{- $d := ($p.defaults | default dict).tools | default dict -}}
{{- if $d.allowed -}}{{- $list = $d.allowed -}}{{- end -}}
{{- if ne .class "*" -}}
{{- $c := (get ($p.classes | default dict) .class | default dict).tools | default dict -}}
{{- if $c.allowed -}}{{- $list = $c.allowed -}}{{- end -}}
{{- end -}}
{{- range $t := $list -}}{{- if not (has $t $names) -}}{{- fail (printf "policy tools: unknown tool %q (tools: %s)" $t (join ", " $names)) -}}{{- end -}}{{- end -}}
{{- $list | sortAlpha | toJson -}}
{{- end -}}
