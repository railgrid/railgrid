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

// Package kubeconfig writes the kubeconfig a person uses to reach one of
// their workspaces through kcp.
package kubeconfig

import (
	"strings"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// TokenPlaceholder stands where the bearer token goes in a kubeconfig written
// for a deployment without an identity provider. The hub never sees the
// caller's token (kcp authenticates the request and forwards the identity),
// so whoever holds the token puts it in.
const TokenPlaceholder = "REPLACE_WITH_YOUR_TOKEN"

// Options is what every kubeconfig of one hub has in common.
type Options struct {
	// ExternalURL is kcp's public address.
	ExternalURL string
	// DevMode skips TLS verification: dev stacks serve self-signed
	// certificates.
	DevMode bool
	// OIDCIssuerURL and OIDCClientID name the identity provider kcp verifies
	// tokens against. When set, the kubeconfig signs in through it with the
	// kubectl oidc-login plugin; otherwise it carries a bearer token.
	OIDCIssuerURL string
	OIDCClientID  string
	// OIDCScopes are requested at sign-in, besides openid.
	OIDCScopes []string
	// CAData is the certificate authority ExternalURL is verified against.
	// Empty leaves it to the reader's own roots.
	CAData []byte
	// ShardsCluster and ShardsCAData add a second cluster, named
	// ShardsCluster, holding the certificate authority kcp's shards serve
	// with. A client that dials the shards directly (an add-on server
	// watching its APIExport's endpoint slice) verifies them against it;
	// the current context does not use it. Either empty adds nothing.
	ShardsCluster string
	ShardsCAData  []byte
}

// Write renders a kubeconfig for the kcp logical cluster clusterName; empty
// addresses kcp without a cluster. name names its cluster, user and context,
// so several of them merge into one file without colliding. token is used
// only when no identity provider is configured.
func (o Options) Write(name, clusterName, token string) ([]byte, error) {
	server := strings.TrimSuffix(o.ExternalURL, "/")
	if clusterName != "" {
		server += "/clusters/" + clusterName
	}
	auth := &clientcmdapi.AuthInfo{Token: token}
	if o.OIDCIssuerURL != "" && o.OIDCClientID != "" {
		args := []string{"oidc-login", "get-token", "--oidc-issuer-url=" + o.OIDCIssuerURL, "--oidc-client-id=" + o.OIDCClientID}
		for _, scope := range o.OIDCScopes {
			if scope != "openid" {
				args = append(args, "--oidc-extra-scope="+scope)
			}
		}
		if o.DevMode {
			args = append(args, "--insecure-skip-tls-verify")
		}
		auth = &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{
			// v1beta1 is what every release of the plugin answers with;
			// only newer ones follow the version kubectl asks for.
			APIVersion:  "client.authentication.k8s.io/v1beta1",
			Command:     "kubectl",
			Args:        args,
			InstallHint: "Signing in needs the kubectl oidc-login plugin: https://github.com/int128/kubelogin",
		}}
	}

	config := clientcmdapi.NewConfig()
	config.Clusters[name] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: o.CAData, InsecureSkipTLSVerify: o.DevMode && len(o.CAData) == 0}
	config.AuthInfos[name] = auth
	config.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	config.CurrentContext = name
	if o.ShardsCluster != "" && o.ShardsCluster != name && len(o.ShardsCAData) > 0 {
		// No context names it: only its certificate authority is read.
		config.Clusters[o.ShardsCluster] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: o.ShardsCAData}
	}
	return clientcmd.Write(*config)
}
