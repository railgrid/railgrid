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

# The one step of using a core add-on that is a person's in the portal, done
# as the dev user so the local loop (Tiltfile, "Add-ons") needs no clicks:
#
#   addon.sh bind <add-on>
#       that add-on bound in every team workspace of the dev user's
#       organization
#
# It needs the dev stack with Dex (see lib.sh).

# shellcheck source=hack/dev/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -eq 2 && "$1" == bind ]] || die "usage: addon.sh bind <add-on>"
addon="$2"

TOKEN="$(sign_in)"
[[ -n "$TOKEN" ]] || die "the login answered without an ID token"
org="$(organization)"

workspaces="$(team_workspaces "$org" | awk '{print $1}')"
for workspace in $workspaces; do
  scope="/services/extensions/clusters/$org:$workspace"
  if k "$scope" get addonbindings "$addon" >/dev/null 2>&1; then
    echo "add-on $addon: already bound in workspace $workspace"
    continue
  fi
  k "$scope" create -f - >/dev/null <<EOF
apiVersion: extensions.railgrid.ai/v1alpha1
kind: AddonBinding
metadata:
  name: $addon
EOF
  echo "add-on $addon: bound in workspace $workspace"
done
