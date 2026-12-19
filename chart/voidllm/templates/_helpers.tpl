{{/*
Expand the name of the chart.
*/}}
{{- define "voidllm.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "voidllm.fullname" -}}
{{- if .Values.fullnameOverride }}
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
{{- define "voidllm.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "voidllm.labels" -}}
helm.sh/chart: {{ include "voidllm.chart" . }}
{{ include "voidllm.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "voidllm.selectorLabels" -}}
app.kubernetes.io/name: {{ include "voidllm.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
ServiceAccount name.
*/}}
{{- define "voidllm.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "voidllm.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Name of the Secret holding the VoidLLM environment (existing or chart-managed).
*/}}
{{- define "voidllm.secretName" -}}
{{- default (include "voidllm.fullname" .) .Values.secrets.existingSecret }}
{{- end }}

{{/*
Container image reference. A digest takes precedence over the tag.
*/}}
{{- define "voidllm.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end }}

{{/*
True (non-empty) when more than one replica can run.
*/}}
{{- define "voidllm.multiReplica" -}}
{{- if or (gt (int .Values.replicaCount) 1) .Values.autoscaling.enabled -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when a Redis is configured, either the in-cluster one or an external URL.
*/}}
{{- define "voidllm.hasRedis" -}}
{{- if or .Values.redis.enabled .Values.config.redis.url -}}true{{- end -}}
{{- end }}

{{/*
Fails the render when several replicas would run without Redis.
*/}}
{{- define "voidllm.validate" -}}
{{- if and (include "voidllm.multiReplica" .) (not (include "voidllm.hasRedis" .)) (not .Values.allowPerInstanceLimits) -}}
{{- fail "replicaCount > 1 or autoscaling.enabled without Redis gives every pod its own rate limits and token budgets, so limits are enforced N times too loosely. Enable redis (redis.enabled=true or config.redis.url; Redis requires an Enterprise license), or set allowPerInstanceLimits=true to accept per-pod limits on purpose." -}}
{{- end -}}
{{- if and .Values.redis.enabled .Values.redis.auth.enabled .Values.redis.auth.password .Values.secrets.existingSecret (not .Values.redis.auth.existingSecret) -}}
{{- fail "redis.auth.password is stored in the chart-managed Secret, which is not created when secrets.existingSecret is set. Add REDIS_PASSWORD to that Secret and set redis.auth.existingSecret to its name with redis.auth.existingSecretPasswordKey=REDIS_PASSWORD." -}}
{{- end -}}
{{- end }}

{{/*
Secret name and key that hold the Redis password.
*/}}
{{- define "voidllm.redisSecretName" -}}
{{- if .Values.redis.auth.existingSecret -}}
{{ .Values.redis.auth.existingSecret }}
{{- else if .Values.redis.auth.password -}}
{{ include "voidllm.fullname" . }}
{{- else -}}
{{ include "voidllm.fullname" . }}-redis
{{- end -}}
{{- end }}

{{- define "voidllm.redisSecretKey" -}}
{{- if .Values.redis.auth.existingSecret -}}
{{ .Values.redis.auth.existingSecretPasswordKey | default "redis-password" }}
{{- else if .Values.redis.auth.password -}}
REDIS_PASSWORD
{{- else -}}
redis-password
{{- end -}}
{{- end }}

{{/*
Environment variable carrying the Redis password (only with in-cluster Redis auth).
*/}}
{{- define "voidllm.redisEnv" -}}
{{- if and .Values.redis.enabled .Values.redis.auth.enabled }}
- name: REDIS_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ include "voidllm.redisSecretName" . }}
      key: {{ include "voidllm.redisSecretKey" . }}
{{- end }}
{{- end }}

{{/*
Pod-level settings shared by the Deployment and the migration Job.
*/}}
{{- define "voidllm.podCommon" -}}
automountServiceAccountToken: false
{{- with .Values.priorityClassName }}
priorityClassName: {{ . | quote }}
{{- end }}
{{- end }}
