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

# Brings what test/e2e/operator needs to run railgrid-operator end to end on
# a kind cluster of its own: the cluster, what the operator treats as the
# administrator's (Gateway API, a Gateway controller (Envoy Gateway), a
# Gateway with a certificate of a private CA, and a DNS answer inside the
# cluster for the platform's public name), the images, and the operator's
# chart. The suite then creates the Platform and the add-ons and checks
# them; `make e2e-operator` runs both.
#
#   operator-e2e.sh cluster      the kind cluster, Gateway API, the Gateway, DNS
#   operator-e2e.sh images       build the images and load them into the cluster
#   operator-e2e.sh install      the chart
#   operator-e2e.sh env          print the variables the suite reads (and
#                                KUBECONFIG), for `eval "$(... env)"`
#   operator-e2e.sh down         delete the kind cluster and the state directory
#
# Environment:
#   OPERATOR_E2E_CLUSTER  kind cluster name (railgrid-operator-e2e)
#   OPERATOR_E2E_STATE    where the kubeconfig and the Gateway's CA are kept (.kcp/operator-e2e)
#   OPERATOR_E2E_PORT     the one host port, the Gateway's; also its port inside
#                         the cluster, so it is a NodePort (31443)
#   OPERATOR_E2E_VERSION  the image tag built, loaded and set as spec.version (operator-e2e)
#   OPERATOR_E2E_ADDONS   add-on images `images` builds (edges)
#   OPERATOR_E2E_SKIP_BUILD  set: `images` loads the images the host already
#                         has under that tag and builds nothing
#
# The kubeconfig is a file of the state directory; ~/.kube/config is never
# touched. Nothing is pushed to a registry.

set -o errexit -o nounset -o pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cluster="${OPERATOR_E2E_CLUSTER:-railgrid-operator-e2e}"
state="${OPERATOR_E2E_STATE:-$repo/.kcp/operator-e2e}"
port="${OPERATOR_E2E_PORT:-31443}"
version="${OPERATOR_E2E_VERSION:-operator-e2e}"
addon_images="${OPERATOR_E2E_ADDONS:-edges}"

# Two hosts on the one listener port: the console (the hub's) and kcp's API.
host="railgrid.127.0.0.1.sslip.io"
url="https://$host:$port"
api_host="api.127.0.0.1.sslip.io"
api_url="https://$api_host:$port"
kubeconfig="$state/kubeconfig"
operator_namespace="railgrid-system"
gateway_namespace="envoy-gateway-system"
gateway="railgrid"
gateway_api_version="${GATEWAY_API_VERSION:-v1.5.1}"
envoy_gateway_version="${ENVOY_GATEWAY_VERSION:-v1.8.3}"

die() { echo "operator-e2e: $*" >&2; exit 1; }
log() { echo "operator-e2e: $*" >&2; }
kc() { kubectl --kubeconfig "$kubeconfig" "$@"; }
h() { helm --kubeconfig "$kubeconfig" "$@"; }

for tool in kind kubectl helm docker openssl jq; do
  command -v "$tool" >/dev/null || die "$tool is not installed"
done

# --- cluster -----------------------------------------------------------------

# gateway_ca makes, once, a CA and a certificate of it for the platform's
# public name. The CA is what spec.gateway.caSecretRef names.
gateway_ca() {
  mkdir -p "$state/gateway"
  local dir="$state/gateway"
  if openssl x509 -in "$dir/tls.crt" -noout -checkend 86400 -checkhost "$host" >/dev/null 2>&1 &&
    openssl x509 -in "$dir/tls.crt" -noout -checkhost "$api_host" >/dev/null 2>&1; then
    return
  fi
  (
    umask 077
    openssl req -x509 -nodes -newkey rsa:2048 -days 365 -keyout "$dir/ca.key" -out "$dir/ca.crt" \
      -subj "/CN=railgrid-operator-e2e gateway CA" \
      -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" >/dev/null 2>&1
    openssl req -nodes -newkey rsa:2048 -keyout "$dir/tls.key" -out "$dir/tls.csr" -subj "/CN=$host" >/dev/null 2>&1
    printf 'subjectAltName=DNS:%s,DNS:%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$host" "$api_host" >"$dir/ext.cnf"
    openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial \
      -days 365 -extfile "$dir/ext.cnf" -out "$dir/tls.crt" >/dev/null 2>&1
  )
}

# coredns has the cluster's DNS answer the platform's public names with the
# Gateway's Service. A public resolver answers 127.0.0.1 for them, which
# inside a pod is the pod itself; the hub and kcp have to reach the issuer
# under the very URL the tokens name.
coredns() {
  local target="$1" corefile without updated block
  local start="    # railgrid-operator-e2e" end="    # railgrid-operator-e2e-end"
  corefile="$(kc -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
  without="$(printf '%s\n' "$corefile" | awk -v start="$start" -v end="$end" '
    $0 == start { skip = 1; next }
    skip && $0 == end { skip = 0; next }
    !skip { print }
  ')"
  block="$start
    rewrite name exact $host $target
    rewrite name exact $api_host $target
$end"
  updated="$(printf '%s\n' "$without" | BLOCK="$block" awk 'NR == 1 { print; print ENVIRON["BLOCK"]; next } { print }')"
  [[ "$updated" == "$corefile" ]] && return
  kc -n kube-system patch configmap coredns --type merge \
    -p "$(jq -cn --arg corefile "$updated" '{data: {Corefile: $corefile}}')" >/dev/null
  # The reload plugin would pick it up within a minute; this does not wait.
  kc -n kube-system rollout restart deployment coredns >/dev/null
  kc -n kube-system rollout status deployment coredns --timeout 2m >/dev/null
  log "CoreDNS answers $host and $api_host with $target"
}

cmd_cluster() {
  mkdir -p "$state"
  if ! kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
      die "port $port is in use; set OPERATOR_E2E_PORT to a free port of 30000-32767"
    fi
    log "creating kind cluster $cluster (https on 127.0.0.1:$port)"
    kind create cluster --name "$cluster" --kubeconfig "$kubeconfig" --wait 120s --config - <<YAML
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: $port
        hostPort: $port
        listenAddress: 127.0.0.1
        protocol: TCP
YAML
  fi
  (umask 077; kind get kubeconfig --name "$cluster" >"$kubeconfig")

  log "installing Gateway API $gateway_api_version and Envoy Gateway $envoy_gateway_version"
  kc apply --server-side -f \
    "https://github.com/kubernetes-sigs/gateway-api/releases/download/$gateway_api_version/standard-install.yaml" >/dev/null
  local tmp
  tmp="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf '$tmp'" RETURN
  helm pull oci://docker.io/envoyproxy/gateway-crds-helm --version "$envoy_gateway_version" --untar --untardir "$tmp" >/dev/null
  helm template eg-crds "$tmp/gateway-crds-helm" --set crds.gatewayAPI.enabled=false --set crds.envoyGateway.enabled=true \
    | kc apply --server-side -f - >/dev/null
  h upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm --version "$envoy_gateway_version" \
    --namespace "$gateway_namespace" --create-namespace --set crds.enabled=false --wait --timeout 5m >/dev/null

  gateway_ca
  kc -n "$gateway_namespace" create secret tls "$gateway-tls" --cert="$state/gateway/tls.crt" --key="$state/gateway/tls.key" \
    --dry-run=client -o yaml | kc apply -f - >/dev/null

  # The listener's port is the public one: the issuer URL carries it, and pods
  # reach the issuer at that URL through the Gateway's Service, whose port is
  # the listener's. The node port is the same number again so that kind's one
  # port mapping lands on it.
  kc apply -f - >/dev/null <<YAML
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: eg
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata:
  name: $gateway
  namespace: $gateway_namespace
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyService:
        type: NodePort
        patch:
          type: StrategicMerge
          value:
            spec:
              ports:
                - port: $port
                  nodePort: $port
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: $gateway
  namespace: $gateway_namespace
spec:
  gatewayClassName: eg
  infrastructure:
    parametersRef:
      group: gateway.envoyproxy.io
      kind: EnvoyProxy
      name: $gateway
  listeners:
    - name: https
      hostname: "$host"
      port: $port
      protocol: HTTPS
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: $gateway-tls
      allowedRoutes:
        namespaces:
          from: All
    - name: https-api
      hostname: "$api_host"
      port: $port
      protocol: HTTPS
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: $gateway-tls
      allowedRoutes:
        namespaces:
          from: All
YAML
  kc -n "$gateway_namespace" wait "gateway/$gateway" --for=condition=Programmed --timeout=5m >/dev/null

  local service
  service="$(kc -n "$gateway_namespace" get svc -l "gateway.envoyproxy.io/owning-gateway-name=$gateway" -o jsonpath='{.items[0].metadata.name}')"
  [[ -n "$service" ]] || die "Envoy Gateway created no Service for Gateway $gateway"
  coredns "$service.$gateway_namespace.svc.cluster.local"

  log "Gateway $gateway_namespace/$gateway is programmed for $url and $api_url"
}

# --- images ------------------------------------------------------------------

cmd_images() {
  local targets=(docker-build-operator docker-build-dex-release docker-build-hub) images=(operator dex hub) name
  for name in $addon_images "$@"; do
    targets+=("docker-build-$name")
    images+=("$name")
  done
  if [[ -z "${OPERATOR_E2E_SKIP_BUILD:-}" ]]; then
    make -C "$repo" "${targets[@]}" VERSION="$version"
  fi
  for name in "${images[@]}"; do
    kind load docker-image --name "$cluster" "ghcr.io/railgrid/railgrid-$name:$version"
  done
  # The managed Postgres' image, when the host has it: the cluster then need
  # not pull it.
  if docker image inspect postgres:17 >/dev/null 2>&1; then
    kind load docker-image --name "$cluster" postgres:17
  fi
}

# --- install -----------------------------------------------------------------

cmd_install() {
  h upgrade --install railgrid-operator "$repo/deploy/charts/railgrid-operator" \
    --namespace "$operator_namespace" --create-namespace \
    --set image.tag="$version" --wait --timeout 3m "$@" >/dev/null
  log "the operator runs in namespace $operator_namespace"
}

# --- the rest ----------------------------------------------------------------

# cmd_env prints what test/e2e/operator reads, and KUBECONFIG for kubectl.
cmd_env() {
  cat <<EOF
export KUBECONFIG=$kubeconfig
export OPERATOR_E2E_KUBECONFIG=$kubeconfig
export OPERATOR_E2E_URL=$url
export OPERATOR_E2E_API_URL=$api_url
export OPERATOR_E2E_CA=$state/gateway/ca.crt
export OPERATOR_E2E_VERSION=$version
export OPERATOR_E2E_GATEWAY=$gateway_namespace/$gateway
export OPERATOR_E2E_OPERATOR=$operator_namespace/railgrid-operator
EOF
}

cmd_down() {
  if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    kind delete cluster --name "$cluster"
  fi
  rm -rf "$state"
}

[[ $# -ge 1 ]] || die "usage: operator-e2e.sh cluster|images|install|env|down"
command="$1"; shift
case "$command" in
  cluster|images|install|env|down) "cmd_$command" "$@" ;;
  *) die "unknown command: $command" ;;
esac
