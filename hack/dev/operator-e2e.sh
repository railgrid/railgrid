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

# Runs railgrid-operator on a kind cluster of its own, the way a user would
# install it: the chart, a Platform, PlatformAddons. It brings what the
# operator treats as the administrator's: Gateway API, a Gateway controller
# (Envoy Gateway), a Gateway with a certificate of a private CA, and a DNS
# answer inside the cluster for the platform's public name.
#
#   operator-e2e.sh cluster      the kind cluster, Gateway API, the Gateway, DNS
#   operator-e2e.sh images       build the images and load them into the cluster
#   operator-e2e.sh install      the chart
#   operator-e2e.sh platform     a minimal Platform, waited for until Ready
#   operator-e2e.sh addon NAME.. a PlatformAddon each, waited for until Ready
#   operator-e2e.sh check [ADDON [GROUP]]
#                                sign in through the public URL, bind the add-on
#                                (edges) in the user's workspace and fetch its
#                                pages through kcp
#   operator-e2e.sh up           cluster, images, install, platform, addon edges, check
#   operator-e2e.sh down         delete the kind cluster and the state directory
#   operator-e2e.sh env          print the variables for a shell (KUBECONFIG, URL)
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

host="railgrid.127.0.0.1.sslip.io"
url="https://$host:$port"
kubeconfig="$state/kubeconfig"
namespace="railgrid"
platform="railgrid"
operator_namespace="railgrid-system"
gateway_namespace="envoy-gateway-system"
gateway="railgrid"
gateway_api_version="${GATEWAY_API_VERSION:-v1.5.1}"
envoy_gateway_version="${ENVOY_GATEWAY_VERSION:-v1.8.3}"

die() { echo "operator-e2e: $*" >&2; exit 1; }
log() { echo "operator-e2e: $*" >&2; }
kc() { kubectl --kubeconfig "$kubeconfig" "$@"; }
h() { helm --kubeconfig "$kubeconfig" "$@"; }

for tool in kind kubectl helm docker openssl jq curl; do
  command -v "$tool" >/dev/null || die "$tool is not installed"
done

# --- cluster -----------------------------------------------------------------

# gateway_ca makes, once, a CA and a certificate of it for the platform's
# public name. The CA is what spec.gateway.caSecretRef names.
gateway_ca() {
  mkdir -p "$state/gateway"
  local dir="$state/gateway"
  if openssl x509 -in "$dir/tls.crt" -noout -checkend 86400 -checkhost "$host" >/dev/null 2>&1; then
    return
  fi
  (
    umask 077
    openssl req -x509 -nodes -newkey rsa:2048 -days 365 -keyout "$dir/ca.key" -out "$dir/ca.crt" \
      -subj "/CN=railgrid-operator-e2e gateway CA" \
      -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" >/dev/null 2>&1
    openssl req -nodes -newkey rsa:2048 -keyout "$dir/tls.key" -out "$dir/tls.csr" -subj "/CN=$host" >/dev/null 2>&1
    printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$host" >"$dir/ext.cnf"
    openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial \
      -days 365 -extfile "$dir/ext.cnf" -out "$dir/tls.crt" >/dev/null 2>&1
  )
}

# coredns has the cluster's DNS answer the platform's public name with the
# Gateway's Service. A public resolver answers 127.0.0.1 for it, which inside
# a pod is the pod itself; the hub and kcp have to reach the issuer under the
# very URL the tokens name.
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
$end"
  updated="$(printf '%s\n' "$without" | BLOCK="$block" awk 'NR == 1 { print; print ENVIRON["BLOCK"]; next } { print }')"
  [[ "$updated" == "$corefile" ]] && return
  kc -n kube-system patch configmap coredns --type merge \
    -p "$(jq -cn --arg corefile "$updated" '{data: {Corefile: $corefile}}')" >/dev/null
  # The reload plugin would pick it up within a minute; this does not wait.
  kc -n kube-system rollout restart deployment coredns >/dev/null
  kc -n kube-system rollout status deployment coredns --timeout 2m >/dev/null
  log "CoreDNS answers $host with $target"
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
YAML
  kc -n "$gateway_namespace" wait "gateway/$gateway" --for=condition=Programmed --timeout=5m >/dev/null

  local service
  service="$(kc -n "$gateway_namespace" get svc -l "gateway.envoyproxy.io/owning-gateway-name=$gateway" -o jsonpath='{.items[0].metadata.name}')"
  [[ -n "$service" ]] || die "Envoy Gateway created no Service for Gateway $gateway"
  coredns "$service.$gateway_namespace.svc.cluster.local"

  kc create namespace "$namespace" --dry-run=client -o yaml | kc apply -f - >/dev/null
  kc -n "$namespace" create secret generic gateway-ca --from-file=ca.crt="$state/gateway/ca.crt" \
    --dry-run=client -o yaml | kc apply -f - >/dev/null
  log "Gateway $gateway_namespace/$gateway is programmed for $url"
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

# --- platform ----------------------------------------------------------------

conditions() {
  kc -n "$namespace" get "$1" "$2" \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}' 2>/dev/null || true
}

# wait_ready KIND NAME TIMEOUT waits for the Ready condition and prints every
# condition when it does not come.
wait_ready() {
  local kind="$1" name="$2" timeout="$3"
  if ! kc -n "$namespace" wait "$kind/$name" --for=condition=Ready --timeout="$timeout" >/dev/null; then
    conditions "$kind" "$name" >&2
    die "$kind $name is not Ready after $timeout"
  fi
  log "$kind $name is Ready"
}

cmd_platform() {
  kc apply -f - >/dev/null <<YAML
apiVersion: operator.railgrid.ai/v1alpha1
kind: Platform
metadata:
  name: $platform
  namespace: $namespace
spec:
  version: $version
  externalURL: $url
  kcp:
    embedded:
      storage: 2Gi
  database:
    managed:
      storage: 1Gi
  gateway:
    parentRef:
      name: $gateway
      namespace: $gateway_namespace
    caSecretRef:
      name: gateway-ca
      key: ca.crt
YAML
  wait_ready platform "$platform" 15m
}

cmd_addon() {
  local name
  for name in "$@"; do
    kc apply -f - >/dev/null <<YAML
apiVersion: operator.railgrid.ai/v1alpha1
kind: PlatformAddon
metadata:
  name: $name
  namespace: $namespace
spec:
  platformRef:
    name: $platform
YAML
  done
  for name in "$@"; do
    wait_ready platformaddon "$name" 15m
  done
}

# --- check -------------------------------------------------------------------

cmd_check() {
  local addon="${1:-edges}" group="${2:-edges.railgrid.ai}"
  export DEV_URL="$url" DEV_USER="admin@railgrid.local"
  DEV_PASSWORD="$(kc -n "$namespace" get secret "$platform-dex-admin" -o jsonpath='{.data.password}' | base64 -d)"
  export DEV_PASSWORD
  # sign_in, k (kubectl against kcp as the user) and the tenancy helpers.
  # shellcheck source=hack/dev/lib.sh
  source "$repo/hack/dev/lib.sh"

  # The Gateway's certificate is verified here; lib.sh's helpers do not.
  curl -fsS --cacert "$state/gateway/ca.crt" -o /dev/null "$url/services/portal/" \
    || die "$url/services/portal/ does not answer"
  log "the portal answers at $url/services/portal/"

  TOKEN="$(sign_in)"
  [[ -n "$TOKEN" ]] || die "the login answered without an ID token"
  log "signed in as $DEV_USER through $url"

  local org workspace cluster_id
  org="$(organization)"
  [[ -n "$org" ]] || die "no organization for $DEV_USER"
  # retry prints no final newline, which read reports as a failure.
  read -r workspace cluster_id < <(retry team_workspaces "$org" | head -n 1) || true
  [[ -n "$workspace" && -n "$cluster_id" ]] || die "organization $org has no team workspace"
  log "organization $org, workspace $workspace (cluster $cluster_id)"

  local scope="/services/extensions/clusters/$org:$workspace"
  if ! k "$scope" get addonbindings "$addon" >/dev/null 2>&1; then
    k "$scope" create -f - >/dev/null <<YAML
apiVersion: extensions.railgrid.ai/v1alpha1
kind: AddonBinding
metadata:
  name: $addon
YAML
  fi
  log "add-on $addon is bound in workspace $workspace"

  # The add-on's pages are served by its server, which kcp reaches at the
  # URL init registered: an answer here went Gateway, kcp, add-on Service.
  local page="$url/clusters/$cluster_id/apis/$group/v1alpha1/ui/main.js" code=""
  for _ in $(seq 60); do
    code="$(curl -sS --cacert "$state/gateway/ca.crt" -H "Authorization: Bearer $TOKEN" -o /dev/null -w '%{http_code}' "$page" || true)"
    [[ "$code" == 200 ]] && break
    sleep 2
  done
  [[ "$code" == 200 ]] || die "GET $page: $code, want 200: kcp does not reach the $addon add-on's server"
  log "kcp serves the $addon add-on's pages from workspace $workspace"
}

# --- the rest ----------------------------------------------------------------

cmd_env() {
  cat <<EOF
export KUBECONFIG=$kubeconfig
export OPERATOR_E2E_URL=$url
export OPERATOR_E2E_CA=$state/gateway/ca.crt
EOF
}

cmd_down() {
  if kind get clusters 2>/dev/null | grep -qx "$cluster"; then
    kind delete cluster --name "$cluster"
  fi
  rm -rf "$state"
}

cmd_up() {
  cmd_cluster
  cmd_images
  cmd_install
  cmd_platform
  cmd_addon edges
  cmd_check edges
}

[[ $# -ge 1 ]] || die "usage: operator-e2e.sh cluster|images|install|platform|addon|check|up|down|env"
command="$1"; shift
case "$command" in
  cluster|images|install|platform|addon|check|up|down|env) "cmd_$command" "$@" ;;
  *) die "unknown command: $command" ;;
esac
