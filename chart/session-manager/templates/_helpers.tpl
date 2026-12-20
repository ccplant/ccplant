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

{{- define "session-manager.workloadIdentity" -}}
{{- $aws := .awsWebIdentity | default dict -}}
{{- $google := .googleWorkloadIdentity | default dict -}}
{{- $awsDir := "/var/run/secrets/ccplant/aws-web-identity" -}}
{{- $googleDir := "/var/run/secrets/ccplant/google-workload-identity" -}}
{{- $configDir := "/etc/ccplant/google-workload-identity" -}}
env:
  {{- if $aws.roleArn }}
  - {name: AWS_ROLE_ARN, value: {{ $aws.roleArn | quote }}}
  - {name: AWS_WEB_IDENTITY_TOKEN_FILE, value: {{ printf "%s/token" $awsDir | quote }}}
  {{- end }}
  {{- if $google.credentialConfigMap }}
  - {name: GOOGLE_APPLICATION_CREDENTIALS, value: {{ printf "%s/credential-configuration.json" $configDir | quote }}}
  {{- end }}
volumeMounts:
  {{- if $aws.roleArn }}
  - {name: aws-web-identity, mountPath: {{ $awsDir }}, readOnly: true}
  {{- end }}
  {{- if $google.credentialConfigMap }}
  - {name: google-workload-identity, mountPath: {{ $googleDir }}, readOnly: true}
  - {name: google-workload-identity-config, mountPath: {{ $configDir }}, readOnly: true}
  {{- end }}
volumes:
  {{- if $aws.roleArn }}
  - name: aws-web-identity
    projected:
      sources:
        - serviceAccountToken:
            audience: {{ required "awsWebIdentity.audience is required" $aws.audience | quote }}
            expirationSeconds: {{ required "awsWebIdentity.expirationSeconds is required" $aws.expirationSeconds }}
            path: token
  {{- end }}
  {{- if $google.credentialConfigMap }}
  - name: google-workload-identity
    projected:
      sources:
        - serviceAccountToken:
            audience: {{ required "googleWorkloadIdentity.audience is required with credentialConfigMap" $google.audience | quote }}
            expirationSeconds: {{ required "googleWorkloadIdentity.expirationSeconds is required" $google.expirationSeconds }}
            path: token
  - name: google-workload-identity-config
    configMap:
      name: {{ $google.credentialConfigMap | quote }}
      items:
        - key: credential-configuration.json
          path: credential-configuration.json
  {{- end }}
{{- end -}}

{{- define "session-manager.workloadIdentityProfiles" -}}
{{- $profiles := dict -}}
{{- $accounts := dict -}}
{{- $managerAccount := include "session-manager.serviceAccountName" . -}}
{{- $sessionAccount := include "session-manager.sessionServiceAccountName" . -}}
{{- range $name, $profile := .Values.session.workloadIdentityProfiles }}
{{- if or $.Values.session.awsWebIdentity.roleArn $.Values.session.googleWorkloadIdentity.credentialConfigMap }}
{{- fail "session.workloadIdentityProfiles cannot be combined with a shared Session Pod workload identity" }}
{{- end }}
{{- $sharedAnnotations := $.Values.session.serviceAccount.annotations | default dict -}}
{{- if or (hasKey $sharedAnnotations "eks.amazonaws.com/role-arn") (hasKey $sharedAnnotations "iam.gke.io/gcp-service-account") }}
{{- fail "session.workloadIdentityProfiles cannot be combined with a shared Session Pod ServiceAccount cloud identity" }}
{{- end }}
{{- $account := required "a workload identity profile requires serviceAccountName" $profile.serviceAccountName -}}
{{- if or (eq $account "default") (eq $account $managerAccount) (eq $account $sessionAccount) (hasKey $accounts $account) }}
{{- fail (printf "workload identity profile %q must use a distinct ServiceAccount" $name) }}
{{- end }}
{{- $_ := set $accounts $account true -}}
{{- $aws := merge (deepCopy ($profile.awsWebIdentity | default dict)) (dict "audience" "sts.amazonaws.com" "expirationSeconds" 3600) -}}
{{- $google := merge (deepCopy ($profile.googleWorkloadIdentity | default dict)) (dict "expirationSeconds" 3600) -}}
{{- $rendered := include "session-manager.workloadIdentity" (dict "awsWebIdentity" $aws "googleWorkloadIdentity" $google) | fromYaml -}}
{{- if or (not $rendered.env) (not (or $profile.allowedUsers $profile.allowedTeams)) }}
{{- fail (printf "workload identity profile %q requires a provider and at least one allowed subject" $name) }}
{{- end }}
{{- $_ := set $profiles $name (merge $rendered (dict "serviceAccountName" $account "stock" ($profile.stock | default 0) "allowedUsers" $profile.allowedUsers "allowedTeams" $profile.allowedTeams)) -}}
{{- end -}}
{{- toJson $profiles -}}
{{- end -}}
