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

# Switchboard in the dev loop (Tiltfile, "Platform services"). Switchboard is
# a platform service, not an add-on: a model gateway from a repository of its
# own (SWITCHBOARD_DIR) that gives every team workspace a free allowance. What
# a platform manager and an operator do for it on a cluster is done here as
# kcp's admin, so the local loop needs no clicks:
#
#   switchboard.sh init
#       the SystemWorkspace "switchboard", Switchboard's own kcp-init with
#       the kubeconfig the hub minted, a Backend with its credential, the
#       "free" AccessPolicy, and the WorkspaceSeed that puts a Request, a
#       ModelProvider and a default Model into every team workspace
#   switchboard.sh run
#       the program, and the stand-in upstream when there is no real one
#
# The upstream is OpenRouter when SWITCHBOARD_UPSTREAM_KEY is set
# (SWITCHBOARD_UPSTREAM_URL and SWITCHBOARD_UPSTREAM_MODEL choose another),
# and otherwise a stand-in on this machine that answers every chat with one
# line, so the stack works with no key and no network. The three are read
# from the environment, and from .env at the repository root (gitignored) for
# whichever of them the environment does not set.

set -o errexit -o nounset -o pipefail

die() { echo "$(basename "$0"): $*" >&2; exit 1; }

BIN="${SWITCHBOARD_BIN:?set SWITCHBOARD_BIN to the switchboard binary}"
KCP_DATA_DIR="${KCP_DATA_DIR:-.kcp}"
ADMIN="$KCP_DATA_DIR/admin.kubeconfig"
STATE="$KCP_DATA_DIR/switchboard"
PORT="${SWITCHBOARD_PORT:-8096}"
HEALTH_PORT="${SWITCHBOARD_HEALTH_PORT:-8097}"
METRICS_PORT="${SWITCHBOARD_METRICS_PORT:-8098}"
STANDIN_PORT="${SWITCHBOARD_STANDIN_PORT:-8099}"
PUBLIC_URL="http://localhost:$PORT"

# SWITCHBOARD_* settings from .env, where the environment has none.
ENV_FILE="${SWITCHBOARD_ENV_FILE:-.env}"
if [[ -f "$ENV_FILE" ]]; then
  while IFS='=' read -r name value; do
    [[ "$name" =~ ^SWITCHBOARD_[A-Z_]+$ && -z "${!name:-}" ]] || continue
    value="${value%\"}"; value="${value#\"}"
    export "$name=$value"
  done < "$ENV_FILE"
fi

UPSTREAM_KEY="${SWITCHBOARD_UPSTREAM_KEY:-}"
STANDIN=false
if [[ -n "$UPSTREAM_KEY" ]]; then
  UPSTREAM_URL="${SWITCHBOARD_UPSTREAM_URL:-https://openrouter.ai/api/v1}"
  UPSTREAM_MODEL="${SWITCHBOARD_UPSTREAM_MODEL:-anthropic/claude-haiku-5-5}"
else
  STANDIN=true
  UPSTREAM_URL="http://127.0.0.1:$STANDIN_PORT/v1"
  UPSTREAM_MODEL="stand-in"
  UPSTREAM_KEY="stand-in"
fi

NAME=switchboard
MANAGEMENT=root:railgrid:system:management
WORKSPACE=root:railgrid:system:services:$NAME
AI_WORKSPACE=root:railgrid:system:addons:ai

# admin PATH ARGS...: kubectl as kcp's admin against the workspace at PATH.
admin() {
  local path="$1"; shift
  local server
  server="$(kubectl --kubeconfig="$ADMIN" config view --minify --context=root -o jsonpath='{.clusters[0].cluster.server}')"
  kubectl --kubeconfig="$ADMIN" --context=root --server="${server%/clusters/*}/clusters/$path" "$@"
}

init() {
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
  displayName: Switchboard
EOF
  admin "$MANAGEMENT" wait --for=condition=Ready --timeout=120s systemworkspace "$NAME"
  (umask 077; admin "$MANAGEMENT" get secret -n default "$NAME-kubeconfig" -o jsonpath='{.data.kubeconfig}' | base64 -d > "$STATE/service.kubeconfig")

  # Switchboard's own installer, with nothing but that kubeconfig.
  "$BIN" kcp-init --admin-kubeconfig="$STATE/service.kubeconfig" --kcp-system-workspace="$WORKSPACE" --output-dir="$STATE" --timeout=2m

  # What an operator configures in Switchboard's workspace (Management,
  # Services, Objects in the workspace).
  kubectl --kubeconfig="$STATE/service.kubeconfig" apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: upstream
  namespace: switchboard-system
stringData:
  apiKey: "$UPSTREAM_KEY"
---
apiVersion: switchboard.railgrid.ai/v1alpha1
kind: Backend
metadata:
  name: upstream
spec:
  type: OpenAICompatible
  url: $UPSTREAM_URL
  credentialsRef:
    namespace: switchboard-system
    name: upstream
    key: apiKey
  models:
  - name: default
    upstream: $UPSTREAM_MODEL
    inputWeight: 1
    outputWeight: 5
---
apiVersion: switchboard.railgrid.ai/v1alpha1
kind: AccessPolicy
metadata:
  name: free
spec:
  allow:
  - backend: upstream
    models:
    - name: default
  limits:
    defaultTokens: 2000000
    maxTokens: 2000000
    requestsPerMinute: 30
    maxConcurrent: 4
    maxOutputTokens: 65536
    maxRequestsPerCluster: 1
  approval: Auto
EOF

  # What every team workspace gets (Management, Seeds). The AI add-on's
  # objects appear where a workspace has bound it, which the dev loop does.
  admin "$MANAGEMENT" apply -f - <<EOF
apiVersion: management.railgrid.ai/v1alpha1
kind: WorkspaceSeed
metadata:
  name: $NAME
spec:
  bindings:
  - name: $NAME
    export:
      path: $WORKSPACE
      name: switchboard.railgrid.ai
    tenantAccess: ReadOnly
    permissionClaims:
    - group: ""
      resource: secrets
      verbs: ["get", "list", "watch", "create", "update", "delete"]
      selector:
        matchExpressions:
        - key: switchboard.railgrid.ai/request
          operator: Exists
  objects:
  - resource: requests
    manifest:
      apiVersion: switchboard.railgrid.ai/v1alpha1
      kind: Request
      metadata:
        name: free
        namespace: default
      spec:
        policy: free
        secrets:
        - name: switchboard-ai
          labels:
            railgrid.ai/owner: ai
  - resource: modelproviders
    whenBound:
    - path: $AI_WORKSPACE
      name: ai.providers.railgrid.ai
    manifest:
      apiVersion: ai.railgrid.ai/v1alpha1
      kind: ModelProvider
      metadata:
        name: railgrid
      spec:
        type: openai-compatible
        baseURL: $PUBLIC_URL/v1
        secretRef:
          name: switchboard-ai
          key: apiKey
  - resource: models
    whenBound:
    - path: $AI_WORKSPACE
      name: ai.providers.railgrid.ai
    manifest:
      apiVersion: ai.railgrid.ai/v1alpha1
      kind: Model
      metadata:
        name: railgrid
      spec:
        providerRef:
          name: railgrid
        model: default
        displayName: Railgrid
        default: true
EOF
  echo "switchboard: installed in $WORKSPACE, upstream $UPSTREAM_URL ($UPSTREAM_MODEL)"
}

# standin is an OpenAI-compatible upstream that says one line, streamed or not.
standin() {
  exec python3 -u "$(dirname "${BASH_SOURCE[0]}")/switchboard-standin.py" "$STANDIN_PORT"
}

run() {
  [[ -s "$STATE/control.kubeconfig" ]] || die "no $STATE/control.kubeconfig: run \`$(basename "$0") init\` first"
  if [[ "$STANDIN" == true ]]; then
    standin &
    # shellcheck disable=SC2064
    trap "kill $! 2>/dev/null || true" EXIT
  fi
  "$BIN" --mode=kcp --public-url="$PUBLIC_URL" \
    --proxy-bind-address="127.0.0.1:$PORT" \
    --health-probe-bind-address="127.0.0.1:$HEALTH_PORT" \
    --metrics-bind-address="127.0.0.1:$METRICS_PORT" \
    --leader-elect=true --leader-election-namespace=switchboard-system \
    --kubeconfig="$STATE/control.kubeconfig" \
    --kcp-system-kubeconfig="$STATE/system.kubeconfig"
}

case "${1:-}" in
  init) init ;;
  run) run ;;
  *) die "usage: switchboard.sh init|run" ;;
esac
