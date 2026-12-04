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
#   edge.sh <kubernetes|server> <name> <env file> <agent state dir>
#       that edge in the dev user's first team workspace, created if it is not
#       there, and what its agent needs to connect written to the env file
#       (the RAILGRID_AGENT_* variables railgrid-agent reads)
#
# The join token is single-use: once an agent has enrolled, the edge has none
# and the agent uses what it saved in its state dir. If that state is gone
# too, a fresh token is asked for.
#
# It needs the dev stack with Dex (see lib.sh), and the edges add-on bound in
# the workspace (`make edges-dev-init`).

# shellcheck source=hack/dev/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -eq 4 ]] || die "usage: edge.sh <kubernetes|server> <name> <env file> <agent state dir>"
kind="$1" name="$2" env_file="$3" state_dir="$4"
case "$kind" in
  kubernetes) resource=kubernetesclusters api_kind=KubernetesCluster ;;
  server)     resource=linuxservers       api_kind=LinuxServer ;;
  *) die "unknown kind $kind: kubernetes or server" ;;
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

status() { k "$at" get "$resource" "$name" -o "jsonpath={.status.$1}"; }

# An edge is ready for an agent once it has a join token, or once an agent has
# used it (the token is cleared and its hash stays).
ready() { [[ -n "$(status joinToken)$(status joinTokenHash)" ]] && echo yes; }
retry ready >/dev/null

token="$(status joinToken)"
saved="$state_dir/agents/$cluster.$resource.$name.json"
if [[ -z "$token" && ! -s "$saved" ]]; then
  echo "edge $name: its join token is used and the agent's state is gone; asking for a new token"
  k "$at" annotate "$resource" "$name" edges.railgrid.ai/regenerate-join-token=true --overwrite >/dev/null
  token="$(retry status joinToken)"
fi

mkdir -p "$(dirname "$env_file")"
(umask 077; cat >"$env_file" <<EOF
RAILGRID_AGENT_CLUSTER=$cluster
RAILGRID_AGENT_KIND=$kind
RAILGRID_AGENT_NAME=$name
RAILGRID_AGENT_TOKEN=$token
EOF
)
if [[ -n "$token" ]]; then
  echo "edge $name: waiting for its agent; join token written to $env_file"
else
  echo "edge $name: its agent has enrolled before and will use $saved"
fi
