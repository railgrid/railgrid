/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// What the cluster brings that the operator treats as the administrator's:
// Gateway API, a Gateway controller and the Gateway. The same versions as
// hack/dev/operator-e2e.sh.
const (
	gatewayAPIVersion    = "v1.5.1"
	envoyGatewayVersion  = "v1.8.3"
	gatewayNamespace     = "envoy-gateway-system"
	gatewayName          = "railgrid"
	gatewayTLSSecretName = "railgrid-tls"
)

func (e *environment) kindClusterExists(ctx context.Context) (bool, error) {
	out, err := e.run(ctx, nil, "kind", "get", "clusters")
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(string(out)), e.cluster), nil
}

// ensureCluster creates the kind cluster, its one port mapped to the host's
// loopback, and writes its kubeconfig to the state directory.
func (e *environment) ensureCluster(ctx context.Context) error {
	exists, err := e.kindClusterExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		if err := portFree(e.Port); err != nil {
			return err
		}
		e.fresh = true
		e.stepf("cluster", "creating kind cluster %s, https on 127.0.0.1:%d", e.cluster, e.Port)
		config := fmt.Sprintf(`kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: %[1]d
        hostPort: %[1]d
        listenAddress: 127.0.0.1
        protocol: TCP
`, e.Port)
		if _, err := e.run(ctx, []byte(config), "kind", "create", "cluster", "--name", e.cluster,
			"--kubeconfig", e.kubeconfig, "--wait", "120s", "--config", "-"); err != nil {
			return err
		}
	} else {
		e.stepf("cluster", "using kind cluster %s, https on 127.0.0.1:%d", e.cluster, e.Port)
	}
	out, err := e.run(ctx, nil, "kind", "get", "kubeconfig", "--name", e.cluster)
	if err != nil {
		return err
	}
	return os.WriteFile(e.kubeconfig, out, 0o600)
}

func portFree(port int) error {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("port %d is in use; pass --port with a free one of 30000-32767", port)
	}
	return l.Close()
}

// ensureGateway installs Gateway API and Envoy Gateway and makes the
// Gateway: one HTTPS listener per public name, all on the one port, with the
// certificate of the local CA.
func (e *environment) ensureGateway(ctx context.Context) error {
	e.stepf("gateway", "%s Envoy Gateway %s and Gateway API %s", e.installing(), envoyGatewayVersion, gatewayAPIVersion)
	if _, err := e.kubectl(ctx, nil, "apply", "--server-side", "-f",
		"https://github.com/kubernetes-sigs/gateway-api/releases/download/"+gatewayAPIVersion+"/standard-install.yaml"); err != nil {
		return err
	}
	crds, err := e.helm(ctx, "template", "eg-crds", "oci://docker.io/envoyproxy/gateway-crds-helm", "--version", envoyGatewayVersion,
		"--set", "crds.gatewayAPI.enabled=false", "--set", "crds.envoyGateway.enabled=true")
	if err != nil {
		return err
	}
	if _, err := e.kubectl(ctx, crds, "apply", "--server-side", "-f", "-"); err != nil {
		return err
	}
	if _, err := e.helm(ctx, "upgrade", "--install", "envoy-gateway", "oci://docker.io/envoyproxy/gateway-helm",
		"--version", envoyGatewayVersion, "--namespace", gatewayNamespace, "--create-namespace",
		"--set", "crds.enabled=false", "--wait", "--timeout", "5m"); err != nil {
		return err
	}

	certDir := filepath.Join(e.state, "gateway")
	if err := gatewayCertificate(e.caDir, certDir, []string{e.host, e.apiHost, "*." + e.appsDomain}); err != nil {
		return fmt.Errorf("making the Gateway's certificate: %w", err)
	}
	secret, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "create", "secret", "tls", gatewayTLSSecretName,
		"--cert", filepath.Join(certDir, tlsCertFile), "--key", filepath.Join(certDir, tlsKeyFile), "--dry-run=client", "-o", "yaml")
	if err != nil {
		return err
	}
	if err := e.apply(ctx, secret); err != nil {
		return err
	}

	gateway, err := e.gatewayManifests()
	if err != nil {
		return err
	}
	if err := e.apply(ctx, gateway); err != nil {
		return err
	}
	if _, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "wait", "gateway/"+gatewayName,
		"--for=condition=Programmed", "--timeout=5m"); err != nil {
		return err
	}

	service, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "get", "svc",
		"-l", "gateway.envoyproxy.io/owning-gateway-name="+gatewayName, "-o", "jsonpath={.items[0].metadata.name}")
	if err != nil {
		return err
	}
	if len(service) == 0 {
		return fmt.Errorf("no Service of Envoy Gateway for Gateway %s/%s", gatewayNamespace, gatewayName)
	}
	return e.ensureCoreDNS(ctx, string(service)+"."+gatewayNamespace+".svc.cluster.local")
}

// The listener's port is the public one: the issuer URL carries it, and pods
// reach the issuer at that URL through the Gateway's Service, whose port is
// the listener's. The node port is the same number again so that kind's one
// port mapping lands on it.
var gatewayTemplate = template.Must(template.New("gateway").Parse(`apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: eg
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata:
  name: {{.Name}}
  namespace: {{.Namespace}}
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
                - port: {{.Port}}
                  nodePort: {{.Port}}
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: {{.Name}}
  namespace: {{.Namespace}}
spec:
  gatewayClassName: eg
  infrastructure:
    parametersRef:
      group: gateway.envoyproxy.io
      kind: EnvoyProxy
      name: {{.Name}}
  listeners:
{{- range .Listeners}}
    - name: {{.Name}}
      hostname: "{{.Host}}"
      port: {{$.Port}}
      protocol: HTTPS
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: {{$.TLSSecret}}
      allowedRoutes:
        namespaces:
          from: All
{{- end}}
`))

type gatewayListener struct{ Name, Host string }

func (e *environment) gatewayManifests() ([]byte, error) {
	var buf bytes.Buffer
	err := gatewayTemplate.Execute(&buf, struct {
		Name, Namespace, TLSSecret string
		Port                       int
		Listeners                  []gatewayListener
	}{
		Name: gatewayName, Namespace: gatewayNamespace, TLSSecret: gatewayTLSSecretName, Port: e.Port,
		Listeners: []gatewayListener{
			{Name: "console", Host: e.host},
			{Name: "api", Host: e.apiHost},
			{Name: "apps", Host: "*." + e.appsDomain},
		},
	})
	return buf.Bytes(), err
}

const (
	corednsBlockStart = "    # railgrid-local"
	corednsBlockEnd   = "    # railgrid-local-end"
)

// ensureCoreDNS has the cluster's DNS answer the public names with the
// Gateway's Service. A public resolver answers 127.0.0.1 for them, which
// inside a pod is the pod itself; the hub and kcp have to reach the issuer
// under the very URL the tokens name, and the Studio's browser the apps'
// previews under theirs.
func (e *environment) ensureCoreDNS(ctx context.Context, target string) error {
	corefile, err := e.kubectl(ctx, nil, "-n", "kube-system", "get", "configmap", "coredns", "-o", "jsonpath={.data.Corefile}")
	if err != nil {
		return err
	}
	updated := corefileWithRewrites(string(corefile), target, []string{e.host, e.apiHost, "*." + e.appsDomain})
	if strings.TrimRight(updated, "\n") == strings.TrimRight(string(corefile), "\n") {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"data": map[string]string{"Corefile": updated}})
	if err != nil {
		return err
	}
	if _, err := e.kubectl(ctx, nil, "-n", "kube-system", "patch", "configmap", "coredns", "--type", "merge", "-p", string(patch)); err != nil {
		return err
	}
	if _, err := e.kubectl(ctx, nil, "-n", "kube-system", "rollout", "restart", "deployment", "coredns"); err != nil {
		return err
	}
	_, err = e.kubectl(ctx, nil, "-n", "kube-system", "rollout", "status", "deployment", "coredns", "--timeout", "2m")
	return err
}

// corefileWithRewrites is corefile with its railgrid-local block, if any,
// replaced by one rewriting each of hosts to target, placed right after the
// first line (the opening of the server block).
func corefileWithRewrites(corefile, target string, hosts []string) string {
	var kept []string
	skip := false
	for _, line := range strings.Split(strings.TrimRight(corefile, "\n"), "\n") {
		switch {
		case line == corednsBlockStart:
			skip = true
		case skip && line == corednsBlockEnd:
			skip = false
		case !skip:
			kept = append(kept, line)
		}
	}
	if len(kept) == 0 {
		return corefile
	}
	block := []string{corednsBlockStart}
	for _, host := range hosts {
		// A wildcard is the apps' domain: every preview, one label below
		// it. The answer is renamed back to the name asked for.
		if domain, ok := strings.CutPrefix(host, "*."); ok {
			block = append(block, "    rewrite name regex ^[^.]+\\."+regexp.QuoteMeta(domain)+"\\.?$ "+target+" answer auto")
			continue
		}
		block = append(block, "    rewrite name exact "+host+" "+target)
	}
	block = append(block, corednsBlockEnd)
	out := append([]string{kept[0]}, block...)
	out = append(out, kept[1:]...)
	return strings.Join(out, "\n") + "\n"
}
