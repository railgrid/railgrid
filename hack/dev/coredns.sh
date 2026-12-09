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

# Makes the dev runtime cluster's CoreDNS answer every <name>.<domain> with
# <ip> (the Gateway's Service), in one block between markers, replaced on
# every run. CoreDNS's reload plugin picks the change up.
#
#   coredns.sh <kubeconfig> <domain> <ip>
#
# With --alias it answers one name as another resolves, in a block of its
# own: the console's public name, which sslip.io resolves to loopback, as
# host.docker.internal, the host the console runs on.
#
#   coredns.sh <kubeconfig> --alias <name> <target>
#
# With --host it answers one exact name with <ip>. With --host-gateway it
# ensures host.docker.internal resolves inside the kind cluster: a no-op when
# the kind node already resolves it (Docker Desktop), otherwise --host with
# the node's Docker bridge gateway IP (native Linux Docker Engine).
#
#   coredns.sh <kubeconfig> --host <name> <ip>
#   coredns.sh <kubeconfig> --host-gateway <kind-cluster>

set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: coredns.sh <kubeconfig> <domain> <ip> | coredns.sh <kubeconfig> --alias <name> <target> | coredns.sh <kubeconfig> --host <name> <ip> | coredns.sh <kubeconfig> --host-gateway <cluster>" >&2
  exit 1
}
[[ $# -ge 3 ]] || usage
kubeconfig="$1"
kubectl=(kubectl --kubeconfig "$kubeconfig")
mode=""
if [[ "$2" == "--alias" ]]; then
  [[ $# -eq 4 ]] || usage
  mode="alias"
  name="$3" target="$4"
  [[ "$name" =~ ^[a-z0-9.-]+$ && "$target" =~ ^[a-z0-9.-]+$ ]] || { echo "invalid alias: $name -> $target" >&2; exit 1; }
  start="    # railgrid-alias-$name"
  end="    # railgrid-alias-$name-end"
  block="$start
    rewrite name exact $name $target
$end"
elif [[ "$2" == "--host" || "$2" == "--host-gateway" ]]; then
  mode="host"
  if [[ "$2" == "--host-gateway" ]]; then
    [[ $# -eq 3 ]] || usage
    cluster="$3"
    node="$(kind get nodes --name "$cluster" 2>/dev/null | head -n 1 || true)"
    [[ -n "$node" ]] || node="${cluster}-control-plane"
    if docker exec "$node" getent ahostsv4 host.docker.internal >/dev/null 2>&1; then
      exit 0
    fi
    ip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{if .Gateway}}{{.Gateway}}{{"\n"}}{{end}}{{end}}' "$node" | awk 'NF { print; exit }')"
    [[ "$ip" =~ ^[0-9.]+$ ]] || { echo "coredns.sh: could not determine Docker gateway IP for kind node $node" >&2; exit 1; }
    name="host.docker.internal"
  else
    [[ $# -eq 4 ]] || usage
    name="$3" ip="$4"
  fi
  [[ "$name" =~ ^[a-z0-9.-]+$ ]] || { echo "invalid host: $name" >&2; exit 1; }
  [[ "$ip" =~ ^[0-9.]+$ ]] || { echo "invalid IP: $ip" >&2; exit 1; }
  start="    # railgrid-host-$name"
  end="    # railgrid-host-$name-end"
  escaped="${name//./\\.}"
  block="$start
    template IN A {
        match ^$escaped\\.\$
        answer \"{{ .Name }} 60 IN A $ip\"
        fallthrough
    }
$end"
else
  [[ $# -eq 3 ]] || usage
  mode="domain"
  domain="$2" ip="$3"
  [[ "$domain" =~ ^[a-z0-9.-]+$ ]] || { echo "invalid domain: $domain" >&2; exit 1; }
  [[ "$ip" =~ ^[0-9.]+$ ]] || { echo "invalid IP: $ip" >&2; exit 1; }
  start="    # railgrid-apps-domain"
  end="    # railgrid-apps-domain-end"
  escaped="${domain//./\\.}"
  block="$start
    template IN A {
        match ^[^.]+\\.$escaped\\.\$
        answer \"{{ .Name }} 60 IN A $ip\"
        fallthrough
    }
$end"
fi

corefile="$("${kubectl[@]}" -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
# The Corefile without a block of ours, which goes in after its first line
# (".:53 {").
without="$(printf '%s\n' "$corefile" | awk -v start="$start" -v end="$end" '
  $0 == start { skip = 1; next }
  skip && $0 == end { skip = 0; next }
  !skip { print }
')"
updated="$(printf '%s\n' "$without" | BLOCK="$block" awk 'NR == 1 { print; print ENVIRON["BLOCK"]; next } { print }')"
[[ "$updated" == "$corefile" ]] && exit 0
if [[ -n "${DRY_RUN:-}" ]]; then
  printf '%s\n' "$updated"
  exit 0
fi
patch="$(jq -cn --arg corefile "$updated" '{data: {Corefile: $corefile}}')"
"${kubectl[@]}" -n kube-system patch configmap coredns --type merge -p "$patch" >/dev/null
case "$mode" in
  alias) echo "CoreDNS answers $name as $target" ;;
  host)  echo "CoreDNS answers $name with $ip" ;;
  *)     echo "CoreDNS answers *.$domain with $ip" ;;
esac
