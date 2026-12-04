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

# Makes sure a kind cluster exists and writes its kubeconfig to a file of its
# own, leaving ~/.kube/config and its current context alone.
#
#   kind.sh <cluster name> <kubeconfig file>

set -o errexit -o nounset -o pipefail

[[ $# -eq 2 ]] || { echo "usage: kind.sh <cluster name> <kubeconfig file>" >&2; exit 1; }
name="$1" kubeconfig="$2"
command -v kind >/dev/null || { echo "kind.sh: kind is not installed (https://kind.sigs.k8s.io)" >&2; exit 1; }

mkdir -p "$(dirname "$kubeconfig")"
if ! kind get clusters 2>/dev/null | grep -qx "$name"; then
  echo "creating kind cluster $name"
  kind create cluster --name "$name" --kubeconfig "$kubeconfig" --wait 90s
fi
(umask 077; kind get kubeconfig --name "$name" >"$kubeconfig")
