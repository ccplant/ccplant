{{- define "session-manager.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "session-manager.s3ConfigEnv" -}}
{{- $s3 := .s3 | default dict -}}
{{- $prefix := .prefix -}}
{{- with (dig "bucket" "" $s3) }}
- {name: {{ printf "%s_BUCKET" $prefix }}, value: {{ . | quote }}}
{{- end }}
{{- with (dig "region" "" $s3) }}
- {name: {{ printf "%s_REGION" $prefix }}, value: {{ . | quote }}}
{{- end }}
{{- with (dig "prefix" "" $s3) }}
- {name: {{ printf "%s_PREFIX" $prefix }}, value: {{ . | quote }}}
{{- end }}
{{- with (dig "endpoint" "" $s3) }}
- {name: {{ printf "%s_ENDPOINT" $prefix }}, value: {{ . | quote }}}
{{- end }}
{{- $accessKeyRef := dig "accessKeyIdSecretRef" (dict) $s3 -}}
{{- if (dig "name" "" $accessKeyRef) }}
- name: {{ printf "%s_ACCESS_KEY_ID" $prefix }}
  valueFrom: {secretKeyRef: {name: {{ dig "name" "" $accessKeyRef | quote }}, key: {{ dig "key" "access-key-id" $accessKeyRef | quote }}}}
{{- end }}
{{- $secretKeyRef := dig "secretAccessKeySecretRef" (dict) $s3 -}}
{{- if (dig "name" "" $secretKeyRef) }}
- name: {{ printf "%s_SECRET_ACCESS_KEY" $prefix }}
  valueFrom: {secretKeyRef: {name: {{ dig "name" "" $secretKeyRef | quote }}, key: {{ dig "key" "secret-access-key" $secretKeyRef | quote }}}}
{{- end }}
{{- end }}
{{- define "session-manager.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := include "session-manager.name" . -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end }}
{{- define "session-manager.labels" -}}
app.kubernetes.io/name: {{ include "session-manager.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: session-manager
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end }}
{{- define "session-manager.selectorLabels" -}}
app.kubernetes.io/name: {{ include "session-manager.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: session-manager
{{- end }}
{{- define "session-manager.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}{{ default (include "session-manager.fullname" .) .Values.serviceAccount.name }}{{ else }}{{ required "serviceAccount.name is required when create=false" .Values.serviceAccount.name }}{{ end }}
{{- end }}
{{- define "session-manager.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) }}
{{- end }}

{{- define "session-manager.sessionServiceAccountName" -}}
{{- if .Values.session.serviceAccount.create -}}
{{- default (printf "%s-session" (include "session-manager.fullname" .)) .Values.session.serviceAccount.name -}}
{{- else -}}
{{- .Values.session.serviceAccountName -}}
{{- end -}}
{{- end -}}

{{- define "session-manager.disableSessionServiceAccountToken" -}}
{{- if .Values.session.serviceAccount.create -}}
{{- not .Values.session.serviceAccount.automount -}}
{{- else -}}
{{- .Values.session.isolation.disableServiceAccountToken -}}
{{- end -}}
{{- end -}}
