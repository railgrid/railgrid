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

package addon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// WorkspaceChecker asks kcp whether an add-on's workspace is there. It is the
// controller's only call to kcp, behind an interface so that tests need none.
type WorkspaceChecker interface {
	// WorkspaceReady reports whether workspace, a path such as
	// root:railgrid:system:addons:edges, exists, is Ready and holds the
	// Addon the hub creates with it, which init fills in. adminKubeconfig
	// is kcp's admin kubeconfig. When the workspace is not ready, message
	// says what is missing. An error is kcp not answering.
	WorkspaceReady(ctx context.Context, adminKubeconfig []byte, workspace string) (ready bool, message string, err error)
}

var (
	workspaceGVR = schema.GroupVersionResource{Group: "tenancy.kcp.io", Version: "v1alpha1", Resource: "workspaces"}
	addonGVR     = schema.GroupVersionResource{Group: "extensions.railgrid.ai", Version: "v1alpha1", Resource: "addons"}
)

// kcpTimeout bounds one request to kcp: the reconcile worker must not hang on
// a kcp that does not answer.
const kcpTimeout = 10 * time.Second

// kcpWorkspaces is the WorkspaceChecker that asks kcp.
type kcpWorkspaces struct{}

func (kcpWorkspaces) WorkspaceReady(ctx context.Context, adminKubeconfig []byte, workspace string) (bool, string, error) {
	at := strings.LastIndex(workspace, ":")
	if at < 0 {
		return false, "", fmt.Errorf("%q is not the path of an add-on workspace", workspace)
	}
	parent, name := workspace[:at], workspace[at+1:]
	missing := fmt.Sprintf("kcp has no workspace %s yet: the hub creates it once the add-on is one of its --core-addons", workspace)

	parentClient, err := kcpClient(adminKubeconfig, parent)
	if err != nil {
		return false, "", err
	}
	object, err := parentClient.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	// kcp answers Forbidden, not NotFound, for a workspace that does not
	// exist: the parent may not be there either on a platform that has
	// never had an add-on.
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return false, missing, nil
	}
	if err != nil {
		return false, "", fmt.Errorf("reading workspace %s: %w", workspace, err)
	}
	if phase, _, _ := unstructured.NestedString(object.Object, "status", "phase"); phase != "Ready" {
		return false, fmt.Sprintf("workspace %s is not Ready yet (phase %q)", workspace, phase), nil
	}

	workspaceClient, err := kcpClient(adminKubeconfig, workspace)
	if err != nil {
		return false, "", err
	}
	_, err = workspaceClient.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return false, fmt.Sprintf("workspace %s has no Addon %s yet: the hub creates it with the workspace", workspace, name), nil
	}
	if err != nil {
		return false, "", fmt.Errorf("reading Addon %s of workspace %s: %w", name, workspace, err)
	}
	return true, "", nil
}

// kcpClient is a client for one workspace as the holder of kubeconfig.
func kcpClient(kubeconfig []byte, workspace string) (dynamic.Interface, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kcp's admin kubeconfig: %w", err)
	}
	host, err := workspaceServer(config.Host, workspace)
	if err != nil {
		return nil, err
	}
	config.Host = host
	config.Timeout = kcpTimeout
	return dynamic.NewForConfig(config)
}

// workspaceServer is server addressed at workspace: whatever cluster its path
// named is replaced by /clusters/<workspace>, and a path before that (a kcp
// behind a prefix) is kept.
func workspaceServer(server, workspace string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("kcp's admin kubeconfig names the server %q, which is not a URL", server)
	}
	base := u.Path
	if at := strings.Index(base, "/clusters/"); at >= 0 {
		base = base[:at]
	}
	u.Path = strings.TrimRight(base, "/") + "/clusters/" + workspace
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return u.String(), nil
}

// workspaceKubeconfig is kcp's admin kubeconfig addressed at workspace: the
// one cluster, user and context its current context names, with the server
// rewritten and the same CA. It also returns that server and CA, which is
// what of it ends up in the kubeconfig init writes for the add-on's server.
func workspaceKubeconfig(admin []byte, workspace string) (kubeconfig []byte, server string, ca []byte, err error) {
	config, err := clientcmd.Load(admin)
	if err != nil {
		return nil, "", nil, fmt.Errorf("kcp's admin kubeconfig does not parse: %w", err)
	}
	contextName := config.CurrentContext
	if contextName == "" && len(config.Contexts) == 1 {
		for name := range config.Contexts {
			contextName = name
		}
	}
	current := config.Contexts[contextName]
	if current == nil {
		return nil, "", nil, errors.New("kcp's admin kubeconfig has no current context")
	}
	cluster, user := config.Clusters[current.Cluster], config.AuthInfos[current.AuthInfo]
	if cluster == nil || user == nil {
		return nil, "", nil, fmt.Errorf("kcp's admin kubeconfig: context %q names a cluster or a user it does not have", contextName)
	}
	// The kubeconfig is mounted into another pod: a file it names is not
	// there.
	if cluster.CertificateAuthority != "" || user.ClientCertificate != "" || user.ClientKey != "" || user.TokenFile != "" {
		return nil, "", nil, errors.New("kcp's admin kubeconfig names files; its CA and credentials must be inline")
	}
	cluster = cluster.DeepCopy()
	if cluster.Server, err = workspaceServer(cluster.Server, workspace); err != nil {
		return nil, "", nil, err
	}

	const name = "kcp"
	out := clientcmdapi.NewConfig()
	out.Clusters[name] = cluster
	out.AuthInfos[name] = user.DeepCopy()
	out.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	out.CurrentContext = name
	kubeconfig, err = clientcmd.Write(*out)
	if err != nil {
		return nil, "", nil, fmt.Errorf("serializing the add-on's admin kubeconfig: %w", err)
	}
	return kubeconfig, cluster.Server, cluster.CertificateAuthorityData, nil
}
