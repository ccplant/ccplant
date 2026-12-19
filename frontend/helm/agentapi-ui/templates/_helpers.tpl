{{/*
Expand the name of the chart.
*/}}
{{- define "agentapi-ui.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "agentapi-ui.fullname" -}}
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
{{- define "agentapi-ui.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "agentapi-ui.labels" -}}
helm.sh/chart: {{ include "agentapi-ui.chart" . }}
{{ include "agentapi-ui.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "agentapi-ui.selectorLabels" -}}
app.kubernetes.io/name: {{ include "agentapi-ui.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "agentapi-ui.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "agentapi-ui.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}
{{- define "agentapi-ui.backendURL" -}}
{{- .Values.config.proxyUrl | default (printf "http://%s-backend:8080" .Release.Name) -}}
{{- end -}}

{{- define "agentapi-ui.frontendProxyBackend" -}}
{{- $url := urlParse (trim (include "agentapi-ui.backendURL" .)) -}}
{{- $scheme := get $url "scheme" -}}
{{- $host := get $url "host" -}}
{{- if or (not (has $scheme (list "http" "https"))) (not $host) (get $url "userinfo") -}}
  {{- fail "config.proxyUrl must be an HTTP(S) backend URL without user information" -}}
{{- end -}}
{{- $path := regexReplaceAll "/api/proxy/?$" (get $url "path") "" | trimAll "/" -}}
{{- $endpoint := printf "%s://%s%s" $scheme $host (ternary (printf "/%s" $path) "" (ne $path "")) -}}
{{- if regexMatch "[\"\\\\$[:cntrl:]]" $endpoint -}}
  {{- fail "config.proxyUrl contains characters unsupported by the frontend proxy" -}}
{{- end -}}
{{- $endpoint -}}
{{- end -}}

{{- define "agentapi-ui.realIP" -}}
{{- with .cidrs -}}
{{- range . }}
  {{- if not (regexMatch "^[0-9A-Fa-f:.]+/[0-9]{1,3}$" .) }}
    {{- fail (printf "%s must contain IPv4 or IPv6 CIDRs" $.field) }}
  {{- end }}
set_real_ip_from {{ . }};
{{- end }}
real_ip_header X-Forwarded-For;
real_ip_recursive on;
{{- end -}}
{{- end -}}
