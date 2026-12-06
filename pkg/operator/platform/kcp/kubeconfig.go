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

package kcp

import (
	"fmt"
	"net/url"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// adminKubeconfig is a kubeconfig in the shape the admin Secret promises.
type adminKubeconfig struct {
	// data is the kubeconfig: its current context alone, with nothing
	// that names a file.
	data []byte

	// baseURL is the server without a path: status.kcp.internalURL.
	baseURL string

	// caData is the bundle the server is verified against, in PEM. Empty,
	// the system roots are used.
	caData []byte
}

// normalizeKubeconfig cuts a kubeconfig down to its current context and
// checks that a pod can use it with nothing but the file. A non-empty host
// replaces the server's, keeping its path. It returns what is wrong with the
// kubeconfig when something is; that goes into a condition, so it never
// repeats a value of the kubeconfig, which holds credentials.
func normalizeKubeconfig(raw []byte, host string) (*adminKubeconfig, string) {
	config, err := clientcmd.Load(raw)
	if err != nil {
		return nil, "it does not parse as a kubeconfig"
	}
	if config.CurrentContext == "" {
		return nil, "it has no current-context"
	}
	context := config.Contexts[config.CurrentContext]
	if context == nil {
		return nil, fmt.Sprintf("its current-context %q is not one of its contexts", config.CurrentContext)
	}
	cluster := config.Clusters[context.Cluster]
	if cluster == nil {
		return nil, fmt.Sprintf("context %q names cluster %q, which it does not have", config.CurrentContext, context.Cluster)
	}
	user := config.AuthInfos[context.AuthInfo]
	if user == nil {
		return nil, fmt.Sprintf("context %q names user %q, which it does not have", config.CurrentContext, context.AuthInfo)
	}

	if cluster.Server == "" {
		return nil, fmt.Sprintf("cluster %q has no server", context.Cluster)
	}
	server, err := url.Parse(cluster.Server)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" {
		return nil, fmt.Sprintf("the server of cluster %q is not an https URL with a host", context.Cluster)
	}
	if cluster.CertificateAuthority != "" && len(cluster.CertificateAuthorityData) == 0 {
		return nil, fmt.Sprintf("cluster %q names its CA by file (certificate-authority); inline it as certificate-authority-data", context.Cluster)
	}

	switch {
	case user.Exec != nil || user.AuthProvider != nil:
		return nil, fmt.Sprintf("user %q gets its credential from a command or an auth provider, which a pod cannot run", context.AuthInfo)
	case user.ClientCertificate != "" && len(user.ClientCertificateData) == 0,
		user.ClientKey != "" && len(user.ClientKeyData) == 0,
		user.TokenFile != "" && user.Token == "":
		return nil, fmt.Sprintf("user %q names its credential by file; inline it (client-certificate-data, client-key-data or token)", context.AuthInfo)
	case len(user.ClientCertificateData) > 0 != (len(user.ClientKeyData) > 0):
		return nil, fmt.Sprintf("user %q has a client certificate without its key, or a key without its certificate", context.AuthInfo)
	case user.Token == "" && len(user.ClientCertificateData) == 0 && user.Username == "":
		return nil, fmt.Sprintf("user %q has no credential", context.AuthInfo)
	}

	if host != "" {
		server.Scheme, server.Host = "https", host
	}

	cluster = cluster.DeepCopy()
	cluster.LocationOfOrigin = ""
	cluster.Server = server.String()
	cluster.CertificateAuthority = ""
	user = user.DeepCopy()
	user.LocationOfOrigin = ""
	user.ClientCertificate, user.ClientKey, user.TokenFile = "", "", ""
	context = context.DeepCopy()
	context.LocationOfOrigin = ""

	out := clientcmdapi.NewConfig()
	out.Clusters[context.Cluster] = cluster
	out.AuthInfos[context.AuthInfo] = user
	out.Contexts[config.CurrentContext] = context
	out.CurrentContext = config.CurrentContext
	data, err := clientcmd.Write(*out)
	if err != nil {
		return nil, "it cannot be written back as a kubeconfig"
	}
	return &adminKubeconfig{
		data:    data,
		baseURL: (&url.URL{Scheme: server.Scheme, Host: server.Host}).String(),
		caData:  cluster.CertificateAuthorityData,
	}, ""
}
