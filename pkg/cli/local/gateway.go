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
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

// What the cluster brings that the operator treats as the administrator's:
// Gateway API, a Gateway controller and the Gateway. hack/dev/operator-e2e.sh
// installs the same versions; a test keeps the two in step.
const (
	gatewayAPIVersion    = "v1.5.1"
	envoyGatewayVersion  = "v1.8.3"
	gatewayNamespace     = "envoy-gateway-system"
	gatewayName          = "railgrid"
	gatewayClassName     = "eg"
	gatewayTLSSecretName = "railgrid-tls"
	envoyGatewayRelease  = "envoy-gateway"
	// gatewayBundleAnnotation, on Gateway API's CRDs, is their release.
	gatewayBundleAnnotation = "gateway.networking.k8s.io/bundle-version"
)

// installGatewayAPI installs Gateway API's CRDs, unless the cluster has
// these already. The operator looks for the Gateway kinds when it starts, so
// this goes before it.
func (e *environment) installGatewayAPI(ctx context.Context) error {
	installed, err := e.kubectl(ctx, nil, "get", "crd", "gateways.gateway.networking.k8s.io", "--ignore-not-found",
		"-o", "jsonpath={.metadata.annotations."+strings.ReplaceAll(gatewayBundleAnnotation, ".", `\.`)+"}")
	if err == nil && string(installed) == gatewayAPIVersion {
		return nil
	}
	_, err = e.kubectl(ctx, nil, "apply", "--server-side", "--force-conflicts", "-f",
		"https://github.com/kubernetes-sigs/gateway-api/releases/download/"+gatewayAPIVersion+"/standard-install.yaml")
	if err != nil {
		return fmt.Errorf("installing Gateway API %s: %w", gatewayAPIVersion, err)
	}
	return nil
}

// envoyGatewayInstalled says whether the cluster runs Envoy Gateway of
// envoyGatewayVersion already: then a run again skips its two downloads.
func (e *environment) envoyGatewayInstalled(ctx context.Context) bool {
	out, err := e.helm(ctx, "list", "--namespace", gatewayNamespace, "--filter", "^"+envoyGatewayRelease+"$", "--output", "json")
	if err != nil {
		return false
	}
	var releases []struct {
		AppVersion string `json:"app_version"`
		Status     string `json:"status"`
	}
	if json.Unmarshal(out, &releases) != nil || len(releases) != 1 {
		return false
	}
	return releases[0].Status == "deployed" && strings.TrimPrefix(releases[0].AppVersion, "v") == strings.TrimPrefix(envoyGatewayVersion, "v")
}

// ensureGateway installs Envoy Gateway and makes the Gateway: one HTTPS
// listener per public name, all on the one port, with the certificate of the
// local CA. Then it points the cluster's DNS for the public names at it.
func (e *environment) ensureGateway(ctx context.Context) error {
	if !e.envoyGatewayInstalled(ctx) {
		crds, err := e.helm(ctx, "template", "eg-crds", "oci://docker.io/envoyproxy/gateway-crds-helm", "--version", envoyGatewayVersion,
			"--set", "crds.gatewayAPI.enabled=false", "--set", "crds.envoyGateway.enabled=true")
		if err != nil {
			return fmt.Errorf("downloading Envoy Gateway %s: %w", envoyGatewayVersion, err)
		}
		if _, err := e.kubectl(ctx, crds, "apply", "--server-side", "--force-conflicts", "-f", "-"); err != nil {
			return fmt.Errorf("installing Envoy Gateway's CRDs: %w", err)
		}
		if _, err := e.helm(ctx, "upgrade", "--install", envoyGatewayRelease, "oci://docker.io/envoyproxy/gateway-helm",
			"--version", envoyGatewayVersion, "--namespace", gatewayNamespace, "--create-namespace",
			"--set", "crds.enabled=false", "--wait", "--timeout", installTimeout.String()); err != nil {
			return fmt.Errorf("installing Envoy Gateway %s: %w", envoyGatewayVersion, err)
		}
	}

	certDir := e.gatewayCertDir()
	renewed, err := gatewayCertificate(e.caDir, certDir, []string{e.host, e.apiHost, "*." + e.appsDomain})
	if err != nil {
		return fmt.Errorf("making the Gateway's certificate: %w", err)
	}
	if renewed.ca {
		e.ui.note("made a new local certificate authority: run `railgrid local trust` again")
	}
	secret, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "create", "secret", "tls", gatewayTLSSecretName,
		"--cert", filepath.Join(certDir, tlsCertFile), "--key", filepath.Join(certDir, tlsKeyFile), "--dry-run=client", "-o", "yaml")
	if err != nil {
		return err
	}
	if err := e.apply(ctx, secret); err != nil {
		return fmt.Errorf("storing the Gateway's certificate: %w", err)
	}

	gateway, err := e.gatewayManifests()
	if err != nil {
		return err
	}
	if err := e.apply(ctx, gateway); err != nil {
		return fmt.Errorf("making the Gateway: %w", err)
	}
	if _, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "wait", "gateway/"+gatewayName,
		"--for=condition=Programmed", "--timeout="+installTimeout.String()); err != nil {
		return fmt.Errorf("waiting for the Gateway: %w", err)
	}

	// items[*]: items[0] of an empty list is an error, not an empty answer.
	service, err := e.kubectl(ctx, nil, "-n", gatewayNamespace, "get", "svc",
		"-l", "gateway.envoyproxy.io/owning-gateway-name="+gatewayName, "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return err
	}
	names := strings.Fields(string(service))
	if len(names) == 0 {
		return fmt.Errorf("no Service of Envoy Gateway for Gateway %s/%s", gatewayNamespace, gatewayName)
	}
	if err := e.ensureCoreDNS(ctx, names[0]+"."+gatewayNamespace+".svc.cluster.local"); err != nil {
		return fmt.Errorf("pointing the cluster's DNS at the Gateway: %w", err)
	}
	return nil
}

// The listener's port is the public one: the issuer URL carries it, and pods
// reach the issuer at that URL through the Gateway's Service, whose port is
// the listener's. The node port is the same number again so that kind's one
// port mapping lands on it.
var gatewayTemplate = template.Must(template.New("gateway").Parse(`apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: {{.Class}}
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
  gatewayClassName: {{.Class}}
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
		Name, Namespace, Class, TLSSecret string
		Port                              int
		Listeners                         []gatewayListener
	}{
		Name: gatewayName, Namespace: gatewayNamespace, Class: gatewayClassName, TLSSecret: gatewayTLSSecretName, Port: e.Port,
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
	_, err = e.kubectl(ctx, nil, "-n", "kube-system", "rollout", "status", "deployment", "coredns", "--timeout", coreDNSTimeout.String())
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
