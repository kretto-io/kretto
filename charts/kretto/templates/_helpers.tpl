{{/*
Expand the name of the chart.
*/}}
{{- define "kretto.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "kretto.fullname" -}}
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
{{- define "kretto.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "kretto.labels" -}}
helm.sh/chart: {{ include "kretto.chart" . }}
{{ include "kretto.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "kretto.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kretto.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "kretto.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kretto.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Webhook TLS secret name
*/}}
{{- define "kretto.webhookSecretName" -}}
  {{- .Values.webhook.certificateSource.existingSecretName | default (printf "%s-webhook-tls" (include "kretto.fullname" .)) }}
{{- end }}
{{/*
Name of the ConfigMap rendered from envRenderConfigMap.
*/}}
{{- define "kretto.envConfigMapName" -}}
{{- printf "%s-env-config" (include "kretto.fullname" .) -}}
{{- end }}

{{/*
--feature-gates argument from featureGates (map name→bool), pairs sorted by name.
Usage: {{ include "kretto.featureGatesArg" . }}
*/}}
{{- define "kretto.featureGatesArg" -}}
  {{- $gates := .Values.featureGates -}}
  {{- if $gates -}}
    {{- $pairs := list -}}
    {{- range $name := keys $gates | sortAlpha -}}
      {{- $pairs = append $pairs (printf "%s=%t" $name (index $gates $name)) -}}
    {{- end -}}
- {{ printf "--feature-gates=%s" (join "," $pairs) | quote }}
  {{- end -}}
{{- end }}

{{/*
cert-manager Certificate name used for cert-manager.io/inject-ca-from.
Default preserves the existing <fullname>-webhook name.
*/}}
{{- define "kretto.webhookCertificateName" -}}
  {{- .Values.webhook.certificateSource.certManager.certificateName | default (printf "%s-webhook" (include "kretto.fullname" .)) -}}
{{- end }}



{{/*
Check if a specific env variable exists in user-provided env array
Usage: {{ include "kretto.hasEnvVar" (dict "ctx" $ "varName" "HTTP_PORT") }}
Returns: true/false
*/}}
{{- define "kretto.hasEnvVar" -}}
  {{- $hasVar := false -}}
  {{- $varName := .varName -}}
  {{- if .ctx.Values.env -}}
    {{- range .ctx.Values.env -}}
      {{- if eq .name $varName -}}
        {{- $hasVar = true -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
  {{- $hasVar -}}
{{- end }}

{{/*
Generate METRICS_PORT env var.
  metrics.enabled=true and port != service.port → a dedicated metrics server on that port;
  metrics.enabled=true and port == service.port → /metrics on the web port (no separate server needed);
  metrics.enabled=false → METRICS_PORT="" — no metrics at all: the application serves /metrics on
  no port and forcibly disables OTel instrumentation of Redis/tracing
  (see config/conf.go: empty Metrics.Port).
An explicit METRICS_PORT in .Values.env takes precedence — then nothing is added here.
Usage: {{ include "kretto.metricsPortEnv" . }}
*/}}
{{- define "kretto.metricsPortEnv" -}}
  {{- $hasMetricsPort := include "kretto.hasEnvVar" (dict "ctx" . "varName" "METRICS_PORT") -}}
  {{- if eq $hasMetricsPort "false" -}}
    {{- if not .Values.metrics.enabled -}}
- name: METRICS_PORT
  value: ""
    {{- else if and .Values.metrics.port (ne (int .Values.metrics.port) (int .Values.service.port)) -}}
- name: METRICS_PORT
  value: {{ .Values.metrics.port | quote }}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Generate KUBE_PPROF_PORT env var if pprof is enabled
Usage: {{ include "kretto.pprofEnv" . }}
*/}}
{{- define "kretto.pprofEnv" -}}
  {{- if .Values.pprof.enabled -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_PPROF_PORT") -}}
    {{- if eq $hasVar "false" -}}
- name: KUBE_PPROF_PORT
  value: {{ .Values.pprof.port | quote }}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Generate WEB_BASE_PATH env var if web.basePath is set and not in user env
Usage: {{ include "kretto.webBasePathEnv" . }}
*/}}
{{- define "kretto.webBasePathEnv" -}}
  {{- if .Values.web.basePath -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "WEB_BASE_PATH") -}}
    {{- if eq $hasVar "false" -}}
- name: WEB_BASE_PATH
  value: {{ .Values.web.basePath | quote }}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Generate WEB_CSP_MODE env var if web.cspMode is set and not in user env
Usage: {{ include "kretto.webCspModeEnv" . }}
*/}}
{{- define "kretto.webCspModeEnv" -}}
  {{- if .Values.web.cspMode -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "WEB_CSP_MODE") -}}
    {{- if eq $hasVar "false" -}}
- name: WEB_CSP_MODE
  value: {{ .Values.web.cspMode | quote }}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
API credentials: WEB_AUTH_SECRET_NAME and WEB_AUTH_ALLOW_ANONYMOUS (an env entry wins).
Fails the render when both are set or credentials are placed in envRenderSecret.
Usage: {{ include "kretto.webAuthEnv" . }}
*/}}
{{- define "kretto.webAuthEnv" -}}
  {{- $auth := .Values.web.auth | default dict -}}
  {{- if and $auth.secretName $auth.allowAnonymous -}}
    {{- fail "web.auth.secretName and web.auth.allowAnonymous are mutually exclusive" -}}
  {{- end -}}
  {{- range $key, $_ := .Values.envRenderSecret -}}
    {{- if or (eq $key "username") (eq $key "password-hash") (hasPrefix "bearer-token" $key) -}}
      {{- fail (printf "envRenderSecret.%s: API credentials must come from an existing Secret via web.auth.secretName, not from values" $key) -}}
    {{- end -}}
  {{- end -}}
  {{- with $auth.secretName -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" $ "varName" "WEB_AUTH_SECRET_NAME") -}}
    {{- if eq $hasVar "false" -}}
- name: WEB_AUTH_SECRET_NAME
  value: {{ . | quote }}
    {{- end -}}
  {{- end -}}
  {{- if $auth.allowAnonymous -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" $ "varName" "WEB_AUTH_ALLOW_ANONYMOUS") -}}
    {{- if eq $hasVar "false" -}}
- name: WEB_AUTH_ALLOW_ANONYMOUS
  value: "true"
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
GOMEMLIMIT = resources.limits.memory × goMemLimit.ratio; a GOMEMLIMIT entry in env wins.
Usage: {{ include "kretto.goMemLimitEnv" . }}
*/}}
{{- define "kretto.goMemLimitEnv" -}}
  {{- if .Values.goMemLimit.enabled -}}
    {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "GOMEMLIMIT") -}}
    {{- if eq $hasVar "false" -}}
      {{- $limits := (.Values.resources | default dict).limits | default dict -}}
      {{- $raw := required "goMemLimit.enabled requires resources.limits.memory" $limits.memory -}}
      {{- include "kretto.goMemLimitBytes" (dict "quantity" $raw "ratio" .Values.goMemLimit.ratio) -}}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
GOMEMLIMIT bytes from a memory quantity and a ratio; fails on an unknown suffix.
Usage: {{ include "kretto.goMemLimitBytes" (dict "quantity" "64Mi" "ratio" 0.9) }}
*/}}
{{- define "kretto.goMemLimitBytes" -}}
  {{- $raw := toString .quantity -}}
  {{- $units := dict "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "k" 1000.0 "K" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 -}}
  {{- $number := $raw -}}
  {{- $multiplier := 1.0 -}}
  {{- range $suffix, $mult := $units -}}
    {{- if and (hasSuffix $suffix $raw) (gt (len $raw) (len $suffix)) -}}
      {{- $number = trimSuffix $suffix $raw -}}
      {{- $multiplier = $mult -}}
    {{- end -}}
  {{- end -}}
  {{- if not (regexMatch "^[0-9]+(\\.[0-9]+)?$" $number) -}}
    {{- fail (printf "resources.limits.memory=%q: unsupported quantity, use bytes or Ki/Mi/Gi/Ti/k/M/G/T" $raw) -}}
  {{- end -}}
  {{- $ratio := float64 .ratio -}}
  {{- if or (le $ratio 0.0) (gt $ratio 1.0) -}}
    {{- fail (printf "goMemLimit.ratio=%v: must be within (0, 1]" $ratio) -}}
  {{- end -}}
  {{- $bytes := int64 (mulf (float64 $number) $multiplier $ratio) -}}
- name: GOMEMLIMIT
  value: {{ printf "%d" $bytes | quote }}
{{- end }}

{{/*
Webhook environment variables
Usage: {{ include "kretto.webhookEnv" . }}
*/}}
{{- define "kretto.webhookEnv" -}}
- name: WEBHOOK_PORT
  value: {{ .Values.webhook.port | quote }}
{{- if eq .Values.webhook.certificateSource.type "certManager" }}
- name: KUBE_WEBHOOK_USE_CERT_MANAGER
  value: "true"
- name: KUBE_WEBHOOK_CERT_MANAGER_CERT_NAME
  value: {{ include "kretto.webhookCertificateName" . | quote }}
{{- end }}
{{- end }}

{{/*
Check if health probes are enabled
*/}}
{{- define "kretto.healthProbeEnabled" -}}
  {{- $port := .Values.probes.healthProbePort | toString -}}
  {{- if ne $port "" -}}
    {{- "true" -}}
  {{- else -}}
    {{- "" -}}
  {{- end -}}
{{- end }}

{{/*
Generate KUBE_HEALTH_PROBE_PORT env var only if custom port != 8081 and != ""
*/}}
{{- define "kretto.healthProbeEnv" -}}
  {{- $port := .Values.probes.healthProbePort | toString -}}
  {{- if ne $port "8081" -}}
    {{- $hasHealthPort := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_HEALTH_PROBE_PORT") -}}
    {{- if eq $hasHealthPort "false" -}}
- name: KUBE_HEALTH_PROBE_PORT
  value: {{ $port | quote }}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Probe template
Usage: {{ include "kretto.probe" (dict "probe" .Values.probes.livenessProbe "ctx" .) }}
*/}}
{{- define "kretto.probe" -}}
httpGet:
  path: {{ .probe.path }}
  port: {{ .ctx.Values.probes.healthProbePort }}
initialDelaySeconds: {{ .probe.initialDelaySeconds }}
periodSeconds: {{ .probe.periodSeconds }}
timeoutSeconds: {{ .probe.timeoutSeconds }}
successThreshold: {{ .probe.successThreshold }}
failureThreshold: {{ .probe.failureThreshold }}
{{- end }}

{{/*
Generate KUBE_LIVENESS_ENDPOINT_NAME env var if liveness path != /healthz and probes enabled
*/}}
{{- define "kretto.livenessEndpointEnv" -}}
  {{- $port := .Values.probes.healthProbePort | toString -}}
  {{- if ne $port "" -}}
    {{- $path := .Values.probes.livenessProbe.path | toString -}}
    {{- if ne $path "/healthz" -}}
      {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_LIVENESS_ENDPOINT_NAME") -}}
      {{- if eq $hasVar "false" -}}
- name: KUBE_LIVENESS_ENDPOINT_NAME
  value: {{ $path | quote }}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Generate KUBE_READINESS_ENDPOINT_NAME env var if readiness path != /healthz and probes enabled
*/}}
{{- define "kretto.readinessEndpointEnv" -}}
  {{- $port := .Values.probes.healthProbePort | toString -}}
  {{- if ne $port "" -}}
    {{- $path := .Values.probes.readinessProbe.path | toString -}}
    {{- if ne $path "/readyz" -}}
      {{- $hasVar := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_READINESS_ENDPOINT_NAME") -}}
      {{- if eq $hasVar "false" -}}
- name: KUBE_READINESS_ENDPOINT_NAME
  value: {{ $path | quote }}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end }}

{{/*
Full image path with global registry support
Usage: {{ include "kretto.image" (dict "root" . "image" .Values.some.image) }}
*/}}
{{- define "kretto.image" -}}
  {{- $registry := .root.Values.global.registry | default .image.registry | default "" -}}
  {{- $repository := .image.repository -}}
  {{- $tag := .image.tag | default .root.Chart.AppVersion -}}
  {{- $digest := .image.digest | default "" -}}
  {{- if $digest }}
    {{- if $registry }}
      {{- printf "%s/%s@%s" $registry $repository $digest -}}
    {{- else }}
      {{- printf "%s@%s" $repository $digest -}}
    {{- end }}
  {{- else if $registry }}
    {{- printf "%s/%s:%s" $registry $repository $tag -}}
  {{- else }}
    {{- printf "%s:%s" $repository $tag -}}
  {{- end }}
{{- end }}

{{/*
Get imagePullSecrets with global fallback
Usage: {{ include "kretto.imagePullSecrets" . }}
*/}}
{{- define "kretto.imagePullSecrets" -}}
{{- $secrets := .Values.global.imagePullSecrets | default .Values.imagePullSecrets -}}
{{- if $secrets }}
imagePullSecrets:
  {{- toYaml $secrets | nindent 2 }}
{{- end }}
{{- end }}

{{/*
Leader election environment variables
Usage: {{ include "kretto.leaderElectionEnv" . }}
*/}}
{{/*
INSTANCE_NAME — name of the k8s objects of this installation (Deployment/Service). The application
needs it for the webhook clientConfig and for the fallback lookup of its own Deployment: the release
name is chosen by whoever deploys and is not required to match the product name (kretto).
*/}}
{{- define "kretto.instanceNameEnv" -}}
  {{- $hasInstanceName := include "kretto.hasEnvVar" (dict "ctx" . "varName" "INSTANCE_NAME") -}}
  {{- if eq $hasInstanceName "false" }}
- name: INSTANCE_NAME
  value: {{ include "kretto.fullname" . | quote }}
  {{- end }}
{{- end }}

{{- define "kretto.leaderElectionEnv" -}}
  {{- $hasEnabled := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_LEADER_ELECTION_ENABLED") -}}
  {{- if eq $hasEnabled "false" }}
- name: KUBE_LEADER_ELECTION_ENABLED
  value: {{ .Values.leaderElection.enabled | quote }}
  {{- end }}
  {{- if .Values.leaderElection.enabled }}
    {{- $hasID := include "kretto.hasEnvVar" (dict "ctx" . "varName" "KUBE_LEADER_ELECTION_ID") -}}
    {{- if eq $hasID "false" }}
- name: KUBE_LEADER_ELECTION_ID
  value: {{ .Values.leaderElection.id | default "kretto-leader" | quote }}
    {{- end }}
  {{- end }}
{{- end }}

