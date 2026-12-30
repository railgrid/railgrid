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

package addonrequest

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// publicationPoll is how often a request that asked to bind its add-on
// looks again for the add-on being published. Publication is the Addon in
// the add-on workspace naming an export that exists; the hub's export does
// not serve Addons, so nothing here is told when that happens.
const publicationPoll = 5 * time.Second

// Extensions is what the reconciler asks of the extensions API
// (pkg/virtual-workspaces/extensions, delegated.go): the rules a Request and
// an AddonBinding are served under, applied to the author.
type Extensions interface {
	UserOf(ctx context.Context, username string) (string, error)
	AdmitAddonRequest(ctx context.Context, user, org, team string) (string, error)
	StoreAddonWorkspace(ctx context.Context, user, org, name, displayName, team string, meta func(*metav1.ObjectMeta)) (*tenancyv1alpha1.Workspace, error)
	StoredAddonWorkspace(ctx context.Context, name string) (*tenancyv1alpha1.Workspace, error)
	DeleteAddonWorkspace(ctx context.Context, org, name string, uid types.UID) error
	BindAddon(ctx context.Context, user, org, team, addon string) (published bool, refused string, err error)
	AddonBinding(ctx context.Context, org, team, addon string) (exists, bound bool, err error)
	UnbindAddon(ctx context.Context, org, team, addon string) error
}

// Workspaces resolves a logical cluster to the workspace of an organization
// it is (pkg/hub/kcp.Bootstrapper).
type Workspaces interface {
	WorkspaceOfCluster(ctx context.Context, cluster string) (orgUUID, wsUUID string, ok bool, err error)
}

// reconciler turns an AddonRequest into its add-on. Everything it decides is
// in the request's status, written before it acts on it: the add-on's name
// is chosen and recorded first, so a pass that dies after making the add-on
// workspace finds it again by that name.
type reconciler struct {
	ext        Extensions
	workspaces Workspaces
	// newName names a new add-on.
	newName func() string
}

func newReconciler(ext Extensions, workspaces Workspaces) *reconciler {
	return &reconciler{ext: ext, workspaces: workspaces, newName: func() string { return kcp.AddonWorkspacePrefix + uuid.NewString() }}
}

// reconcile brings the AddonRequest name in the workspace of logical
// cluster cluster, read and written through cl, to what it asks.
func (r *reconciler) reconcile(ctx context.Context, cl client.Client, cluster, name string) (ctrl.Result, error) {
	var ar extensionsv1alpha1.AddonRequest
	if err := cl.Get(ctx, client.ObjectKey{Name: name}, &ar); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	org, team, ok, err := r.workspaces.WorkspaceOfCluster(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ok || kcp.IsAddonWorkspace(team) {
		org, team = "", ""
	}
	if ar.DeletionTimestamp != nil {
		return r.finalize(ctx, cl, &ar, cluster, org, team)
	}
	if org == "" {
		return ctrl.Result{}, r.fail(ctx, cl, &ar, "an AddonRequest is made in a team workspace of an organization")
	}
	if controllerutil.AddFinalizer(&ar, extensionsv1alpha1.AddonRequestFinalizer) {
		if err := cl.Update(ctx, &ar); err != nil {
			return ctrl.Result{}, err
		}
	}
	if ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
		return ctrl.Result{}, nil
	}
	before := ar.Status.DeepCopy()

	// The author: who kcp admitted the request from, as the platform knows
	// them. Taken once; the rules below are asked of them on every pass.
	if ar.Status.Author == "" {
		username := ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation]
		user := ""
		if username != "" {
			if user, err = r.ext.UserOf(ctx, username); err != nil {
				return ctrl.Result{}, err
			}
		}
		if user == "" {
			return ctrl.Result{}, r.fail(ctx, cl, &ar, fmt.Sprintf("the author %q has no account on the platform", username))
		}
		ar.Status.Author = user
	}

	if ar.Status.Addon == "" {
		why, err := r.ext.AdmitAddonRequest(ctx, ar.Status.Author, org, team)
		if err != nil {
			return ctrl.Result{}, err
		}
		if why != "" {
			return ctrl.Result{}, r.fail(ctx, cl, &ar, why)
		}
		ar.Status.Addon = r.newName()
		ar.Status.Phase = extensionsv1alpha1.AddonRequestPhaseProvisioning
		ar.Status.Message = "Making the add-on's workspace."
		ar.Status.ObservedGeneration = ar.Generation
		// Recorded before anything is made under it.
		return ctrl.Result{}, cl.Status().Update(ctx, &ar)
	}

	ws, err := r.ext.StoredAddonWorkspace(ctx, ar.Status.Addon)
	switch {
	case apierrors.IsNotFound(err):
		if ar.Status.ClusterName != "" {
			return ctrl.Result{}, r.fail(ctx, cl, &ar, "the add-on's workspace was deleted")
		}
		ws, err = r.ext.StoreAddonWorkspace(ctx, ar.Status.Author, org, ar.Status.Addon, ar.Spec.DisplayName, team, func(meta *metav1.ObjectMeta) {
			if meta.Labels == nil {
				meta.Labels = map[string]string{}
			}
			if meta.Annotations == nil {
				meta.Annotations = map[string]string{}
			}
			meta.Labels[extensionsv1alpha1.AddonRequestClusterLabel] = cluster
			meta.Annotations[extensionsv1alpha1.AddonRequestNameAnnotation] = ar.Name
			meta.Annotations[extensionsv1alpha1.AddonRequestUIDAnnotation] = string(ar.UID)
		})
		if err != nil {
			return ctrl.Result{}, err
		}
	case err != nil:
		return ctrl.Result{}, err
	}
	if !madeBy(ws, cluster, &ar) {
		return ctrl.Result{}, r.fail(ctx, cl, &ar, fmt.Sprintf("the add-on name %s is taken", ar.Status.Addon))
	}
	if ws.DeletionTimestamp != nil {
		return ctrl.Result{}, r.fail(ctx, cl, &ar, "the add-on's workspace is being deleted")
	}

	result := ctrl.Result{}
	switch ws.Status.Phase {
	case tenancyv1alpha1.WorkspacePhaseFailed:
		// As for a Request: a refused add-on workspace is not kept.
		if err := r.ext.DeleteAddonWorkspace(ctx, org, ws.Name, ws.UID); err != nil && !apierrors.IsNotFound(err) {
			klog.FromContext(ctx).Error(err, "Removing a refused add-on workspace", "addon", ws.Name)
		}
		return ctrl.Result{}, r.fail(ctx, cl, &ar, "the add-on's workspace was refused: "+ws.Status.Message)
	case tenancyv1alpha1.WorkspacePhaseReady:
		ar.Status.ClusterName = ws.Status.ClusterName
	}
	r.observeServer(&ar, ws)
	if ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseReady {
		if result, err = r.syncBinding(ctx, &ar, org, team); err != nil {
			return ctrl.Result{}, err
		}
	} else if ar.Spec.Bind {
		ar.Status.Binding = ""
		apimeta.SetStatusCondition(&ar.Status.Conditions, metav1.Condition{
			Type: extensionsv1alpha1.AddonRequestConditionBound, Status: metav1.ConditionFalse,
			Reason: "NotReady", Message: "The add-on is bound once it is ready and published.",
		})
	}
	ar.Status.ObservedGeneration = ar.Generation
	if equality.Semantic.DeepEqual(before, &ar.Status) {
		return result, nil
	}
	return result, cl.Status().Update(ctx, &ar)
}

// madeBy reports whether the stored Workspace ws is the add-on workspace of
// the AddonRequest ar in cluster.
func madeBy(ws *tenancyv1alpha1.Workspace, cluster string, ar *extensionsv1alpha1.AddonRequest) bool {
	return ws.Labels[extensionsv1alpha1.AddonRequestClusterLabel] == cluster &&
		ws.Annotations[extensionsv1alpha1.AddonRequestNameAnnotation] == ar.Name &&
		ws.Annotations[extensionsv1alpha1.AddonRequestUIDAnnotation] == string(ar.UID)
}

// observeServer takes the phase and the server's kubeconfig from the add-on
// workspace: Ready once the workspace is and the kubeconfig is in the team
// workspace.
func (r *reconciler) observeServer(ar *extensionsv1alpha1.AddonRequest, ws *tenancyv1alpha1.Workspace) {
	ready := metav1.Condition{Type: extensionsv1alpha1.AddonRequestConditionReady, Status: metav1.ConditionFalse}
	ar.Status.KubeconfigSecret = ""
	c := apimeta.FindStatusCondition(ws.Status.Conditions, tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig)
	switch {
	case ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady:
		ready.Reason, ready.Message = "Provisioning", "The add-on's workspace is being made."
		if ws.Status.Message != "" {
			ready.Message = ws.Status.Message
		}
	case c == nil:
		ready.Reason, ready.Message = "Provisioning", "The server's kubeconfig is being written."
	case c.Status != metav1.ConditionTrue:
		ready.Reason, ready.Message = c.Reason, c.Message
	default:
		ar.Status.KubeconfigSecret = c.Message
		ready.Status, ready.Reason = metav1.ConditionTrue, "Ready"
		ready.Message = fmt.Sprintf("The add-on %s is ready; its server's kubeconfig is in the Secret %s.", ar.Status.Addon, c.Message)
	}
	apimeta.SetStatusCondition(&ar.Status.Conditions, ready)
	ar.Status.Message = ready.Message
	ar.Status.Phase = extensionsv1alpha1.AddonRequestPhaseProvisioning
	if ready.Status == metav1.ConditionTrue {
		ar.Status.Phase = extensionsv1alpha1.AddonRequestPhaseReady
	}
}

// syncBinding binds the add-on here while spec.bind asks for it and unbinds
// it when it no longer does.
func (r *reconciler) syncBinding(ctx context.Context, ar *extensionsv1alpha1.AddonRequest, org, team string) (ctrl.Result, error) {
	if !ar.Spec.Bind {
		if ar.Status.Binding != "" {
			if err := r.ext.UnbindAddon(ctx, org, team, ar.Status.Addon); err != nil {
				return ctrl.Result{}, err
			}
		}
		ar.Status.Binding = ""
		apimeta.RemoveStatusCondition(&ar.Status.Conditions, extensionsv1alpha1.AddonRequestConditionBound)
		return ctrl.Result{}, nil
	}
	bound := metav1.Condition{Type: extensionsv1alpha1.AddonRequestConditionBound, Status: metav1.ConditionFalse}
	published, refused, err := r.ext.BindAddon(ctx, ar.Status.Author, org, team, ar.Status.Addon)
	if err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	var result ctrl.Result
	switch {
	case err != nil:
		// kcp is still removing the workspace's binding of the add-on: an
		// unbind, or the hub moving it to the add-on's new export. Its
		// removal is an event of the binding, which reconciles this again.
		ar.Status.Binding = extensionsv1alpha1.AddonRequestBindingBinding
		bound.Reason, bound.Message = "Binding", "kcp is removing the add-on's previous binding here; it is bound again once that is done."
	case refused != "":
		ar.Status.Binding = ""
		bound.Reason, bound.Message = "Refused", refused
	case !published:
		ar.Status.Binding = extensionsv1alpha1.AddonRequestBindingWaiting
		bound.Reason, bound.Message = "WaitingForPublication", "The add-on is bound once its server has run and published it."
		result.RequeueAfter = publicationPoll
	default:
		_, served, err := r.ext.AddonBinding(ctx, org, team, ar.Status.Addon)
		if err != nil {
			return ctrl.Result{}, err
		}
		ar.Status.Binding = extensionsv1alpha1.AddonRequestBindingBinding
		bound.Reason, bound.Message = "Binding", "kcp is binding the add-on's API here."
		if served {
			ar.Status.Binding = extensionsv1alpha1.AddonRequestBindingBound
			bound.Status, bound.Reason, bound.Message = metav1.ConditionTrue, "Bound", "The add-on's API is served in this workspace."
		}
	}
	apimeta.SetStatusCondition(&ar.Status.Conditions, bound)
	return result, nil
}

// fail records why the request failed. A Failed request is not tried again.
func (r *reconciler) fail(ctx context.Context, cl client.Client, ar *extensionsv1alpha1.AddonRequest, why string) error {
	if ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed && ar.Status.Message == why {
		return nil
	}
	ar.Status.Phase, ar.Status.Message = extensionsv1alpha1.AddonRequestPhaseFailed, why
	ar.Status.ObservedGeneration = ar.Generation
	apimeta.SetStatusCondition(&ar.Status.Conditions, metav1.Condition{
		Type: extensionsv1alpha1.AddonRequestConditionReady, Status: metav1.ConditionFalse, Reason: "Failed", Message: why,
	})
	return cl.Status().Update(ctx, ar)
}

// finalize removes what the request made: the add-on's binding here, then
// its workspace, which waits while another workspace binds it. The workspace's
// own binding is unbound even if the stored Workspace is already terminating
// or gone, so no orphaned APIBinding stays behind. The finalizer goes once the
// stored Workspace is gone and the binding here has been unbound.
func (r *reconciler) finalize(ctx context.Context, cl client.Client, ar *extensionsv1alpha1.AddonRequest, cluster, org, team string) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(ar, extensionsv1alpha1.AddonRequestFinalizer) {
		return ctrl.Result{}, nil
	}
	if org != "" && ar.Status.Addon != "" {
		ws, err := r.ext.StoredAddonWorkspace(ctx, ar.Status.Addon)
		switch {
		case apierrors.IsNotFound(err):
			if err := r.ext.UnbindAddon(ctx, org, team, ar.Status.Addon); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, r.note(ctx, cl, ar, err)
			}
		case err != nil:
			return ctrl.Result{}, err
		case !madeBy(ws, cluster, ar):
		case ws.DeletionTimestamp != nil:
			if err := r.ext.UnbindAddon(ctx, org, team, ar.Status.Addon); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, r.note(ctx, cl, ar, err)
			}
			// Its removal is an event of the stored Workspace.
			return ctrl.Result{}, nil
		default:
			if err := r.ext.UnbindAddon(ctx, org, team, ar.Status.Addon); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, r.note(ctx, cl, ar, err)
			}
			if err := r.ext.DeleteAddonWorkspace(ctx, org, ws.Name, ws.UID); err != nil {
				return ctrl.Result{}, r.note(ctx, cl, ar, err)
			}
			return ctrl.Result{}, nil
		}
	}
	controllerutil.RemoveFinalizer(ar, extensionsv1alpha1.AddonRequestFinalizer)
	return ctrl.Result{}, cl.Update(ctx, ar)
}

// note says in status why a deletion waits, and returns err so the deletion
// is tried again with backoff: what it waits for (another workspace
// unbinding the add-on) happens in other workspaces.
func (r *reconciler) note(ctx context.Context, cl client.Client, ar *extensionsv1alpha1.AddonRequest, err error) error {
	message := "Deleting: " + err.Error()
	if ar.Status.Message != message {
		ar.Status.Message = message
		if updateErr := cl.Status().Update(ctx, ar); updateErr != nil {
			klog.FromContext(ctx).Error(updateErr, "Recording why an AddonRequest's deletion waits")
		}
	}
	return err
}
