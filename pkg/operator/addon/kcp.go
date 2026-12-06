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
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Workspaces is how the controller reaches an add-on's kcp workspace: its
// only calls to kcp, behind an interface so that tests need none.
type Workspaces interface {
	// Workspace reports where workspace, a path such as
	// root:railgrid:system:addons:edges, stands: Ready and holding the Addon
	// the hub creates with it, which init fills in; not ready, for whatever
	// reason, including answers that do not tell; or gone, which only a
	// NotFound of the Workspace object from a parent that answered says.
	// adminKubeconfig is kcp's admin kubeconfig. When the workspace is not
	// Ready, message says why. An error is kcp not answering.
	Workspace(ctx context.Context, adminKubeconfig []byte, workspace string) (state WorkspaceState, message string, err error)

	// Unpublish undoes what keeps an add-on reachable once its server is
	// gone, and keeps everything else of the workspace: the Addon stops
	// naming an APIExport and a UI, so the catalog stops offering it, and
	// the identity init made the server (the ServiceAccount named after
	// the add-on, its token Secret and its ClusterRoleBinding) is deleted,
	// which revokes the token the server's kubeconfig carries. A workspace
	// that kcp positively says is not there has nothing to undo. An error
	// is kcp not answering, refusing, or an answer that does not tell.
	Unpublish(ctx context.Context, adminKubeconfig []byte, workspace string) error
}

// WorkspaceState is where an add-on's workspace stands.
type WorkspaceState int

const (
	// WorkspaceNotReady: not there yet, not Ready, without its Addon, or
	// an answer (Forbidden) that does not say which.
	WorkspaceNotReady WorkspaceState = iota
	// WorkspaceReady: Ready, with its Addon.
	WorkspaceReady
	// WorkspaceGone: its parent answered that it has no such workspace.
	WorkspaceGone
)

var (
	workspaceGVR          = schema.GroupVersionResource{Group: "tenancy.kcp.io", Version: "v1alpha1", Resource: "workspaces"}
	addonGVR              = schema.GroupVersionResource{Group: "extensions.railgrid.ai", Version: "v1alpha1", Resource: "addons"}
	serviceAccountGVR     = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
	secretGVR             = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	clusterRoleBindingGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
)

// serverIdentityNamespace is where an add-on's init makes the server's
// ServiceAccount, named after the add-on, with a token Secret named
// <add-on>-token and a ClusterRoleBinding named after the add-on.
const serverIdentityNamespace = metav1.NamespaceDefault

// kcpTimeout bounds one request to kcp: the reconcile worker must not hang on
// a kcp that does not answer.
const kcpTimeout = 10 * time.Second

// kcpWorkspaces is the Workspaces that asks kcp.
type kcpWorkspaces struct{}

func (kcpWorkspaces) Workspace(ctx context.Context, adminKubeconfig []byte, workspace string) (WorkspaceState, string, error) {
	clients, err := kcpClients(adminKubeconfig)
	if err != nil {
		return WorkspaceNotReady, "", err
	}
	return workspaceState(ctx, clients, workspace)
}

func (kcpWorkspaces) Unpublish(ctx context.Context, adminKubeconfig []byte, workspace string) error {
	clients, err := kcpClients(adminKubeconfig)
	if err != nil {
		return err
	}
	return unpublish(ctx, clients, workspace)
}

// clients makes a client of one workspace.
type clients func(workspace string) (dynamic.Interface, error)

// kcpClients are clients of kcp's workspaces as the holder of kubeconfig,
// which is parsed once for all of them.
func kcpClients(kubeconfig []byte) (clients, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kcp's admin kubeconfig: %w", err)
	}
	config.Timeout = kcpTimeout
	return func(workspace string) (dynamic.Interface, error) {
		at := rest.CopyConfig(config)
		host, err := workspaceServer(config.Host, workspace)
		if err != nil {
			return nil, err
		}
		at.Host = host
		return dynamic.NewForConfig(at)
	}, nil
}

// workspaceState is Workspace with clients of kcp.
func workspaceState(ctx context.Context, clients clients, workspace string) (WorkspaceState, string, error) {
	at := strings.LastIndex(workspace, ":")
	if at < 0 {
		return WorkspaceNotReady, "", fmt.Errorf("%q is not the path of an add-on workspace", workspace)
	}
	parent, name := workspace[:at], workspace[at+1:]
	missing := fmt.Sprintf("kcp has no workspace %s yet: the hub creates it once the add-on is one of its --core-addons", workspace)

	parentClient, err := clients(parent)
	if err != nil {
		return WorkspaceNotReady, "", err
	}
	object, err := parentClient.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return WorkspaceGone, missing, nil
	// kcp answers Forbidden, not NotFound, in a parent that does not exist
	// either, on a platform that has never had an add-on; it is also what
	// a front proxy that cannot place the request says. It does not tell.
	case apierrors.IsForbidden(err):
		return WorkspaceNotReady, missing, nil
	case err != nil:
		return WorkspaceNotReady, "", fmt.Errorf("reading workspace %s: %w", workspace, err)
	}
	if phase, _, _ := unstructured.NestedString(object.Object, "status", "phase"); phase != "Ready" {
		return WorkspaceNotReady, fmt.Sprintf("workspace %s is not Ready yet (phase %q)", workspace, phase), nil
	}

	workspaceClient, err := clients(workspace)
	if err != nil {
		return WorkspaceNotReady, "", err
	}
	_, err = workspaceClient.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return WorkspaceNotReady, fmt.Sprintf("workspace %s has no Addon %s yet: the hub creates it with the workspace", workspace, name), nil
	}
	if err != nil {
		return WorkspaceNotReady, "", fmt.Errorf("reading Addon %s of workspace %s: %w", name, workspace, err)
	}
	return WorkspaceReady, "", nil
}

// workspaceGone is whether kcp positively says the workspace path is not
// there: a NotFound of it, or of one of its ancestors, from the parent of
// that one. A parent that answers Forbidden (kcp's answer in a workspace that
// does not exist) is asked about in turn by its own parent, up to root,
// which always answers.
func workspaceGone(ctx context.Context, clients clients, path string) (bool, error) {
	for p := path; ; {
		at := strings.LastIndex(p, ":")
		if at < 0 {
			return false, fmt.Errorf("kcp did not say whether workspace %s exists", path)
		}
		parent, name := p[:at], p[at+1:]
		c, err := clients(parent)
		if err != nil {
			return false, err
		}
		_, err = c.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return true, nil
		case apierrors.IsForbidden(err):
			p = parent
		case err != nil:
			return false, fmt.Errorf("reading workspace %s: %w", p, err)
		default:
			return false, nil
		}
	}
}

// unpublish is Unpublish with clients of kcp.
func unpublish(ctx context.Context, clients clients, workspace string) error {
	name := workspace[strings.LastIndex(workspace, ":")+1:]
	c, err := clients(workspace)
	if err != nil {
		return err
	}
	addon, err := c.Resource(addonGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsForbidden(err) {
		// Forbidden is what kcp says in a workspace that does not exist, and
		// to a credential it does not let in: only the first is nothing to
		// undo, and only the parents can tell.
		gone, goneErr := workspaceGone(ctx, clients, workspace)
		if goneErr != nil {
			return goneErr
		}
		if gone {
			return nil
		}
		return fmt.Errorf("reading Addon %s of workspace %s: %w", name, workspace, err)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("reading Addon %s of workspace %s: %w", name, workspace, err)
	}
	// A workspace that answered without an Addon publishes nothing, and the
	// server's identity there is revoked all the same.
	if err == nil {
		if err := unpublishAddon(ctx, c, addon, workspace); err != nil {
			return err
		}
	}
	return revokeServer(ctx, c, name, workspace)
}

// unpublishAddon takes the export and the UI out of the Addon.
func unpublishAddon(ctx context.Context, c dynamic.Interface, addon *unstructured.Unstructured, workspace string) error {
	name := addon.GetName()
	spec, _, _ := unstructured.NestedMap(addon.Object, "spec")
	if _, exported := spec["export"]; exported || spec["ui"] != nil {
		unstructured.RemoveNestedField(addon.Object, "spec", "export")
		unstructured.RemoveNestedField(addon.Object, "spec", "ui")
		if _, err := c.Resource(addonGVR).Update(ctx, addon, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("unpublishing Addon %s of workspace %s: %w", name, workspace, err)
		}
	}
	return nil
}

// revokeServer deletes the identity init made the server, and only that: a
// token Secret of that account, a binding of that account.
func revokeServer(ctx context.Context, c dynamic.Interface, name, workspace string) error {
	secrets := c.Resource(secretGVR).Namespace(serverIdentityNamespace)
	token, err := secrets.Get(ctx, name+"-token", metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("reading the server's token Secret in %s: %w", workspace, err)
	default:
		tokenType, _, _ := unstructured.NestedString(token.Object, "type")
		if tokenType == "kubernetes.io/service-account-token" && token.GetAnnotations()["kubernetes.io/service-account.name"] == name {
			if err := secrets.Delete(ctx, token.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("deleting the server's token Secret in %s: %w", workspace, err)
			}
		}
	}
	if err := c.Resource(serviceAccountGVR).Namespace(serverIdentityNamespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the server's ServiceAccount in %s: %w", workspace, err)
	}
	binding, err := c.Resource(clusterRoleBindingGVR).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("reading the server's ClusterRoleBinding in %s: %w", workspace, err)
	default:
		if bindsServer(binding, name) {
			if err := c.Resource(clusterRoleBindingGVR).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("deleting the server's ClusterRoleBinding in %s: %w", workspace, err)
			}
		}
	}
	return nil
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

// bindsServer is whether binding's subjects are the server's ServiceAccount
// name and nothing else.
func bindsServer(binding *unstructured.Unstructured, name string) bool {
	subjects, _, _ := unstructured.NestedSlice(binding.Object, "subjects")
	if len(subjects) != 1 {
		return false
	}
	subject, _ := subjects[0].(map[string]any)
	return subject["kind"] == "ServiceAccount" && subject["name"] == name && subject["namespace"] == serverIdentityNamespace
}
