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
True (non-empty) when a boolean value is on. A boolean given as a string
(--set-string, or quotes in a values file) counts by its word: "false" is off.
Every template tests booleans with this, except
config.settings.sso.allowMissingEmailVerified, which has
voidllm.ssoAllowMissingEmailVerified.
*/}}
{{- define "voidllm.on" -}}
{{- if and . (ne (lower (toString .)) "false") -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when config.settings.sso.allowMissingEmailVerified is on. It
relaxes a sign-in check, so unlike voidllm.on only true turns it on and anything
that is neither true, false nor empty stops the render. The message must not
hold the value.
*/}}
{{- define "voidllm.ssoAllowMissingEmailVerified" -}}
{{- $value := .Values.config.settings.sso.allowMissingEmailVerified -}}
{{- if not (kindIs "invalid" $value) -}}
{{- $word := "other" -}}
{{- if or (kindIs "bool" $value) (kindIs "string" $value) -}}
{{- $word = lower (toString $value) -}}
{{- end -}}
{{- if eq $word "true" -}}
true
{{- else if not (has $word (list "false" "")) -}}
{{- fail "config.settings.sso.allowMissingEmailVerified must be true or false" -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
ServiceAccount name.
*/}}
{{- define "voidllm.serviceAccountName" -}}
{{- if include "voidllm.on" .Values.serviceAccount.create }}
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
{{- if and (include "voidllm.on" .Values.autoscaling.enabled) (gt (int .Values.autoscaling.maxReplicas) 1) -}}true{{- end -}}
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
{{- if or (include "voidllm.on" .Values.redis.enabled) .Values.config.redis.url (include "voidllm.on" .Values.config.redis.urlFromSecret) -}}true{{- end -}}
{{- end }}

{{/*
True (non-empty) when the REDIS_URL secret entry supplies the Redis URL.
*/}}
{{- define "voidllm.redisURLFromSecret" -}}
{{- if or .Values.config.redis.url (include "voidllm.on" .Values.config.redis.urlFromSecret) -}}true{{- end -}}
{{- end }}

{{/*
Validates value combinations and fails the render with a clear message.
*/}}
{{- define "voidllm.validate" -}}
{{- include "voidllm.validateNER" . -}}
{{- /* Earlier versions treated the string "false" as on for these two. Reading
      it as off now would start VoidLLM with an empty database. */ -}}
{{- if and (kindIs "string" .Values.persistence.enabled) (eq (lower (toString .Values.persistence.enabled)) "false") -}}
{{- fail "persistence.enabled is the string \"false\", which earlier versions of this chart treated as on. Set a real false (--set, without quotes) to run without a volume, or true to keep the data." -}}
{{- end -}}
{{- if and (kindIs "string" .Values.postgresql.enabled) (eq (lower (toString .Values.postgresql.enabled)) "false") -}}
{{- fail "postgresql.enabled is the string \"false\", which earlier versions of this chart treated as on. Set a real false (--set, without quotes) to use config.database, or true to keep this PostgreSQL." -}}
{{- end -}}
{{- $auth := .Values.redis.auth | default dict -}}
{{- if and (include "voidllm.multiReplica" .) (not (include "voidllm.hasRedis" .)) (not (include "voidllm.on" .Values.allowPerInstanceLimits)) -}}
{{- fail "replicaCount > 1 or autoscaling.enabled (with maxReplicas > 1) without Redis gives every pod its own rate limits and token budgets, so limits are enforced N times too loosely. Enable redis (redis.enabled=true or config.redis.url; Redis requires an Enterprise license), or set allowPerInstanceLimits=true to accept per-pod limits on purpose." -}}
{{- end -}}
{{- if and .Values.secrets.existingSecret .Values.config.redis.url -}}
{{- fail "config.redis.url cannot be combined with secrets.existingSecret: put REDIS_URL into your Secret and set config.redis.urlFromSecret=true." -}}
{{- end -}}
{{- if and (include "voidllm.on" .Values.config.redis.urlFromSecret) (not .Values.secrets.existingSecret) -}}
{{- fail "config.redis.urlFromSecret=true requires secrets.existingSecret holding a REDIS_URL key." -}}
{{- end -}}
{{- if and .Values.config.redis.url (contains "${" .Values.config.redis.url) -}}
{{- fail "config.redis.url must be a complete URL without ${...} references: environment interpolation runs once over the config file, so references inside the stored URL are not expanded." -}}
{{- end -}}
{{- if and (include "voidllm.on" .Values.redis.enabled) (not (include "voidllm.redisURLFromSecret" .)) (include "voidllm.on" (get $auth "enabled")) -}}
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
{{- if and (include "voidllm.on" $root.Values.redis.enabled) (include "voidllm.on" (get $auth "enabled")) (not (include "voidllm.redisURLFromSecret" $root)) }}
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

{{/*
pii.ner.mode: disabled, sidecar or remote. Values without the key count as
disabled.
*/}}
{{- define "voidllm.nerMode" -}}
{{- $ner := get (.Values.pii | default dict) "ner" | default dict -}}
{{- get $ner "mode" | default "disabled" -}}
{{- end }}

{{- define "voidllm.validateNER" -}}
{{- $mode := include "voidllm.nerMode" . -}}
{{- if not (has $mode (list "disabled" "sidecar" "remote")) -}}
{{- fail (printf "pii.ner.mode must be disabled, sidecar or remote, got %q." $mode) -}}
{{- end -}}
{{- if ne $mode "disabled" -}}
{{- $ner := .Values.pii.ner -}}
{{- if not .Values.secrets.existingSecret -}}
{{- $token := toString (.Values.secrets.nerToken | default "") -}}
{{- if not $token -}}
{{- fail (printf "pii.ner.mode=%s needs a token shared with the helper: set secrets.nerToken (openssl rand -hex 32), or put VOIDLLM_NER_TOKEN into secrets.existingSecret." $mode) -}}
{{- end -}}
{{- if not (regexMatch `^[!-&(-~]{32,}$` $token) -}}
{{- fail "secrets.nerToken must be at least 32 printable ASCII characters without spaces and single quotes (openssl rand -hex 32)." -}}
{{- end -}}
{{- end -}}
{{- if and $ner.model $ner.modelSha256 -}}
{{- fail "pii.ner.model and pii.ner.modelSha256 are exclusive: set the catalog model or the hash of your own model." -}}
{{- end -}}
{{- if and $ner.modelSha256 (not (regexMatch `^[0-9a-f]{64}$` (toString $ner.modelSha256))) -}}
{{- fail "pii.ner.modelSha256 must be 64 lowercase hex characters." -}}
{{- end -}}
{{- if eq $mode "sidecar" -}}
{{- $sidecar := $ner.sidecar | default dict -}}
{{- if not (get ($sidecar.image | default dict) "repository") -}}
{{- fail "pii.ner.sidecar.image.repository is not set. helm upgrade --reuse-values leaves out the defaults of new chart values: use --reset-then-reuse-values." -}}
{{- end -}}
{{- $device := get $sidecar "device" | default "cpu" -}}
{{- if not (has $device (list "cpu" "cuda")) -}}
{{- fail (printf "pii.ner.sidecar.device must be cpu or cuda, got %q." $device) -}}
{{- end -}}
{{- if eq $device "cuda" -}}
{{- /* A quantized model loads on a GPU but runs partly on the CPU, so the helper refuses it. */ -}}
{{- if not (or $ner.model $ner.modelSha256) -}}
{{- fail "pii.ner.sidecar.device=cuda needs a model that is not quantized, and the default model is (INT8): set pii.ner.model=gliner-multi-pii-v1, or pii.ner.modelSha256 for your own model." -}}
{{- end -}}
{{- if has (toString $ner.model) (include "voidllm.nerQuantizedModels" . | fromJsonArray) -}}
{{- fail (printf "pii.ner.sidecar.device=cuda cannot be used with pii.ner.model=%s, which is quantized (INT8) and would run partly on the CPU: set pii.ner.model=gliner-multi-pii-v1." $ner.model) -}}
{{- end -}}
{{- end -}}
{{- /* extraEnv comes after the variables of the chart and the later entry wins, so it must not say something else. */ -}}
{{- range $sidecar.extraEnv -}}
{{- if . -}}
{{- $name := toString .name -}}
{{- $value := toString (get . "value" | default "") -}}
{{- $from := not (empty (get . "valueFrom")) -}}
{{- if and (eq $name "VOIDLLM_NER_DEVICE") (or $from (ne ($value | default "cpu") $device) (and (eq $device "cuda") (ne $value "cuda"))) -}}
{{- fail (printf "pii.ner.sidecar.extraEnv sets VOIDLLM_NER_DEVICE against pii.ner.sidecar.device=%s: set pii.ner.sidecar.device only." $device) -}}
{{- end -}}
{{- if and (eq $name "VOIDLLM_NER_GPU_ID") (ne $device "cuda") (or $from $value) -}}
{{- fail "pii.ner.sidecar.extraEnv sets VOIDLLM_NER_GPU_ID, which needs pii.ner.sidecar.device=cuda." -}}
{{- end -}}
{{- if eq $name "VOIDLLM_NER_TOKEN" -}}
{{- fail "pii.ner.sidecar.extraEnv must not set VOIDLLM_NER_TOKEN: VoidLLM and the helper share it, set secrets.nerToken or secrets.existingSecret." -}}
{{- end -}}
{{- if and (eq $name "VOIDLLM_NER_SOCKET") (or $from (ne $value (include "voidllm.nerSocket" $))) -}}
{{- fail "pii.ner.sidecar.extraEnv must not set VOIDLLM_NER_SOCKET: VoidLLM looks for the helper on the socket of the chart." -}}
{{- end -}}
{{- /* The helper takes an empty value as unset: an empty model is its default model. */ -}}
{{- $expected := toString ($ner.model | default "distilbert-multilingual-ner-int8") -}}
{{- if and (eq $name "VOIDLLM_NER_MODEL") (or $from (and $value (or $ner.modelSha256 (ne $value $expected))) (and (not $value) (ne $expected "distilbert-multilingual-ner-int8"))) -}}
{{- fail "pii.ner.sidecar.extraEnv sets VOIDLLM_NER_MODEL to another model than VoidLLM expects: set pii.ner.model only." -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if and (include "voidllm.on" (get ($sidecar.persistence | default dict) "enabled")) (include "voidllm.multiReplica" .) -}}
{{- fail "pii.ner.sidecar.persistence cannot be used with replicaCount > 1 or autoscaling: the data directory of a helper belongs to that helper alone." -}}
{{- end -}}
{{- else -}}
{{- $remote := $ner.remote | default dict -}}
{{- $url := toString ($remote.url | default "") -}}
{{- if not (regexMatch `^https://(\[[0-9a-fA-F:.]+\]|[^/?#@\s'":\[\]]+)(:[0-9]{1,5})?(/[^?#\s'"]*)?$` $url) -}}
{{- fail "pii.ner.mode=remote needs pii.ner.remote.url: an https URL without user info, query or fragment." -}}
{{- end -}}
{{- $port := include "voidllm.nerURLPort" . | atoi -}}
{{- if or (lt $port 1) (gt $port 65535) -}}
{{- fail "pii.ner.remote.url: the port must be between 1 and 65535." -}}
{{- end -}}
{{- $ca := $remote.ca | default dict -}}
{{- if and $ca.secretName $ca.configMapName -}}
{{- fail "set only one of pii.ner.remote.ca.secretName and pii.ner.remote.ca.configMapName." -}}
{{- end -}}
{{- $np := .Values.networkPolicy | default dict -}}
{{- $egress := get $np "egress" | default dict -}}
{{- $peers := get (get $egress "ner" | default dict) "to" -}}
{{- if and (include "voidllm.on" (get $np "enabled")) (not $peers) (not (get $np "extraEgress")) -}}
{{- $https := get $egress "https" | default dict -}}
{{- $httpsEnabled := true -}}
{{- if hasKey $https "enabled" -}}{{- $httpsEnabled = include "voidllm.on" $https.enabled -}}{{- end -}}
{{- $hint := "set networkPolicy.egress.ner.to (and .port if the helper pod listens on another port than the URL names), or allow the helper in networkPolicy.extraEgress." -}}
{{- if or (ne $port 443) (not $httpsEnabled) -}}
{{- fail (printf "networkPolicy.enabled with pii.ner.mode=remote would keep VoidLLM from reaching the helper: %s" $hint) -}}
{{- end -}}
{{- $host := regexReplaceAll `:[0-9]+$` (get (urlParse $url) "host" | lower) "" -}}
{{- /* A changed except list may let the https rule reach private ranges. */ -}}
{{- $except := include "voidllm.httpsExceptDefault" . | fromJsonArray -}}
{{- $defaultExcept := toJson $except -}}
{{- if hasKey $https "except" -}}{{- $except = $https.except -}}{{- end -}}
{{- if and (eq (toJson $except) $defaultExcept) (regexMatch `^\[|^(10|127|192\.168|169\.254|172\.(1[6-9]|2[0-9]|3[01])|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7]))\.[0-9.]+$|^[^.]+\.?$|\.svc\.?$|\.svc\.|\.cluster\.local\.?$` $host) -}}
{{- fail (printf "pii.ner.remote.url names a host inside the cluster or a private network, which the https rule of the NetworkPolicy excludes: %s" $hint) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Catalog models that are quantized (INT8); a test keeps the list equal to the
catalog of the model store.
*/}}
{{- define "voidllm.nerQuantizedModels" -}}
["distilbert-multilingual-ner-int8"]
{{- end }}

{{/*
Ranges the https egress rule of the NetworkPolicy excludes by default.
*/}}
{{- define "voidllm.httpsExceptDefault" -}}
["10.0.0.0/8","172.16.0.0/12","192.168.0.0/16","169.254.0.0/16","100.64.0.0/10","127.0.0.0/8"]
{{- end }}

{{/*
Port named by pii.ner.remote.url, 443 without one.
*/}}
{{- define "voidllm.nerURLPort" -}}
{{- $host := get (urlParse .Values.pii.ner.remote.url) "host" -}}
{{- regexFind `:[0-9]+$` $host | trimPrefix ":" | default "443" -}}
{{- end }}

{{/*
Image reference of the helper sidecar. A digest takes precedence over the tag.
*/}}
{{- define "voidllm.nerImage" -}}
{{- $image := .Values.pii.ner.sidecar.image -}}
{{- if $image.digest -}}
{{ $image.repository }}@{{ $image.digest }}
{{- else -}}
{{ $image.repository }}:{{ $image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end }}

{{/*
Volume holding the CA of a remote helper, and its mount. Empty without one. The
Deployment and the migration Job need both: the config is validated by each.
*/}}
{{- define "voidllm.nerCAVolume" -}}
{{- if eq (include "voidllm.nerMode" .) "remote" -}}
{{- $ca := (.Values.pii.ner.remote | default dict).ca | default dict -}}
{{- if $ca.secretName }}
- name: ner-ca
  secret:
    secretName: {{ $ca.secretName | quote }}
    items:
      - key: {{ $ca.key | default "ca.crt" | quote }}
        path: ca.crt
{{- else if $ca.configMapName }}
- name: ner-ca
  configMap:
    name: {{ $ca.configMapName | quote }}
    items:
      - key: {{ $ca.key | default "ca.crt" | quote }}
        path: ca.crt
{{- end }}
{{- end -}}
{{- end }}

{{- define "voidllm.nerCAMount" -}}
{{- if include "voidllm.nerCAVolume" . }}
- name: ner-ca
  mountPath: /etc/voidllm-ner-ca
  readOnly: true
{{- end -}}
{{- end }}

{{/*
The helper sidecar. The socket lives in a directory the helper creates with
mode 0700 below the shared emptyDir; both containers run as the same user.
*/}}
{{- define "voidllm.nerSidecar" -}}
{{- $ner := .Values.pii.ner -}}
- name: voidllm-ner
  securityContext:
    {{- toYaml .Values.securityContext | nindent 4 }}
  image: {{ include "voidllm.nerImage" . | quote }}
  imagePullPolicy: {{ $ner.sidecar.image.pullPolicy }}
  env:
    - name: VOIDLLM_NER_SOCKET
      value: {{ include "voidllm.nerSocket" . | quote }}
    - name: VOIDLLM_NER_TOKEN
      valueFrom:
        secretKeyRef:
          name: {{ include "voidllm.secretName" . }}
          key: VOIDLLM_NER_TOKEN
    - name: VOIDLLM_LICENSE
      valueFrom:
        secretKeyRef:
          name: {{ include "voidllm.secretName" . }}
          key: VOIDLLM_LICENSE
          optional: true
    {{- with $ner.model }}
    - name: VOIDLLM_NER_MODEL
      value: {{ . | quote }}
    {{- end }}
    {{- if eq (get $ner.sidecar "device" | default "cpu") "cuda" }}
    - name: VOIDLLM_NER_DEVICE
      value: cuda
    {{- end }}
    {{- with $ner.sidecar.extraEnv }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  # The probes ask /healthz. /readyz must not gate the pod: without a license
  # it refuses, and the pod has to stay ready so that the license page of
  # VoidLLM can be reached.
  startupProbe:
    exec:
      command: ["/usr/local/bin/voidllm-ner", "healthcheck"]
    periodSeconds: 2
    timeoutSeconds: 10
    failureThreshold: 30
  livenessProbe:
    exec:
      command: ["/usr/local/bin/voidllm-ner", "healthcheck"]
    periodSeconds: 10
    timeoutSeconds: 10
  readinessProbe:
    exec:
      command: ["/usr/local/bin/voidllm-ner", "healthcheck"]
    periodSeconds: 10
    timeoutSeconds: 10
  resources:
    {{- toYaml $ner.sidecar.resources | nindent 4 }}
  volumeMounts:
    - name: ner-socket
      mountPath: /run/voidllm-ner
    - name: ner-data
      mountPath: /data
    {{- with $ner.sidecar.extraVolumeMounts }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
{{- end }}

{{- define "voidllm.nerSocket" -}}
/run/voidllm-ner/private/ner.sock
{{- end }}
