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

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/kcpadmin"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Where the hub keeps what its managers write, and the platform services'
// workspaces. The operator writes a SystemWorkspace as kcp's admin; the hub
// does the rest (pkg/hub/controllers/management).
const (
	managementWorkspace = "root:railgrid:system:management"
	servicesWorkspace   = "root:railgrid:system:services"
	// kubeconfigNamespace and kubeconfigKey are where the hub puts a
	// service's kubeconfig in the management workspace.
	kubeconfigNamespace = "default"
	kubeconfigKey       = "kubeconfig"
)

// WorkspacePath is the path of the kcp workspace of the service name.
func WorkspacePath(name string) string { return servicesWorkspace + ":" + name }

var (
	systemWorkspaceGVR = managementv1alpha1.SchemeGroupVersion.WithResource("systemworkspaces")
	secretGVR          = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// Workspaces asks the hub, through kcp, for a service's workspace. It is the
// controller's only call to kcp, behind an interface so that tests need none.
type Workspaces interface {
	// EnsureWorkspace makes sure the SystemWorkspace name exists with
	// displayName, and returns the token of its ServiceAccount once the hub
	// provisioned it. Until then ready is false and message says what is
	// missing. A SystemWorkspace it creates is marked with
	// CreatedForAnnotation set to owner. adminKubeconfig is kcp's admin
	// kubeconfig. An error is kcp not answering.
	EnsureWorkspace(ctx context.Context, adminKubeconfig []byte, name, displayName, owner string) (token string, ready bool, message string, err error)

	// DeleteWorkspace deletes the SystemWorkspace name if it was created for
	// owner, and reports whether it is gone; the hub removes the workspace
	// before it lets the SystemWorkspace go. One that was not created for
	// owner is left, and is as good as gone here: gone is true and message
	// says what was left. A message with gone false says what is waited for.
	DeleteWorkspace(ctx context.Context, adminKubeconfig []byte, name, owner string) (gone bool, message string, err error)
}

// CreatedForAnnotation marks a SystemWorkspace the operator created, with the
// namespace/name of the PlatformService it was created for. Only such a
// SystemWorkspace is deleted with its PlatformService (deletionPolicy
// Delete); one a platform manager created is found and used, and left.
const CreatedForAnnotation = operatorv1alpha1.GroupName + "/platform-service"

// kcpWorkspaces is the Workspaces that asks kcp.
type kcpWorkspaces struct{}

func (kcpWorkspaces) EnsureWorkspace(ctx context.Context, adminKubeconfig []byte, name, displayName, owner string) (string, bool, string, error) {
	clients, err := kcpadmin.NewClients(adminKubeconfig)
	if err != nil {
		return "", false, "", err
	}
	client, err := clients(managementWorkspace)
	if err != nil {
		return "", false, "", err
	}
	return ensureWorkspace(ctx, client, name, displayName, owner)
}

func (kcpWorkspaces) DeleteWorkspace(ctx context.Context, adminKubeconfig []byte, name, owner string) (bool, string, error) {
	clients, err := kcpadmin.NewClients(adminKubeconfig)
	if err != nil {
		return false, "", err
	}
	return deleteWorkspace(ctx, clients, name, owner)
}

// deleteWorkspace is DeleteWorkspace with clients of kcp.
func deleteWorkspace(ctx context.Context, clients kcpadmin.Clients, name, owner string) (bool, string, error) {
	client, err := clients(managementWorkspace)
	if err != nil {
		return false, "", err
	}
	workspaces := client.Resource(systemWorkspaceGVR)
	object, err := workspaces.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, "", nil
	}
	if apierrors.IsForbidden(err) {
		// Forbidden is what kcp says in a management workspace that is not
		// there, where no SystemWorkspace is either, and to a credential it
		// does not let in: only the parents can tell the two apart.
		gone, goneErr := kcpadmin.WorkspaceGone(ctx, clients, managementWorkspace)
		if goneErr != nil {
			return false, "", goneErr
		}
		if gone {
			return true, "", nil
		}
		return false, "", fmt.Errorf("reading SystemWorkspace %s: %w", name, err)
	}
	if err != nil {
		return false, "", fmt.Errorf("reading SystemWorkspace %s: %w", name, err)
	}
	if object.GetAnnotations()[CreatedForAnnotation] != owner {
		return true, fmt.Sprintf("SystemWorkspace %s is not marked as created for PlatformService %s (annotation %s) and is left with its workspace %s: "+
			"a platform manager created it, or an operator from before deletionPolicy did. Delete it in %s if it is to go",
			name, owner, CreatedForAnnotation, WorkspacePath(name), managementWorkspace), nil
	}
	if object.GetDeletionTimestamp() == nil {
		err := workspaces.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: ptr.To(object.GetUID())}})
		if apierrors.IsNotFound(err) {
			return true, "", nil
		}
		if err != nil {
			return false, "", fmt.Errorf("deleting SystemWorkspace %s: %w", name, err)
		}
	}
	return false, fmt.Sprintf("SystemWorkspace %s is being deleted: the hub removes %s", name, WorkspacePath(name)), nil
}

// ensureWorkspace is EnsureWorkspace with client addressing the management
// workspace.
func ensureWorkspace(ctx context.Context, client dynamic.Interface, name, displayName, owner string) (string, bool, string, error) {
	workspaces := client.Resource(systemWorkspaceGVR)
	object, err := workspaces.Get(ctx, name, metav1.GetOptions{})
	notServed := fmt.Sprintf("kcp does not serve SystemWorkspaces in %s yet: the hub provides them once it runs", managementWorkspace)
	// kcp answers Forbidden, not NotFound, in a workspace that is not there
	// yet: a hub older than the management API has not made it.
	if apierrors.IsForbidden(err) {
		return "", false, notServed, nil
	}
	if apierrors.IsNotFound(err) {
		spec := map[string]any{}
		if displayName != "" {
			spec["displayName"] = displayName
		}
		object = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": managementv1alpha1.SchemeGroupVersion.String(),
			"kind":       "SystemWorkspace",
			"metadata": map[string]any{
				"name":        name,
				"annotations": map[string]any{CreatedForAnnotation: owner},
			},
			"spec": spec,
		}}
		_, err := workspaces.Create(ctx, object, metav1.CreateOptions{})
		// NotFound for a create is the kind not being served, which the
		// read above cannot tell from the object not being there.
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			return "", false, notServed, nil
		}
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return "", false, "", fmt.Errorf("creating SystemWorkspace %s: %w", name, err)
		}
		return "", false, fmt.Sprintf("SystemWorkspace %s was just created: the hub is provisioning %s", name, WorkspacePath(name)), nil
	}
	if err != nil {
		return "", false, "", fmt.Errorf("reading SystemWorkspace %s: %w", name, err)
	}
	if object.GetDeletionTimestamp() != nil {
		return "", false, fmt.Sprintf("SystemWorkspace %s is being deleted; it is created again once it is gone", name), nil
	}

	// The spec is applied on every pass, not only on create. Of one a
	// platform manager made, a display name of theirs is kept while the
	// PlatformService has none.
	have, _, _ := unstructured.NestedString(object.Object, "spec", "displayName")
	ours := object.GetAnnotations()[CreatedForAnnotation] == owner
	if have != displayName && (displayName != "" || ours) {
		if displayName == "" {
			unstructured.RemoveNestedField(object.Object, "spec", "displayName")
		} else if err := unstructured.SetNestedField(object.Object, displayName, "spec", "displayName"); err != nil {
			return "", false, "", err
		}
		if object, err = workspaces.Update(ctx, object, metav1.UpdateOptions{}); err != nil {
			return "", false, "", fmt.Errorf("updating SystemWorkspace %s: %w", name, err)
		}
	}

	conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
	for _, c := range conditions {
		condition, _ := c.(map[string]any)
		if condition["type"] != managementv1alpha1.ConditionReady {
			continue
		}
		if condition["status"] != string(metav1.ConditionTrue) {
			return "", false, fmt.Sprintf("SystemWorkspace %s is not Ready: %v", name, condition["message"]), nil
		}
		secretName, _, _ := unstructured.NestedString(object.Object, "status", "secretRef", "name")
		if secretName == "" {
			break
		}
		secret, err := client.Resource(secretGVR).Namespace(kubeconfigNamespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return "", false, "", fmt.Errorf("reading the kubeconfig of SystemWorkspace %s: %w", name, err)
		}
		var typed corev1.Secret
		if err := fromUnstructured(secret, &typed); err != nil {
			return "", false, "", err
		}
		minted, err := clientcmd.RESTConfigFromKubeConfig(typed.Data[kubeconfigKey])
		if err != nil || minted.BearerToken == "" {
			return "", false, "", fmt.Errorf("the kubeconfig of SystemWorkspace %s holds no token: %v", name, err)
		}
		return minted.BearerToken, true, "", nil
	}
	return "", false, fmt.Sprintf("SystemWorkspace %s is not Ready yet: the hub is provisioning %s", name, WorkspacePath(name)), nil
}

func fromUnstructured(object *unstructured.Unstructured, into any) error {
	return runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, into)
}

// serviceKubeconfig is the kubeconfig the service runs with: the server and
// CA of kcp's admin kubeconfig, which is how the Platform's own pods reach
// kcp, addressed at the service's workspace, and the token of the
// workspace's ServiceAccount. The hub's own copy names kcp's public address,
// which a pod next to kcp may not reach or be able to verify.
func serviceKubeconfig(admin []byte, name, token string) ([]byte, error) {
	config, err := clientcmd.Load(admin)
	if err != nil {
		return nil, fmt.Errorf("kcp's admin kubeconfig does not parse: %w", err)
	}
	contextName := config.CurrentContext
	if contextName == "" && len(config.Contexts) == 1 {
		for only := range config.Contexts {
			contextName = only
		}
	}
	current := config.Contexts[contextName]
	if current == nil || config.Clusters[current.Cluster] == nil {
		return nil, errors.New("kcp's admin kubeconfig has no current context with a cluster")
	}
	cluster := config.Clusters[current.Cluster].DeepCopy()
	// The kubeconfig is mounted into another pod: a file it names is not
	// there.
	if cluster.CertificateAuthority != "" {
		return nil, errors.New("kcp's admin kubeconfig names a CA file; its CA must be inline")
	}
	if cluster.Server, err = kcpadmin.WorkspaceServer(cluster.Server, WorkspacePath(name)); err != nil {
		return nil, err
	}
	const entry = "kcp"
	out := clientcmdapi.NewConfig()
	out.Clusters[entry] = cluster
	out.AuthInfos[entry] = &clientcmdapi.AuthInfo{Token: token}
	out.Contexts[entry] = &clientcmdapi.Context{Cluster: entry, AuthInfo: entry}
	out.CurrentContext = entry
	return clientcmd.Write(*out)
}

// reconcileWorkspace asks the hub for the service's workspace and keeps the
// service's kubeconfig in a Secret of the namespace.
func (r *Reconciler) reconcileWorkspace(ctx context.Context, p *pass) (bool, error) {
	const condition = operatorv1alpha1.PlatformServiceConditionWorkspaceReady
	service := p.service

	token, ready, message, err := r.kcp.EnsureWorkspace(ctx, p.adminKubeconfig, service.Name, service.Spec.DisplayName, ownerOf(service))
	if err != nil && meta.IsStatusConditionTrue(service.Status.Conditions, condition) {
		// kcp not answering on a recheck takes nothing from a service that
		// runs: it keeps the kubeconfig it has, and kcp is asked again later.
		if kept, keepErr := r.keepKubeconfig(ctx, p); keepErr != nil || kept {
			if kept {
				ctrl.LoggerFrom(ctx).V(2).Info("kcp did not answer for a Ready service's SystemWorkspace; asking again later", "error", err.Error())
			}
			return kept, keepErr
		}
	}
	if err != nil {
		// kcp not answering is not an error of this cluster's API: it is
		// asked again, at the poll's pace.
		ready, message = false, fmt.Sprintf("kcp did not answer for SystemWorkspace %s: %v", service.Name, err)
	}
	if !ready {
		p.set(condition, metav1.ConditionFalse, ReasonWorkspaceNotReady, message)
		return false, nil
	}

	kubeconfig, err := serviceKubeconfig(p.adminKubeconfig, service.Name, token)
	if err != nil {
		p.set(condition, metav1.ConditionFalse, ReasonWorkspaceNotReady, err.Error())
		return false, nil
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: service.Namespace, Name: kubeconfigSecretName(service)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, service, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, labels(p))
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{resources.KubeconfigKey: kubeconfig}
		return nil
	}); err != nil {
		return false, err
	}
	sum := sha256.Sum256(kubeconfig)
	p.kubeconfigHash = hex.EncodeToString(sum[:8])

	service.Status.WorkspacePath = WorkspacePath(service.Name)
	service.Status.KubeconfigSecretRef = &operatorv1alpha1.SecretKeyReference{Name: secret.Name, Key: resources.KubeconfigKey}
	p.set(condition, metav1.ConditionTrue, "", "")
	return true, nil
}

// ownerOf is what CreatedForAnnotation says of a SystemWorkspace created for
// service.
func ownerOf(service *operatorv1alpha1.PlatformService) string {
	return service.Namespace + "/" + service.Name
}

// keepKubeconfig has the pass go on with the kubeconfig the service's Secret
// holds, when it holds one: kept says so.
func (r *Reconciler) keepKubeconfig(ctx context.Context, p *pass) (kept bool, err error) {
	secret := &corev1.Secret{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: p.service.Namespace, Name: kubeconfigSecretName(p.service)}, secret)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	kubeconfig := secret.Data[resources.KubeconfigKey]
	if len(kubeconfig) == 0 {
		return false, nil
	}
	sum := sha256.Sum256(kubeconfig)
	p.kubeconfigHash = hex.EncodeToString(sum[:8])
	return true, nil
}
