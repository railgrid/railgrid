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

# The steps of using a core add-on that are a person's in the portal, done as
# the dev user so the local loop (Tiltfile, "Add-ons") needs no clicks:
#
#   addon.sh bind <add-on>
#       that add-on bound in every team workspace of the dev user's
#       organization
#   addon.sh retire-apps
#       the binding of the old standalone apps add-on removed from those
#       workspaces. Its APIs are the agents add-on's now, but a workspace that
#       still binds the old one keeps sending them to a server that is gone. A
#       workspace with Projects is left alone: they belong to the old export
#       and would not move to the new one.
#
# It needs the dev stack with Dex (see lib.sh).

# shellcheck source=hack/dev/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

case "$#:${1:-}" in
  2:bind) addon="$2" ;;
  1:retire-apps) addon="" ;;
  *) die "usage: addon.sh bind <add-on> | addon.sh retire-apps" ;;
esac

TOKEN="$(sign_in)"
[[ -n "$TOKEN" ]] || die "the login answered without an ID token"
org="$(organization)"
workspaces="$(team_workspaces "$org")"

if [[ "$1" == retire-apps ]]; then
  while read -r workspace cluster; do
    [[ -n "$workspace" ]] || continue
    scope="/services/extensions/clusters/$org:$workspace"
    found="$(k "$scope" get addonbindings apps --ignore-not-found -o name </dev/null)"
    if [[ -z "$found" ]]; then
      echo "apps: not bound in workspace $workspace"
      continue
    fi
    # A list that fails stops the script: no answer is not "no Projects".
    projects="$(k "/clusters/$cluster" get projects.apps.ai.railgrid.ai -o name </dev/null)"
    if [[ -n "$projects" ]]; then
      echo "apps: workspace $workspace has Projects, left bound:" $projects >&2
      continue
    fi
    k "$scope" delete addonbindings apps </dev/null >/dev/null
    echo "apps: unbound from workspace $workspace"
  done <<<"$workspaces"
  exit 0
fi

# conflicts CLUSTER says which of the add-on's APIs another binding holds.
conflicts() {
  k "/clusters/$1" get apibindings.apis.kcp.io "$addon" \
    -o 'jsonpath={.status.conditions[?(@.type=="BindingUpToDate")].message}' 2>/dev/null || true
}

while read -r workspace cluster; do
  [[ -n "$workspace" ]] || continue
  scope="/services/extensions/clusters/$org:$workspace"
  if k "$scope" get addonbindings "$addon" </dev/null >/dev/null 2>&1; then
    echo "add-on $addon: already bound in workspace $workspace"
    conflict="$(conflicts "$cluster" </dev/null)"
    if [[ "$conflict" == *"bound by other"* ]]; then
      echo "add-on $addon: WARNING, incomplete in workspace $workspace: $conflict" >&2
      [[ "$addon" != agents ]] || echo "add-on $addon: if the old apps add-on holds them, run: make retire-apps-dev" >&2
    fi
    continue
  fi
  k "$scope" create -f - >/dev/null <<EOF
apiVersion: extensions.railgrid.ai/v1alpha1
kind: AddonBinding
metadata:
  name: $addon
EOF
  echo "add-on $addon: bound in workspace $workspace"
done <<<"$workspaces"
