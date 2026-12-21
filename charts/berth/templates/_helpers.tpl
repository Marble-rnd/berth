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
{{- $list := $defs.allowed_tiers | default (keys .root.Values.tiers | sortAlpha) -}}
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
