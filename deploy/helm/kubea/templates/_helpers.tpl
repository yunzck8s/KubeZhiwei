{{/*
Expand the name of the chart.
*/}}
{{- define "kubea.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "kubea.effectiveExistingSecret" -}}
{{- .Values.global.existingSecret | default .Values.secrets.existingSecret -}}
{{- end }}

{{- define "kubea.isMigrationOnly" -}}
{{- if and .Values.legacyMigration.enabled (.Values.legacyMigration.migrateOnly | default false) -}}
true
{{- end -}}
{{- end }}

{{- define "kubea.validateConfig" -}}
{{- $anySubchart := or .Values.postgresql.enabled .Values.valkey.enabled .Values.rustfs.enabled -}}
{{- $effectiveSecret := include "kubea.effectiveExistingSecret" . -}}
{{- if and (.Values.legacyMigration.migrateOnly | default false) (not .Values.legacyMigration.enabled) -}}
{{- fail "legacyMigration.migrateOnly=true requires legacyMigration.enabled=true" -}}
{{- end -}}
{{- if and (gt (int .Values.replicaCount) 1) (not .Values.ha.enabled) -}}
{{- fail "replicaCount > 1 requires ha.enabled=true (PostgreSQL + Valkey + KUBEA_SECRET_KEY)" -}}
{{- end -}}
{{- $sidecarHaEnabled := eq (include "kubea.sidecarHaEnabled" .) "true" -}}
{{- $sidecarAutoscaling := .Values.sidecar.autoscaling | default dict -}}
{{- $sidecarAutoscalingEnabled := ternary false $sidecarAutoscaling.enabled (kindIs "invalid" $sidecarAutoscaling.enabled) -}}
{{- $sidecarReplicaCount := int (ternary 1 .Values.sidecar.replicaCount (kindIs "invalid" .Values.sidecar.replicaCount)) -}}
{{- if and .Values.sidecar.enabled $sidecarHaEnabled -}}
  {{- if not .Values.ha.enabled -}}
    {{- fail "sidecar.ha.enabled=true requires ha.enabled=true (PostgreSQL + Valkey)" -}}
  {{- end -}}
  {{- $storage := .Values.sidecar.persistence | default dict -}}
  {{- if or (not $storage.enabled) (empty ($storage.existingClaim | default "" | trim)) -}}
    {{- fail "sidecar.ha.enabled=true requires sidecar.persistence.enabled=true and sidecar.persistence.existingClaim for a shared workspace and Claude transcripts" -}}
  {{- end -}}
  {{- if not (has "ReadWriteMany" ($storage.accessModes | default list)) -}}
    {{- fail "sidecar.ha.enabled=true requires ReadWriteMany in sidecar.persistence.accessModes" -}}
  {{- end -}}
{{- end -}}
{{- if and .Values.sidecar.enabled (or (gt $sidecarReplicaCount 1) $sidecarAutoscalingEnabled) (not $sidecarHaEnabled) -}}
{{- fail "sidecar.replicaCount > 1 or sidecar.autoscaling.enabled=true requires sidecar.ha.enabled=true (prevents RWO PVC multi-attach deadlock)" -}}
{{- end -}}
{{- if and .Values.sidecar.enabled $sidecarHaEnabled $sidecarAutoscalingEnabled -}}
  {{- $minRep := int (ternary 2 $sidecarAutoscaling.minReplicas (kindIs "invalid" $sidecarAutoscaling.minReplicas)) -}}
  {{- $maxRep := int (ternary 6 $sidecarAutoscaling.maxReplicas (kindIs "invalid" $sidecarAutoscaling.maxReplicas)) -}}
  {{- if gt $minRep $maxRep -}}
    {{- fail (printf "sidecar.autoscaling.minReplicas (%d) must not exceed maxReplicas (%d)" $minRep $maxRep) -}}
  {{- end -}}
{{- end -}}
{{- if and (not .Values.secrets.create) (empty $effectiveSecret) -}}
{{- fail "secrets.create=false requires global.existingSecret (or secrets.existingSecret when subcharts are disabled)." -}}
{{- end -}}
{{- if and $anySubchart .Values.nameOverride (ne .Values.nameOverride "kubea") -}}
{{- fail "When embedded subcharts (postgresql/valkey/rustfs) are enabled, top-level nameOverride is unsupported because subcharts derive Secret/Service names from kubea; use global.fullnameOverride instead." -}}
{{- end -}}
{{- if and $anySubchart .Values.fullnameOverride (ne .Values.fullnameOverride (.Values.global.fullnameOverride | default "")) -}}
{{- fail "When embedded subcharts (postgresql/valkey/rustfs) are enabled, set global.fullnameOverride instead of top-level fullnameOverride so subcharts share the same Secret and Service naming prefix." -}}
{{- end -}}
{{- if and $anySubchart (or (and .Values.postgresql.enabled .Values.postgresql.fullnameOverride) (and .Values.valkey.enabled .Values.valkey.fullnameOverride) (and .Values.rustfs.enabled .Values.rustfs.fullnameOverride)) -}}
{{- fail "When embedded subcharts are configured through parent Chart, override prefixes via global.fullnameOverride rather than subchart fullnameOverride." -}}
{{- end -}}
{{- if and $anySubchart .Values.secrets.existingSecret (ne .Values.secrets.existingSecret (.Values.global.existingSecret | default "")) -}}
{{- fail "When embedded subcharts (postgresql/valkey/rustfs) are enabled, set global.existingSecret instead of secrets.existingSecret so subcharts mount the same existing Secret." -}}
{{- end -}}
{{- if and $anySubchart (or (and .Values.postgresql.enabled ((.Values.postgresql.auth | default dict).existingSecret)) (and .Values.valkey.enabled ((.Values.valkey.auth | default dict).existingSecret)) (and .Values.rustfs.enabled ((.Values.rustfs.auth | default dict).existingSecret))) -}}
{{- fail "When embedded subcharts are configured through parent Chart, use global.existingSecret instead of subchart auth.existingSecret so parent and subcharts mount the same Secret." -}}
{{- end -}}
{{- if .Values.postgresql.enabled -}}
  {{- $parentPgKey := include "kubea.secretKey" (dict "Values" .Values "key" "pgPassword" "default" "KUBEA_PG_PASSWORD") -}}
  {{- $subPgKey := ((.Values.postgresql.auth | default dict).secretKey) | default "KUBEA_PG_PASSWORD" -}}
  {{- if ne $parentPgKey $subPgKey -}}
    {{- fail (printf "postgresql.auth.secretKey (%s) must match parent secrets.keyNames.pgPassword (%s)." $subPgKey $parentPgKey) -}}
  {{- end -}}
{{- end -}}
{{- if and .Values.valkey.enabled ((.Values.valkey.auth | default dict).enabled | default false) -}}
  {{- $parentVkKey := include "kubea.secretKey" (dict "Values" .Values "key" "valkeyPassword" "default" "KUBEA_VALKEY_PASSWORD") -}}
  {{- $subVkKey := ((.Values.valkey.auth | default dict).secretKey) | default "KUBEA_VALKEY_PASSWORD" -}}
  {{- if ne $parentVkKey $subVkKey -}}
    {{- fail (printf "valkey.auth.secretKey (%s) must match parent secrets.keyNames.valkeyPassword (%s)." $subVkKey $parentVkKey) -}}
  {{- end -}}
{{- end -}}
{{- if .Values.rustfs.enabled -}}
  {{- $parentAkKey := include "kubea.secretKey" (dict "Values" .Values "key" "s3AccessKey" "default" "KUBEA_S3_ACCESS_KEY") -}}
  {{- $subAkKey := ((.Values.rustfs.auth | default dict).accessKeySecretKey) | default "KUBEA_S3_ACCESS_KEY" -}}
  {{- $parentSkKey := include "kubea.secretKey" (dict "Values" .Values "key" "s3SecretKey" "default" "KUBEA_S3_SECRET_KEY") -}}
  {{- $subSkKey := ((.Values.rustfs.auth | default dict).secretKeySecretKey) | default "KUBEA_S3_SECRET_KEY" -}}
  {{- if or (ne $parentAkKey $subAkKey) (ne $parentSkKey $subSkKey) -}}
    {{- fail "rustfs.auth.{accessKeySecretKey,secretKeySecretKey} must match parent secrets.keyNames.{s3AccessKey,s3SecretKey}." -}}
  {{- end -}}
{{- end -}}
{{- end }}

{{- define "kubea.fullname" -}}
{{- if .Values.global.fullnameOverride }}
{{- .Values.global.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "kubea.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Selector labels for kubea server Pods.
*/}}
{{- define "kubea.selectorLabels" -}}
app: kubea
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: server
{{- end }}

{{/*
Selector labels for kubea-agent-sidecar Pods (disjoint from server Pods).
*/}}
{{- define "kubea.sidecarSelectorLabels" -}}
app: kubea-agent-sidecar
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: agent-sidecar
{{- end }}

{{/*
Common labels for server and shared resources.
NOTE: app=kubea, app.kubernetes.io/name=kubea, app.kubernetes.io/part-of=kubea are
mandatory for KubeZhiwei Go backend self-protection (crd_service.go / apply_service.go).
*/}}
{{- define "kubea.labels" -}}
app: kubea
app.kubernetes.io/name: kubea
app.kubernetes.io/part-of: kubea
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ include "kubea.chart" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
{{- if .Values.global.commonLabels }}
{{- $extra := omit .Values.global.commonLabels "app" "app.kubernetes.io/name" "app.kubernetes.io/part-of" "app.kubernetes.io/instance" "app.kubernetes.io/managed-by" "app.kubernetes.io/component" "helm.sh/chart" "app.kubernetes.io/version" }}
{{- if $extra }}
{{ toYaml $extra }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels for kubea-agent-sidecar resources.
Preserves app.kubernetes.io/name=kubea and app.kubernetes.io/part-of=kubea for self-protection.
*/}}
{{- define "kubea.sidecarLabels" -}}
app: kubea-agent-sidecar
app.kubernetes.io/name: kubea
app.kubernetes.io/part-of: kubea
app.kubernetes.io/component: agent-sidecar
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ include "kubea.chart" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
{{- if .Values.global.commonLabels }}
{{- $extra := omit .Values.global.commonLabels "app" "app.kubernetes.io/name" "app.kubernetes.io/part-of" "app.kubernetes.io/instance" "app.kubernetes.io/managed-by" "app.kubernetes.io/component" "helm.sh/chart" "app.kubernetes.io/version" }}
{{- if $extra }}
{{ toYaml $extra }}
{{- end }}
{{- end }}
{{- end }}

{{/*
ClusterIP Service name
*/}}
{{- define "kubea.serviceName" -}}
{{- if .Values.service.name }}
{{- .Values.service.name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- include "kubea.fullname" . }}
{{- end }}
{{- end }}

{{/*
Bounded deterministic name builder shared by parent and subcharts (keeps suffix intact + 8-char SHA-256 on overflow)
Params: dict "base" "..." "suffix" "..." "maxLen" 63
*/}}
{{- define "kubea.boundedName" -}}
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

{{/*
Headless Service name
*/}}
{{- define "kubea.headlessServiceName" -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "headless" "maxLen" 63) }}
{{- end }}

{{/*
External Service name (NodePort / LoadBalancer)
*/}}
{{- define "kubea.externalServiceName" -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.serviceName" .) "suffix" "external" "maxLen" 63) }}
{{- end }}

{{/*
Decoupled Sidecar resource fullname & Service name
*/}}
{{- define "kubea.sidecarFullname" -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "agent-sidecar" "maxLen" 63) }}
{{- end }}

{{- define "kubea.sidecarServiceName" -}}
{{- if .Values.sidecar.service.name }}
{{- .Values.sidecar.service.name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- include "kubea.sidecarFullname" . }}
{{- end }}
{{- end }}

{{/*
Internal URL used by kubea-server to reach agent-sidecar
*/}}
{{- define "kubea.sidecarUrl" -}}
{{- if .Values.sidecar.enabled -}}
{{- if .Values.sidecar.externalUrl -}}
{{- .Values.sidecar.externalUrl -}}
{{- else -}}
{{- printf "http://%s:%v" (include "kubea.sidecarServiceName" .) .Values.sidecar.port -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Server ServiceAccount name
*/}}
{{- define "kubea.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kubea.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Sidecar ServiceAccount name
*/}}
{{- define "kubea.sidecarServiceAccountName" -}}
{{- if .Values.sidecar.serviceAccount.create }}
{{- if .Values.sidecar.serviceAccount.name }}
{{- .Values.sidecar.serviceAccount.name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-sidecar" (include "kubea.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- else }}
{{- default "default" .Values.sidecar.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Scoped name builder with deterministic 8-char SHA-256 suffix when exceeding 63 chars,
preserving prefix and suffix so distinct roles/resources never collide on truncation.
Params: dict "prefix" "..." "base" "..." "suffix" "..." "identity" "..."
*/}}
{{- define "kubea.scopedName" -}}
{{- $prefix := .prefix | default "" | trimSuffix "-" -}}
{{- $base := .base | default "" | trimPrefix "-" | trimSuffix "-" -}}
{{- $suffix := .suffix | default "" | trimPrefix "-" | trimSuffix "-" -}}
{{- $identity := .identity | default (printf "%s|%s|%s" $prefix $base $suffix) -}}
{{- $parts := list -}}
{{- if $prefix }}{{- $parts = append $parts $prefix }}{{- end -}}
{{- if $base }}{{- $parts = append $parts $base }}{{- end -}}
{{- if $suffix }}{{- $parts = append $parts $suffix }}{{- end -}}
{{- $full := join "-" $parts -}}
{{- if le (len $full) 63 -}}
{{- $full -}}
{{- else -}}
{{- $hash := $identity | sha256sum | trunc 8 -}}
{{- $fixedLen := len $hash -}}
{{- if $prefix }}{{- $fixedLen = add $fixedLen (len $prefix) 1 }}{{- end -}}
{{- if $suffix }}{{- $fixedLen = add $fixedLen (len $suffix) 1 }}{{- end -}}
{{- $avail := sub 63 (add $fixedLen 1) -}}
{{- $truncBase := "" -}}
{{- if gt $avail 0 -}}
{{- $truncBase = $base | trunc (int $avail) | trimSuffix "-" -}}
{{- end -}}
{{- $out := list -}}
{{- if $prefix }}{{- $out = append $out $prefix }}{{- end -}}
{{- if $truncBase }}{{- $out = append $out $truncBase }}{{- end -}}
{{- $out = append $out $hash -}}
{{- if $suffix }}{{- $out = append $out $suffix }}{{- end -}}
{{- join "-" $out -}}
{{- end -}}
{{- end }}

{{/*
Cluster-scoped RBAC names prefixed with .Release.Namespace to isolate multi-namespace installs
*/}}
{{- define "kubea.clusterRoleName" -}}
{{- if .Values.rbac.clusterRoleNameOverride }}
{{- .Values.rbac.clusterRoleNameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- include "kubea.scopedName" (dict "base" (printf "%s-%s" .Release.Namespace (include "kubea.fullname" .)) "identity" (printf "%s|%s|server" .Release.Namespace .Release.Name)) }}
{{- end }}
{{- end }}

{{- define "kubea.sidecarClusterRoleName" -}}
{{- if .Values.rbac.sidecarClusterRoleNameOverride }}
{{- .Values.rbac.sidecarClusterRoleNameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- include "kubea.scopedName" (dict "base" (printf "%s-%s" .Release.Namespace (include "kubea.fullname" .)) "suffix" "sidecar-readonly" "identity" (printf "%s|%s|sidecar-readonly" .Release.Namespace .Release.Name)) }}
{{- end }}
{{- end }}

{{- define "kubea.sidecarClusterRoleBindingName" -}}
{{- if .Values.rbac.sidecarClusterRoleNameOverride }}
{{- include "kubea.scopedName" (dict "base" (.Values.rbac.sidecarClusterRoleNameOverride | trimSuffix "-") "suffix" "binding" "identity" (printf "%s|%s|sidecar-ro-binding" .Release.Namespace .Release.Name)) }}
{{- else }}
{{- $full := printf "%s-%s-sidecar-readonly-binding" .Release.Namespace (include "kubea.fullname" .) -}}
{{- if le (len $full) 63 }}
{{- $full }}
{{- else }}
{{- include "kubea.scopedName" (dict "base" (printf "%s-%s" .Release.Namespace (include "kubea.fullname" .)) "suffix" "sidecar-ro-binding" "identity" (printf "%s|%s|sidecar-ro-binding" .Release.Namespace .Release.Name)) }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Release-isolated OOM MutatingWebhookConfiguration name (preserves "zz-" ordering prefix)
*/}}
{{- define "kubea.oomWebhookConfigName" -}}
{{- if .Values.features.oomAutoDump.webhook.webhookConfigName }}
{{- .Values.features.oomAutoDump.webhook.webhookConfigName }}
{{- else }}
{{- include "kubea.scopedName" (dict "prefix" "zz" "base" (printf "%s-%s" .Release.Namespace (include "kubea.fullname" .)) "suffix" "oom-injector" "identity" (printf "%s|%s|oom-injector" .Release.Namespace .Release.Name)) }}
{{- end }}
{{- end }}

{{/*
Secret name
*/}}
{{- define "kubea.secretName" -}}
{{- $existing := include "kubea.effectiveExistingSecret" . -}}
{{- if $existing }}
{{- $existing }}
{{- else }}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "secrets" "maxLen" 63) }}
{{- end }}
{{- end }}

{{- define "kubea.postgresqlHost" -}}
{{- if .Values.postgresql.enabled -}}
{{- if .Values.postgresql.fullnameOverride -}}
{{- include "kubea.boundedName" (dict "base" .Values.postgresql.fullnameOverride "suffix" "" "maxLen" 59) -}}
{{- else -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "postgresql" "maxLen" 59) -}}
{{- end -}}
{{- else -}}
{{- ((.Values.postgresql.external | default dict).host) | default "" -}}
{{- end -}}
{{- end }}

{{- define "kubea.postgresqlPort" -}}
{{- if .Values.postgresql.enabled -}}
{{- ((.Values.postgresql.service | default dict).port) | default 5432 -}}
{{- else -}}
{{- ((.Values.postgresql.external | default dict).port) | default 5432 -}}
{{- end -}}
{{- end }}

{{- define "kubea.valkeyFullname" -}}
{{- if .Values.valkey.fullnameOverride -}}
{{- include "kubea.boundedName" (dict "base" .Values.valkey.fullnameOverride "suffix" "" "maxLen" 59) -}}
{{- else -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "valkey" "maxLen" 59) -}}
{{- end -}}
{{- end }}

{{- define "kubea.valkeySentinelName" -}}
{{- if .Values.valkey.fullnameOverride -}}
{{- include "kubea.boundedName" (dict "base" .Values.valkey.fullnameOverride "suffix" "sentinel" "maxLen" 59) -}}
{{- else -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "valkey-sentinel" "maxLen" 59) -}}
{{- end -}}
{{- end }}

{{- define "kubea.valkeySentinelHeadlessName" -}}
{{- if .Values.valkey.fullnameOverride -}}
{{- include "kubea.boundedName" (dict "base" .Values.valkey.fullnameOverride "suffix" "sentinel-headless" "maxLen" 63) -}}
{{- else -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "valkey-sentinel-headless" "maxLen" 63) -}}
{{- end -}}
{{- end }}

{{- define "kubea.valkeyEffectiveMode" -}}
{{- if .Values.valkey.enabled -}}
{{- if eq ((.Values.valkey.mode) | default "standalone") "sentinel" -}}sentinel{{- else -}}standalone{{- end -}}
{{- else -}}
{{- ((.Values.valkey.external | default dict).mode) | default "auto" -}}
{{- end -}}
{{- end }}

{{- define "kubea.rustfsEndpoint" -}}
{{- if .Values.integrations.minio.endpoint -}}
{{- .Values.integrations.minio.endpoint -}}
{{- else if .Values.rustfs.enabled -}}
{{- $rf := "" -}}
{{- if .Values.rustfs.fullnameOverride -}}
{{- $rf = include "kubea.boundedName" (dict "base" .Values.rustfs.fullnameOverride "suffix" "" "maxLen" 59) -}}
{{- else -}}
{{- $rf = include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "rustfs" "maxLen" 59) -}}
{{- end -}}
{{- $port := ((.Values.rustfs.service | default dict).apiPort) | default 9000 -}}
{{- printf "%s:%v" $rf $port -}}
{{- end -}}
{{- end }}

{{- define "kubea.waitForDepsTargets" -}}
{{- $targets := list -}}
{{- $pgHost := include "kubea.postgresqlHost" . -}}
{{- if $pgHost -}}
  {{- $targets = append $targets (printf "%s:%v" $pgHost (include "kubea.postgresqlPort" .)) -}}
{{- end -}}
{{- if .Values.valkey.enabled -}}
  {{- if eq (.Values.valkey.mode | default "standalone") "sentinel" -}}
    {{- $sPort := ((.Values.valkey.sentinel | default dict).port) | default 26379 -}}
    {{- $targets = append $targets (printf "%s:%v" (include "kubea.valkeySentinelName" .) $sPort) -}}
  {{- else -}}
    {{- $vf := include "kubea.valkeyFullname" . -}}
    {{- $vPort := ((.Values.valkey.service | default dict).port) | default 6379 -}}
    {{- $targets = append $targets (printf "%s:%v" $vf $vPort) -}}
  {{- end -}}
{{- end -}}
{{- join " " $targets -}}
{{- end }}

{{/*
PVC name
*/}}
{{- define "kubea.pvcName" -}}
{{- if .Values.persistence.existingClaim }}
{{- .Values.persistence.existingClaim }}
{{- else }}
{{- include "kubea.scopedName" (dict "base" (include "kubea.fullname" .) "suffix" "data" "identity" (printf "%s|%s|data" .Release.Namespace .Release.Name)) }}
{{- end }}
{{- end }}

{{/*
ConfigMap name
*/}}
{{- define "kubea.configMapName" -}}
{{- include "kubea.boundedName" (dict "base" (include "kubea.fullname" .) "suffix" "config" "maxLen" 63) }}
{{- end }}

{{/*
Container image resolver: (dict "global" .Values.global "image" .Values.server.image "defaultTag" .Chart.AppVersion)
*/}}
{{- define "kubea.image" -}}
{{- $registry := .global.imageRegistry | default .image.registry | default "" | trimSuffix "/" -}}
{{- $tag := .image.tag | default .defaultTag -}}
{{- if $registry -}}
{{- printf "%s/%s:%s" $registry .image.repository $tag -}}
{{- else -}}
{{- printf "%s:%s" .image.repository $tag -}}
{{- end -}}
{{- end }}

{{/*
Resolve Secret key name from .Values.secrets.keyNames: (dict "Values" .Values "key" "<logicalKey>" "default" "<ENV_NAME>")
*/}}
{{- define "kubea.secretKey" -}}
{{- $keyNames := .Values.secrets.keyNames | default dict -}}
{{- index $keyNames .key | default .default -}}
{{- end }}

{{/*
Whether kubea-server mounts the data PVC directly ("true" in standalone non-HA mode when persistence.enabled is true)
*/}}
{{- define "kubea.serverMountsPvc" -}}
{{- if and .Values.persistence.enabled (not .Values.ha.enabled) -}}
true
{{- end -}}
{{- end }}

{{/*
Whether agent-sidecar shares the server PVC ("true" for standalone RWX or HA with persistence.existingClaim and no dedicated sidecar existingClaim)
*/}}
{{- define "kubea.sidecarSharesServerPvc" -}}
{{- $sidecarPersistence := .Values.sidecar.persistence | default dict -}}
{{- $sidecarEnabled := $sidecarPersistence.enabled | default false -}}
{{- $sidecarExisting := $sidecarPersistence.existingClaim | default "" -}}
{{- if and $sidecarEnabled (empty $sidecarExisting) -}}
  {{- if and (not .Values.ha.enabled) .Values.persistence.enabled (has "ReadWriteMany" .Values.persistence.accessModes) -}}
true
  {{- else if and .Values.ha.enabled .Values.persistence.enabled (not (empty .Values.persistence.existingClaim)) -}}
true
  {{- end -}}
{{- end -}}
{{- end }}

{{/*
Whether sidecar HA mode is enabled ("true" when sidecar.ha.enabled is true)
*/}}
{{- define "kubea.sidecarHaEnabled" -}}
{{- $sidecarHa := .Values.sidecar.ha | default dict -}}
{{- if ternary false $sidecarHa.enabled (kindIs "invalid" $sidecarHa.enabled) -}}
true
{{- end -}}
{{- end }}

{{/*
Both single-replica and HA sidecars persist their workspace and Claude data on a PVC.
*/}}
{{- define "kubea.sidecarMountsPvc" -}}
{{- $sidecarPersistence := .Values.sidecar.persistence | default dict -}}
{{- if and .Values.sidecar.enabled ($sidecarPersistence.enabled | default false) -}}
true
{{- end -}}
{{- end }}

{{/*
PVC name mounted by agent-sidecar
*/}}
{{- define "kubea.sidecarPvcName" -}}
{{- $sidecarPersistence := .Values.sidecar.persistence | default dict -}}
{{- if $sidecarPersistence.existingClaim -}}
{{- $sidecarPersistence.existingClaim }}
{{- else if eq (include "kubea.sidecarSharesServerPvc" .) "true" -}}
{{- include "kubea.pvcName" . }}
{{- else -}}
{{- include "kubea.scopedName" (dict "base" (include "kubea.fullname" .) "suffix" "sidecar-data" "identity" (printf "%s|%s|sidecar-data" .Release.Namespace .Release.Name)) }}
{{- end -}}
{{- end }}

{{/*
Resolve server Deployment updateStrategy.type ("auto" -> Recreate only when server mounts ReadWriteOnce PVC, else RollingUpdate)
*/}}
{{- define "kubea.updateStrategyType" -}}
{{- if eq .Values.updateStrategy.type "auto" -}}
{{- if and (eq (include "kubea.serverMountsPvc" .) "true") (has "ReadWriteOnce" .Values.persistence.accessModes) -}}
Recreate
{{- else -}}
RollingUpdate
{{- end -}}
{{- else -}}
{{- .Values.updateStrategy.type -}}
{{- end -}}
{{- end }}

{{/*
Resolve sidecar Deployment updateStrategy.type (forced RollingUpdate in sidecar HA mode; "auto" -> Recreate when mounted PVC uses ReadWriteOnce, else RollingUpdate)
*/}}
{{- define "kubea.sidecarUpdateStrategyType" -}}
{{- if eq (include "kubea.sidecarHaEnabled" .) "true" -}}
RollingUpdate
{{- else -}}
{{- $t := .Values.sidecar.updateStrategy.type | default "auto" -}}
{{- if eq $t "auto" -}}
{{- $sidecarPersistence := .Values.sidecar.persistence | default dict -}}
{{- $modes := ternary .Values.persistence.accessModes ($sidecarPersistence.accessModes | default (list "ReadWriteOnce")) (eq (include "kubea.sidecarSharesServerPvc" .) "true") -}}
{{- if and (eq (include "kubea.sidecarMountsPvc" .) "true") (has "ReadWriteOnce" $modes) -}}
Recreate
{{- else -}}
RollingUpdate
{{- end -}}
{{- else -}}
{{- $t -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Checksum of all chart-managed Secret input sources
*/}}
{{- define "kubea.secretInputsChecksum" -}}
{{- dict "secrets" .Values.secrets "notifiers" .Values.integrations.notifiers | toJson | sha256sum -}}
{{- end }}
