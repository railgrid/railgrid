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

# Gives the dev runtime cluster the Gateway an Instance's routes attach to:
# Envoy Gateway, and one Gateway on <port> with two listeners. HTTPS
# terminates TLS for *.<domain> with a self-signed certificate kept in
# <state dir> (an app's HTTPRoute); TLS passes the connection through
# untouched to an add-on's TLSRoute, whose server holds its own certificate
# and must see kcp's client certificate. Both share the port: Envoy picks the
# listener by the SNI name, a TLSRoute's exact host before the wildcard.
# Run it again to bring it up to date.
#
#   gateway.sh <kubeconfig> <namespace> <gateway> <domain> <port> <state dir>

set -o errexit -o nounset -o pipefail

[[ $# -eq 6 ]] || { echo "usage: gateway.sh <kubeconfig> <namespace> <gateway> <domain> <port> <state dir>" >&2; exit 1; }
kubeconfig="$1" namespace="$2" gateway="$3" domain="$4" port="$5" state="$6"
version="${ENVOY_GATEWAY_VERSION:-v1.8.3}"
kubectl=(kubectl --kubeconfig "$kubeconfig")

# The certificate: one wildcard for the domain, made once.
mkdir -p "$state"
if ! openssl x509 -in "$state/tls.crt" -noout -checkend 86400 -checkhost "*.$domain" >/dev/null 2>&1; then
  (umask 077; openssl req -x509 -nodes -newkey rsa:2048 -days 365 \
    -keyout "$state/tls.key" -out "$state/tls.crt" -subj "/CN=*.$domain" \
    -addext "subjectAltName=DNS:*.$domain" -addext "extendedKeyUsage=serverAuth" >/dev/null 2>&1)
fi

# Envoy Gateway. Its own CRDs come from their chart; the Gateway API ones are
# already in the cluster (dev-kro-up).
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
helm pull oci://docker.io/envoyproxy/gateway-crds-helm --version "$version" --untar --untardir "$tmp" >/dev/null
helm template eg-crds "$tmp/gateway-crds-helm" --set crds.gatewayAPI.enabled=false --set crds.envoyGateway.enabled=true \
  | "${kubectl[@]}" apply --server-side -f - >/dev/null
helm upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm --version "$version" \
  --kubeconfig "$kubeconfig" --namespace "$namespace" --create-namespace --set crds.enabled=false --wait --timeout 5m >/dev/null

"${kubectl[@]}" -n "$namespace" create secret tls "$gateway-tls" --cert="$state/tls.crt" --key="$state/tls.key" \
  --dry-run=client -o yaml | "${kubectl[@]}" apply -f - >/dev/null

# The Service in front of Envoy stays a ClusterIP: the host reaches it through
# a port-forward (Tilt's kro-apps).
"${kubectl[@]}" apply -f - >/dev/null <<YAML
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
  namespace: $namespace
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyService:
        type: ClusterIP
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: $gateway
  namespace: $namespace
spec:
  gatewayClassName: eg
  infrastructure:
    parametersRef:
      group: gateway.envoyproxy.io
      kind: EnvoyProxy
      name: $gateway
  listeners:
    - name: https
      hostname: "*.$domain"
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
    # No hostname: it may not repeat the HTTPS listener's on the same port,
    # and each TLSRoute names its own host.
    - name: addons
      port: $port
      protocol: TLS
      tls:
        mode: Passthrough
      allowedRoutes:
        namespaces:
          from: All
        kinds:
          - kind: TLSRoute
YAML
"${kubectl[@]}" -n "$namespace" wait "gateway/$gateway" --for=condition=Programmed --timeout=5m >/dev/null

# Inside the cluster *.<domain> resolves to Envoy's Service, not to the
# loopback address a public resolver answers for it (sslip.io): the shared
# browser, and anything else in the cluster that opens an app's URL, reaches
# the app the way the host does. CoreDNS reloads its Corefile on change.
"$(dirname "$0")/coredns.sh" "$kubeconfig" "$domain" \
  "$("${kubectl[@]}" -n "$namespace" get svc -l "gateway.envoyproxy.io/owning-gateway-name=$gateway" -o jsonpath='{.items[0].spec.clusterIP}')"

echo "Gateway $namespace/$gateway is programmed: https://*.$domain:$port"
