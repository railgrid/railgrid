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

# A dev edge, as the dev user creates one in the portal, so the local loop
# (Tiltfile, "Edges") needs no clicks:
#
#   edge.sh <kubernetes|server|macos|windows> <name> <env file> <agent state dir>
#       that edge in the dev user's first team workspace, created if it is not
#       there, and what its agent needs to connect written to the env file
#       (RAILGRID_AGENT_CREDENTIAL, which railgrid-agent reads)
#
# The credential is the edge's own: the add-on keeps an identity for every
# edge, and the edge's agent-credential verb hands its token out, as the
# console does. It works for as long as the edge exists. The state dir holds
# only the SSH key a server agent generates.
#
# It needs the dev stack with Dex (see lib.sh), and the edges add-on bound in
# the workspace (`make edges-dev-init`).

# shellcheck source=hack/dev/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -eq 4 ]] || die "usage: edge.sh <kubernetes|server|macos|windows> <name> <env file> <agent state dir>"
kind="$1" name="$2" env_file="$3" state_dir="$4"
case "$kind" in
  kubernetes) resource=kubernetesclusters api_kind=KubernetesCluster ;;
  server)     resource=linuxservers       api_kind=LinuxServer ;;
  macos)      resource=macosservers       api_kind=MacOSServer ;;
  windows)    resource=windowsservers     api_kind=WindowsServer ;;
  *) die "unknown kind $kind: kubernetes, server, macos or windows" ;;
esac

TOKEN="$(sign_in)"
[[ -n "$TOKEN" ]] || die "the login answered without an ID token"
org="$(organization)"
read -r workspace cluster <<<"$(retry team_workspaces "$org" | head -n 1)"
[[ -n "${cluster:-}" ]] || die "organization $org has no team workspace with a cluster yet"
at="/clusters/$cluster"

if ! k "$at" get "$resource" "$name" >/dev/null 2>&1; then
  k "$at" create -f - >/dev/null <<EOF || die "creating $resource/$name in workspace $workspace (is the edges add-on bound there? make edges-dev-init)"
apiVersion: edges.railgrid.ai/v1alpha1
kind: $api_kind
metadata:
  name: $name
spec: {}
EOF
  echo "edge $name: created in workspace $workspace ($cluster)"
fi

# The edge's identity is made by the add-on's reconciler, so the verb answers
# 503 for a moment after the edge is created.
credential() {
  curl -fsSk -H "Authorization: Bearer $TOKEN" \
    "$API_URL$at/apis/edges.railgrid.ai/v1alpha1/$resource/$name/agent-credential" \
    | sed -n 's/.*"credential":"\([^"]*\)".*/\1/p'
}
token="$(retry credential)"

mkdir -p "$(dirname "$env_file")" "$state_dir"
(umask 077; cat >"$env_file" <<EOF
RAILGRID_AGENT_CREDENTIAL=$token
EOF
)
echo "edge $name: waiting for its agent; credential written to $env_file"
