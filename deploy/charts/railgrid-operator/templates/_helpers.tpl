{{- define "railgrid-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "railgrid-operator.fullname" -}}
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

{{- define "railgrid-operator.selectorLabels" -}}
app.kubernetes.io/name: {{ include "railgrid-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "railgrid-operator.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "railgrid-operator.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "railgrid-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "railgrid-operator.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "railgrid-operator.image" -}}
{{- printf "%s/%s:%s" .Values.image.registry .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}

{{/* "cluster" or "namespace"; anything else fails the render. */}}
{{- define "railgrid-operator.scope" -}}
{{- if not (has .Values.scope (list "cluster" "namespace")) }}
{{- fail (printf "scope is %q: it must be \"cluster\" or \"namespace\"" .Values.scope) }}
{{- end }}
{{- if and (eq .Values.scope "cluster") .Values.watchNamespace }}
{{- fail "watchNamespace is set and scope is \"cluster\": set scope to \"namespace\" to watch one namespace" }}
{{- end }}
{{- .Values.scope }}
{{- end }}

{{/* The namespace watched with scope "namespace". */}}
{{- define "railgrid-operator.watchNamespace" -}}
{{- default .Release.Namespace .Values.watchNamespace }}
{{- end }}

{{- define "railgrid-operator.leaderElectionNamespace" -}}
{{- default .Release.Namespace .Values.leaderElection.namespace }}
{{- end }}

{{/*
What the operator does in the namespace of a Platform, one rule per kind and
no verb the code does not send. pkg/operator/operator.go's UncachedKinds is
why ServiceAccounts, Roles, RoleBindings and volume claims have no list or
watch.
*/}}
{{- define "railgrid-operator.rules" -}}
# update: the operator's finalizer (operator.railgrid.ai/cleanup) is added to
# and removed from the object itself.
- apiGroups: ["operator.railgrid.ai"]
  resources: ["platforms", "platformaddons", "platformservices", "runtimeclusters"]
  verbs: ["get", "list", "watch", "update"]
- apiGroups: ["operator.railgrid.ai"]
  resources: ["platforms/status", "platformaddons/status", "platformservices/status", "runtimeclusters/status"]
  verbs: ["get", "patch", "update"]
# Not finalizers of its own: an owner reference with blockOwnerDeletion needs
# this where the OwnerReferencesPermissionEnforcement admission plugin is on.
- apiGroups: ["operator.railgrid.ai"]
  resources: ["platforms/finalizers", "platformaddons/finalizers", "platformservices/finalizers"]
  verbs: ["update"]
- apiGroups: [""]
  resources: ["secrets", "services"]
  verbs: ["get", "list", "watch", "create", "update", "delete"]
# delete: an add-on that leaves the hub takes its HostedAddon ConfigMap away.
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list", "watch", "create", "update", "delete"]
- apiGroups: [""]
  resources: ["serviceaccounts"]
  verbs: ["get", "create", "update", "delete"]
- apiGroups: [""]
  resources: ["persistentvolumeclaims"]
  verbs: ["get", "create"]
# The pods of a failed init or database Job, for its termination message.
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["list"]
- apiGroups: ["", "events.k8s.io"]
  resources: ["events"]
  verbs: ["create", "patch"]
- apiGroups: ["apps"]
  resources: ["deployments"]
  verbs: ["get", "list", "watch", "create", "update", "delete"]
- apiGroups: ["apps"]
  resources: ["statefulsets"]
  verbs: ["get", "list", "watch", "create", "update"]
- apiGroups: ["batch"]
  resources: ["jobs"]
  verbs: ["get", "list", "watch", "create", "delete"]
- apiGroups: ["rbac.authorization.k8s.io"]
  resources: ["roles", "rolebindings"]
  verbs: ["get", "create", "update", "delete"]
# The operator reads and writes no object of this group. It creates the Role
# the managed Dex's ServiceAccount stores its state with, and the API server
# lets it grant only what it holds itself (it has no "escalate").
- apiGroups: ["dex.coreos.com"]
  resources: ["*"]
  verbs: ["get", "list", "create", "update", "delete"]
{{- if .Values.rbac.gatewayAPI }}
- apiGroups: ["gateway.networking.k8s.io"]
  resources: ["httproutes", "backendtlspolicies"]
  verbs: ["get", "list", "watch", "create", "update", "delete"]
{{- end }}
{{- if .Values.rbac.kcpOperator }}
- apiGroups: ["operator.kcp.io"]
  resources: ["rootshards", "shards", "frontproxies", "kubeconfigs"]
  verbs: ["get", "list", "watch", "create", "update"]
{{- end }}
{{- if .Values.rbac.certManager }}
- apiGroups: ["cert-manager.io"]
  resources: ["issuers"]
  verbs: ["get", "create", "update"]
{{- end }}
{{- end }}
