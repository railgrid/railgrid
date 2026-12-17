{{- define "railgrid-edge-agent.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "railgrid-edge-agent.fullname" -}}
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

{{- define "railgrid-edge-agent.selectorLabels" -}}
app.kubernetes.io/name: {{ include "railgrid-edge-agent.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "railgrid-edge-agent.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "railgrid-edge-agent.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "railgrid-edge-agent.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "railgrid-edge-agent.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "railgrid-edge-agent.image" -}}
{{- printf "%s/%s:%s" .Values.image.registry .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}

{{/* The Secret the credential is read from; exactly one source is given. */}}
{{- define "railgrid-edge-agent.secretName" -}}
{{- if and .Values.credential .Values.existingSecret }}
{{- fail "credential and existingSecret are both set: give one" }}
{{- end }}
{{- if not (or .Values.credential .Values.existingSecret) }}
{{- fail "credential is required: copy it from the edge's page in the console (or set existingSecret)" }}
{{- end }}
{{- default (include "railgrid-edge-agent.fullname" .) .Values.existingSecret }}
{{- end }}
