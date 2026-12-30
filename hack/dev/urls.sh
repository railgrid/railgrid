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

# Prints where the dev stack answers and the files to reach it with. `make
# tilt` prints it before Tilt starts; `make dev-urls` prints it again. The
# Makefile passes its addresses in the environment; the defaults are its own.

set -euo pipefail

DEV_URL=${DEV_URL:-https://console.127.0.0.1.sslip.io:8443}
API_URL=${API_URL:-https://api.127.0.0.1.sslip.io:6443}
PORTAL_DEV_URL=${PORTAL_DEV_URL:-http://localhost:3000}
DEV_APPS_DOMAIN=${DEV_APPS_DOMAIN:-apps.127.0.0.1.sslip.io}
DEV_APPS_PORT=${DEV_APPS_PORT:-10443}
KCP_DATA_DIR=${KCP_DATA_DIR:-.kcp}
DEV_KRO_KUBECONFIG=${DEV_KRO_KUBECONFIG:-$KCP_DATA_DIR/kro-kind.kubeconfig}
TILT_PORT=${TILT_PORT:-10350}

root=$(pwd)

# file <path>: the absolute path, or a note when it is not there yet.
file() {
	local path=$1
	case $path in /*) ;; *) path=$root/$path ;; esac
	if [ -e "$path" ]; then
		printf '%s' "$path"
	else
		printf '%s  (not there yet; rerun: make dev-urls)' "$path"
	fi
}

cat <<EOF

Railgrid (available once Tilt has finished deploying):

  Console         $DEV_URL/
    username      admin@example.com
    password      password
    other users   alice@example.com, bob@example.com (same password)
  kcp API         $API_URL
  Dex             https://localhost:5554/dex
  Portal (Vite)   $PORTAL_DEV_URL/
  Apps            https://<app>.$DEV_APPS_DOMAIN:$DEV_APPS_PORT/
  Switchboard     http://localhost:8096  (when its checkout is found)
  Metering API    http://localhost:8104  (when its checkout is found)
  Tilt UI         http://localhost:$TILT_PORT/

  CA certificate  $(file certs/apiserver.crt)
  kcp kubeconfig  $(file "$KCP_DATA_DIR/admin.kubeconfig")
  kind kubeconfig $(file "$DEV_KRO_KUBECONFIG")
  CLI sign-in     make dev-login

EOF
