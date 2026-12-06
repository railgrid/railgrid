#!/usr/bin/env bash

# Copyright 2026 The Railgrid Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Metering in the dev loop (Tiltfile, "Platform services"). Metering is a
# platform service, not an add-on: contrib-metering, from a repository of its
# own (METERING_DIR), which counts what each Organization uses, holds the
# Plans that limit it and denies a write over a limit. What a platform manager
# and an operator do for it on a cluster is done here, so the local loop needs
# no clicks:
#
#   metering.sh config
#       what kcp reads at startup, before there is a hub: a serving
#       certificate for the enforcement webhook, the admission configuration
#       that makes it kcp's global validating webhook, and the audit policy
#       and backend that feed the request-cost meter. `make run-hub*` passes
#       them to embedded kcp when they exist, so a hub started before this
#       ran enforces nothing until it is restarted.
#   metering.sh init
#       the SystemWorkspace "metering", contrib-metering's own init with the
#       kubeconfig the hub minted, then the development Plans and the
#       MeteringConfigs that say what is counted at admission
#   metering.sh run
#       the three programs: the controller (its API and the operator portal
#       on localhost:8104), the enforcement webhook and the audit sink
#
# The ledger is a SQLite file under $KCP_DATA_DIR/metering. Subscription
# billing is off unless METERING_STRIPE_API_KEY is set (with
# METERING_STRIPE_WEBHOOK_SECRET), in the environment or in .env at the
# repository root (gitignored).

set -o errexit -o nounset -o pipefail

die() { echo "$(basename "$0"): $*" >&2; exit 1; }

KCP_DATA_DIR="${KCP_DATA_DIR:-.kcp}"
ADMIN="$KCP_DATA_DIR/admin.kubeconfig"
STATE="$KCP_DATA_DIR/metering"
SHARD="$STATE/shard"
PORT="${METERING_PORT:-8104}"
WEBHOOK_PORT="${METERING_WEBHOOK_PORT:-8105}"
AUDIT_PORT="${METERING_AUDIT_PORT:-8106}"
WEBHOOK_METRICS_PORT="${METERING_WEBHOOK_METRICS_PORT:-8107}"
AUDIT_METRICS_PORT="${METERING_AUDIT_METRICS_PORT:-8108}"
PORTAL_URL="http://127.0.0.1:$PORT"
DEFAULT_PLAN="${METERING_DEFAULT_PLAN:-free}"
# Where Checkout and the Customer Portal send a user who was given no return
# address: the console.
RETURN_URL="${METERING_BILLING_RETURN_URL:-https://console.127.0.0.1.sslip.io:6443/services/portal/}"

# METERING_* settings from .env, where the environment has none.
ENV_FILE="${METERING_ENV_FILE:-.env}"
if [[ -f "$ENV_FILE" ]]; then
  while IFS='=' read -r name value; do
    [[ "$name" =~ ^METERING_[A-Z_]+$ && -z "${!name:-}" ]] || continue
    value="${value%\"}"; value="${value#\"}"
    export "$name=$value"
  done < "$ENV_FILE"
fi

NAME=metering
MANAGEMENT=root:railgrid:system:management
WORKSPACE=root:railgrid:system:services:$NAME

# The API groups whose creates and deletes go through the enforcement webhook
# and whose requests are audited: the add-ons', and kcp's own for workspaces
# and bindings. A kind is only counted once a MeteringConfig names it (init).
METERED_GROUPS="edges.railgrid.ai, code.railgrid.ai, infrastructure.railgrid.ai, ai.railgrid.ai, agents.ai.railgrid.ai, apps.ai.railgrid.ai"

# admin PATH ARGS...: kubectl as kcp's admin against the workspace at PATH.
admin() {
  local path="$1"; shift
  local server
  server="$(kubectl --kubeconfig="$ADMIN" config view --minify --context=root -o jsonpath='{.clusters[0].cluster.server}')"
  kubectl --kubeconfig="$ADMIN" --context=root --server="${server%/clusters/*}/clusters/$path" "$@"
}

# service ARGS...: kubectl as the service's own identity, in its workspace.
service() { kubectl --kubeconfig="$STATE/service.kubeconfig" "$@"; }

# admin_token prints the operator API token, making one on first use.
admin_token() {
  if [[ ! -s "$STATE/admin-token" ]]; then
    (umask 077; openssl rand -hex 24 > "$STATE/admin-token")
  fi
  cat "$STATE/admin-token"
}

config() {
  mkdir -p "$SHARD"; chmod 700 "$STATE"
  if [[ ! -s "$SHARD/tls.crt" ]]; then
    (umask 077; openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
      -subj "/CN=railgrid-dev-metering" -addext "subjectAltName=IP:127.0.0.1,DNS:localhost" \
      -keyout "$SHARD/tls.key" -out "$SHARD/tls.crt" 2>/dev/null)
  fi
  local dir ca
  dir="$(cd "$SHARD" && pwd)"
  ca="$(base64 < "$SHARD/tls.crt" | tr -d '\n')"

  cat > "$SHARD/admission.yaml" <<EOF
apiVersion: apiserver.config.k8s.io/v1
kind: AdmissionConfiguration
plugins:
- name: apis.kcp.io/GlobalValidatingWebhook
  path: $dir/globalwebhook.yaml
EOF
  # Metering that is down must not break a tenant's API: Ignore, and briefly.
  cat > "$SHARD/globalwebhook.yaml" <<EOF
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: railgrid-metering
webhooks:
- name: enforce.metering.railgrid.ai
  clientConfig:
    url: https://127.0.0.1:$WEBHOOK_PORT/validate
    caBundle: $ca
  rules:
  - apiGroups: [$METERED_GROUPS]
    apiVersions: ["*"]
    operations: [CREATE, DELETE]
    resources: ["*"]
    scope: "*"
  - apiGroups: [tenancy.kcp.io]
    apiVersions: ["*"]
    operations: [CREATE, DELETE]
    resources: [workspaces]
    scope: "*"
  - apiGroups: [apis.kcp.io]
    apiVersions: ["*"]
    operations: [CREATE, DELETE]
    resources: [apibindings]
    scope: "*"
  failurePolicy: Ignore
  timeoutSeconds: 3
  sideEffects: None
  admissionReviewVersions: [v1]
EOF
  {
    cat <<EOF
apiVersion: audit.k8s.io/v1
kind: Policy
omitStages: [RequestReceived, ResponseStarted]
rules:
- level: Metadata
  resources:
EOF
    local group
    for group in ${METERED_GROUPS//,/ } tenancy.kcp.io apis.kcp.io; do
      echo "  - group: $group"
    done
    echo "- level: None"
  } > "$SHARD/audit-policy.yaml"
  # No credential: the sink is on this machine and authenticates nobody.
  cat > "$SHARD/audit-webhook.kubeconfig" <<EOF
apiVersion: v1
kind: Config
current-context: metering-audit
clusters:
- name: metering-audit
  cluster:
    server: http://127.0.0.1:$AUDIT_PORT/audit
contexts:
- name: metering-audit
  context:
    cluster: metering-audit
    user: ""
EOF
  echo "metering: kcp's admission and audit configuration is in $SHARD"
}

init() {
  local bin="${METERING_BIN:?set METERING_BIN to the metering binary}"
  [[ -s "$ADMIN" ]] || die "no $ADMIN: start the hub first"
  mkdir -p "$STATE"; chmod 700 "$STATE"

  # The workspace, as a platform manager would ask for it (Management,
  # Services). The hub provisions it and mints its kubeconfig.
  admin "$MANAGEMENT" apply -f - <<EOF
apiVersion: management.railgrid.ai/v1alpha1
kind: SystemWorkspace
metadata:
  name: $NAME
spec:
  displayName: Metering
EOF
  admin "$MANAGEMENT" wait --for=condition=Ready --timeout=120s systemworkspace "$NAME"
  (umask 077; admin "$MANAGEMENT" get secret -n default "$NAME-kubeconfig" -o jsonpath='{.data.kubeconfig}' | base64 -d > "$STATE/service.kubeconfig")

  # contrib-metering's own installer, with nothing but that kubeconfig: its
  # schemas and exports, its self-bindings, and the two objects the hub finds
  # it by (ConfigMap metering-endpoints, Secret metering-admin).
  KUBECONFIG="$STATE/service.kubeconfig" METERING_ADMIN_TOKEN="$(admin_token)" "$bin" init \
    --workspace-path="$WORKSPACE" --portal-url="$PORTAL_URL" \
    --webhook-url="https://127.0.0.1:$WEBHOOK_PORT/validate" --audit-url="http://127.0.0.1:$AUDIT_PORT/audit" \
    --version=dev --timeout=2m

  # What an operator configures in metering's workspace (Management,
  # Services, Objects in the workspace): the plans, and what counts at
  # admission. A Hard limit denies nothing for a kind no MeteringConfig names.
  local plans="${METERING_PLANS_FILE:-$(dirname "${BASH_SOURCE[0]}")/metering-plans.yaml}"
  local attempt
  for attempt in $(seq 1 30); do
    # The self-bindings are Bound before their resources are served.
    service apply -f "$plans" && break
    [[ "$attempt" -lt 30 ]] || die "metering's API did not become servable in $WORKSPACE"
    sleep 2
  done
  echo "metering: installed in $WORKSPACE, default plan $DEFAULT_PLAN"
}

run() {
  local bin="${METERING_BIN:?set METERING_BIN to the metering binary}"
  [[ -s "$STATE/service.kubeconfig" ]] || die "no $STATE/service.kubeconfig: run \`$(basename "$0") init\` first"
  [[ -s "$SHARD/tls.crt" ]] || die "no $SHARD/tls.crt: run \`$(basename "$0") config\` first, then restart the hub"
  export KUBECONFIG="$STATE/service.kubeconfig"
  METERING_ADMIN_TOKEN="$(admin_token)"
  export METERING_ADMIN_TOKEN

  local billing=(--billing=off)
  if [[ -n "${METERING_STRIPE_API_KEY:-}" ]]; then
    export STRIPE_API_KEY="$METERING_STRIPE_API_KEY" STRIPE_WEBHOOK_SECRET="${METERING_STRIPE_WEBHOOK_SECRET:-}"
    billing=(--billing=stripe --billing-return-url="$RETURN_URL")
  fi

  local pids=()
  # shellcheck disable=SC2064
  trap 'kill "${pids[@]}" 2>/dev/null || true' EXIT
  "$bin" webhook --listen="127.0.0.1:$WEBHOOK_PORT" --metrics-listen="127.0.0.1:$WEBHOOK_METRICS_PORT" \
    --tls-cert-file="$SHARD/tls.crt" --tls-private-key-file="$SHARD/tls.key" \
    --workspace-path="$WORKSPACE" --fail-open=true &
  pids+=($!)
  "$bin" audit --listen="127.0.0.1:$AUDIT_PORT" --metrics-listen="127.0.0.1:$AUDIT_METRICS_PORT" \
    --tls-cert-file= --usage-workspace="$WORKSPACE" --membership-path="$WORKSPACE" --reporter-id=dev &
  pids+=($!)
  "$bin" controller --listen="127.0.0.1:$PORT" \
    --boundary-workspacetype-path="$WORKSPACE" --default-plan="$DEFAULT_PLAN" \
    --db-dsn="$STATE/metering.db" --backend=noop "${billing[@]}" &
  pids+=($!)
  # All three or none: the first to exit takes the others with it. (No
  # `wait -n`: macOS ships bash 3.2.)
  local pid
  while true; do
    for pid in "${pids[@]}"; do
      kill -0 "$pid" 2>/dev/null || die "a metering process exited"
    done
    sleep 2
  done
}

case "${1:-}" in
  config) config ;;
  init) init ;;
  run) run ;;
  *) die "usage: metering.sh config|init|run" ;;
esac
