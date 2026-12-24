{{/*
Expand the name of the chart.
*/}}
{{- define "crds.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "crds.fullname" -}}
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
{{- define "crds.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "crds.labels" -}}
helm.sh/chart: {{ include "crds.chart" . }}
{{ include "crds.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "crds.selectorLabels" -}}
app.kubernetes.io/name: {{ include "crds.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Full image path with global registry support
*/}}
{{- define "crds.image" -}}
{{- $registry := .Values.global.registry | default .Values.upgradeJob.image.registry | default "" -}}
{{- $repository := .Values.upgradeJob.image.repository -}}
{{- $tag := .Values.upgradeJob.image.tag | default .Chart.AppVersion -}}
{{- $digest := .Values.upgradeJob.image.digest | default "" -}}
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
*/}}
{{- define "crds.imagePullSecrets" -}}
{{- $secrets := .Values.global.imagePullSecrets | default .Values.imagePullSecrets -}}
{{- if $secrets }}
imagePullSecrets:
  {{- toYaml $secrets | nindent 2 }}
{{- end }}
{{- end }}
