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
True (non-empty) when the HPA is active (enabled and able to scale above one pod).
*/}}
{{- define "voidllm.autoscaling" -}}
{{- if and .Values.autoscaling.enabled (gt (int .Values.autoscaling.maxReplicas) 1) -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when more than one replica can run.
*/}}
{{- define "voidllm.multiReplica" -}}
{{- if or (gt (int .Values.replicaCount) 1) (include "voidllm.autoscaling" .) -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when a Redis is configured: the in-cluster one or an external URL.
*/}}
{{- define "voidllm.hasRedis" -}}
{{- if or .Values.redis.enabled .Values.config.redis.url .Values.config.redis.urlFromSecret -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when the REDIS_URL secret entry supplies the Redis URL.
*/}}
{{- define "voidllm.redisURLFromSecret" -}}
{{- if or .Values.config.redis.url .Values.config.redis.urlFromSecret -}}true{{- end -}}
{{- end }}

{{/*
Validates value combinations and fails the render with a clear message.
*/}}
{{- define "voidllm.validate" -}}
{{- $auth := .Values.redis.auth | default dict -}}
{{- if and (include "voidllm.multiReplica" .) (not (include "voidllm.hasRedis" .)) (not .Values.allowPerInstanceLimits) -}}
{{- fail "replicaCount > 1 or autoscaling.enabled (with maxReplicas > 1) without Redis gives every pod its own rate limits and token budgets, so limits are enforced N times too loosely. Enable redis (redis.enabled=true or config.redis.url; Redis requires an Enterprise license), or set allowPerInstanceLimits=true to accept per-pod limits on purpose." -}}
{{- end -}}
{{- if and .Values.secrets.existingSecret .Values.config.redis.url -}}
{{- fail "config.redis.url cannot be combined with secrets.existingSecret: put REDIS_URL into your Secret and set config.redis.urlFromSecret=true." -}}
{{- end -}}
{{- if and .Values.config.redis.urlFromSecret (not .Values.secrets.existingSecret) -}}
{{- fail "config.redis.urlFromSecret=true requires secrets.existingSecret holding a REDIS_URL key." -}}
{{- end -}}
{{- if and .Values.config.redis.url (contains "${" .Values.config.redis.url) -}}
{{- fail "config.redis.url must be a complete URL without ${...} references: environment interpolation runs once over the config file, so references inside the stored URL are not expanded." -}}
{{- end -}}
{{- if and .Values.redis.enabled (not (include "voidllm.redisURLFromSecret" .)) (get $auth "enabled") -}}
{{- if and (not (get $auth "password")) (not (get $auth "existingSecret")) -}}
{{- fail "redis.auth.enabled=true needs a password source: set redis.auth.password or redis.auth.existingSecret (with existingSecretPasswordKey). The chart does not install Redis, so there is no generated Redis Secret to read." -}}
{{- end -}}
{{- if and (get $auth "password") (regexMatch `[@:/?#%"\\\s]` (toString (get $auth "password"))) -}}
{{- fail "redis.auth.password contains URL-unsafe characters (@ : / ? # % \" \\ or whitespace) and cannot be embedded in the Redis URL. Use a URL-safe password, or set the complete URL (with an encoded password) in config.redis.url." -}}
{{- end -}}
{{- if and (get $auth "password") .Values.secrets.existingSecret (not (get $auth "existingSecret")) -}}
{{- fail "redis.auth.password is stored in the chart-managed Secret, which is not created when secrets.existingSecret is set. Add the password to that Secret and set redis.auth.existingSecret and redis.auth.existingSecretPasswordKey." -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Secret name and key that hold the Redis password (in-cluster Redis with auth).
*/}}
{{- define "voidllm.redisSecretName" -}}
{{- $auth := .Values.redis.auth | default dict -}}
{{- if get $auth "existingSecret" -}}
{{ get $auth "existingSecret" }}
{{- else -}}
{{ include "voidllm.fullname" . }}
{{- end -}}
{{- end }}

{{- define "voidllm.redisSecretKey" -}}
{{- $auth := .Values.redis.auth | default dict -}}
{{- if get $auth "existingSecret" -}}
{{ get $auth "existingSecretPasswordKey" | default "redis-password" }}
{{- else -}}
REDIS_PASSWORD
{{- end -}}
{{- end }}

{{/*
Environment variable carrying the Redis password. Pass a dict with "root" and
"optional"; the migration Job marks it optional because it does not need it.
*/}}
{{- define "voidllm.redisEnv" -}}
{{- $root := .root -}}
{{- $auth := $root.Values.redis.auth | default dict -}}
{{- if and $root.Values.redis.enabled (get $auth "enabled") (not (include "voidllm.redisURLFromSecret" $root)) }}
- name: REDIS_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ include "voidllm.redisSecretName" $root }}
      key: {{ include "voidllm.redisSecretKey" $root }}
      {{- if .optional }}
      optional: true
      {{- end }}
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

{{/*
Renders "key: "value"" only when the value is non-empty, so empty values fall
back to the application defaults.
*/}}
{{- define "voidllm.kvq" -}}
{{- if .val }}{{ .key }}: {{ .val | quote }}{{- end }}
{{- end }}
