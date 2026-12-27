{{- define "kubea-postgresql.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kubea-postgresql.parentFullname" -}}
{{- if .Values.global.fullnameOverride }}
{{- .Values.global.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else if contains "kubea" .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-kubea" .Release.Name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{- define "kubea-postgresql.boundedName" -}}
{{- $base := .base | default "" | trimPrefix "-" | trimSuffix "-" -}}
{{- $suffix := .suffix | default "" | trimPrefix "-" | trimSuffix "-" -}}
{{- $maxLen := int (.maxLen | default 63) -}}
{{- $full := ternary (printf "%s-%s" $base $suffix) $base (not (empty $suffix)) -}}
{{- if le (len $full) $maxLen -}}
{{- $full -}}
{{- else -}}
{{- $identity := .identity | default (printf "%s|%s" $base $suffix) -}}
{{- $hash := $identity | sha256sum | trunc 8 -}}
{{- $fixedLen := len $hash -}}
{{- if $suffix }}{{- $fixedLen = add $fixedLen (len $suffix) 1 }}{{- end -}}
{{- $avail := sub $maxLen (add $fixedLen 1) -}}
{{- $truncBase := "" -}}
{{- if gt $avail 0 -}}
{{- $truncBase = $base | trunc (int $avail) | trimSuffix "-" -}}
{{- end -}}
{{- $parts := list -}}
{{- if $truncBase }}{{- $parts = append $parts $truncBase }}{{- end -}}
{{- $parts = append $parts $hash -}}
{{- if $suffix }}{{- $parts = append $parts $suffix }}{{- end -}}
{{- join "-" $parts -}}
{{- end -}}
{{- end }}

{{- define "kubea-postgresql.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- include "kubea-postgresql.boundedName" (dict "base" .Values.fullnameOverride "suffix" "" "maxLen" 59) }}
{{- else }}
{{- include "kubea-postgresql.boundedName" (dict "base" (include "kubea-postgresql.parentFullname" .) "suffix" "postgresql" "maxLen" 59) }}
{{- end }}
{{- end }}

{{- define "kubea-postgresql.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kubea-postgresql.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kubea-postgresql.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "kubea-postgresql.labels" -}}
helm.sh/chart: {{ include "kubea-postgresql.chart" . }}
{{ include "kubea-postgresql.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: kubea
app.kubernetes.io/component: database
{{- end }}

{{- define "kubea-postgresql.secretName" -}}
{{- if .Values.global.existingSecret }}
{{- .Values.global.existingSecret }}
{{- else if .Values.auth.existingSecret }}
{{- .Values.auth.existingSecret }}
{{- else }}
{{- include "kubea-postgresql.boundedName" (dict "base" (include "kubea-postgresql.parentFullname" .) "suffix" "secrets" "maxLen" 63) }}
{{- end }}
{{- end }}

{{- define "kubea-postgresql.image" -}}
{{- $registry := .Values.global.imageRegistry | default .Values.image.registry -}}
{{- if $registry -}}
{{- printf "%s/%s:%s" ($registry | trimSuffix "/") .Values.image.repository .Values.image.tag -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag -}}
{{- end -}}
{{- end }}

{{- define "kubea-postgresql.imagePullSecrets" -}}
{{- $secrets := concat (.Values.global.imagePullSecrets | default list) (.Values.imagePullSecrets | default list) -}}
{{- if $secrets }}
imagePullSecrets:
{{- range $secrets }}
  {{- if kindIs "string" . }}
  - name: {{ . | quote }}
  {{- else }}
  - {{ . | toYaml | nindent 4 | trim }}
  {{- end }}
{{- end }}
{{- end }}
{{- end }}
