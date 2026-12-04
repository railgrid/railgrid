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
# It signs in the way a browser does (the hub's login, the Dex form), so it
# needs the dev stack with Dex: `tilt up`, or run-hub-oidc + run-dex.

set -o errexit -o nounset -o pipefail

DEV_URL="${DEV_URL:-https://console.127.0.0.1.sslip.io:6443}"
DEV_USER="${DEV_USER:-admin@example.com}"
DEV_PASSWORD="${DEV_PASSWORD:-password}"

die() { echo "addon.sh: $*" >&2; exit 1; }

# sign_in prints an ID token for the dev user. The login is the hub's own, so
# a first run also creates the User and their organization.
sign_in() {
  local jar url callback="http://127.0.0.1:1/callback" hop
  jar="$(mktemp)"
  # shellcheck disable=SC2064
  trap "rm -f '$jar'" RETURN
  # The hub redirects to Dex, which lands on its login form.
  url="$(curl -fsSk -c "$jar" -b "$jar" -L -o /dev/null -w '%{url_effective}' \
    "$DEV_URL/services/authentication/authorize?p=1&s=dev-addon&v=$(openssl rand -hex 32)")"
  # Posting the form leads, over a few redirects, to the callback the login
  # was started for. That one is not followed: it carries the answer.
  url="$(curl -fsSk -c "$jar" -b "$jar" -o /dev/null -w '%{redirect_url}' \
    --data-urlencode "login=$DEV_USER" --data-urlencode "password=$DEV_PASSWORD" "$url")"
  for hop in 1 2 3 4 5; do
    case "$url" in
      "$callback"*) break ;;
      "") die "signing in as $DEV_USER failed (wrong password, or not the dev Dex?)" ;;
    esac
    url="$(curl -fsSk -c "$jar" -b "$jar" -o /dev/null -w '%{redirect_url}' "$url")"
  done
  [[ "$url" == "$callback"* ]] || die "the login did not come back after $hop redirects: $url"
  local response="${url#*response=}"
  # base64url, unpadded or not, to the JSON the hub answers a login with.
  response="$(printf '%s' "$response" | tr '_-' '/+')"
  while (( ${#response} % 4 )); do response+="="; done
  printf '%s' "$response" | openssl base64 -d -A | sed -n 's/.*"idToken":"\([^"]*\)".*/\1/p'
}

# k PATH ARGS... is kubectl as the dev user against kcp at PATH.
k() {
  local path="$1"; shift
  kubectl --server="$DEV_URL$path" --token="$TOKEN" --insecure-skip-tls-verify "$@"
}

# retry COMMAND... until it prints something; a first sign-in provisions the
# organization in the background.
retry() {
  local out
  for _ in $(seq 60); do
    out="$("$@" 2>/dev/null || true)"
    if [[ -n "$out" ]]; then printf '%s' "$out"; return; fi
    sleep 1
  done
  die "nothing after 60s from: $*"
}

organization() {
  retry k /services/tenancy get organizations -o 'jsonpath={.items[0].metadata.name}'
}

[[ $# -eq 2 && "$1" == bind ]] || die "usage: addon.sh bind <add-on>"
addon="$2"

TOKEN="$(sign_in)"
[[ -n "$TOKEN" ]] || die "the login answered without an ID token"
org="$(organization)"

workspaces="$(k "/services/tenancy/clusters/$org" get workspaces \
  -o 'jsonpath={range .items[*]}{.metadata.name}{"\n"}{end}' | grep -v '^addon-' || true)"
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
