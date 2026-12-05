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

package workloadidentity

import (
	"context"
	"errors"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Options says whose identities a reconciler keeps.
type Options struct {
	// Owner is an empty object of the kind, &agentsv1alpha1.Agent{} say. The
	// kind is cluster-scoped, has a status subresource and is in the
	// manager's scheme.
	Owner Owner
	// AddonName is the value of OwnerLabel on the ServiceAccounts: the
	// add-on's name, which its claim selects on.
	AddonName string
	// Prefix starts every ServiceAccount's name (see Name). A DNS label.
	Prefix string
	// Uses is what each owner's ServiceAccount is granted: the objects the
	// owner names, by name. Nil writes no role and no binding.
	Uses Uses
	// Watches are the kinds Uses reads besides the owner.
	Watches []Watch
}

// Setup registers the reconciler on the add-on's multicluster manager. Call
// it on the manager of every leadership term: it keeps nothing between them.
// Controller names register process-wide, so that manager has to skip name
// validation, as every add-on's does.
func Setup(mgr mcmanager.Manager, opts Options) error {
	r, err := newReconciler(mgr, mgr.GetLocalManager().GetScheme(), opts)
	if err != nil {
		return err
	}
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("workloadidentity-"+opts.Prefix).
		For(opts.Owner).
		Watches(&corev1.ServiceAccount{}, mchandler.EnqueueRequestsFromMapFunc(r.ownerOf))
	if opts.Uses != nil {
		// A role or binding edited or deleted by hand is put back.
		b = b.Watches(&rbacv1.ClusterRole{}, mchandler.EnqueueRequestsFromMapFunc(r.ownerOf)).
			Watches(&rbacv1.ClusterRoleBinding{}, mchandler.EnqueueRequestsFromMapFunc(r.ownerOf))
		for _, w := range opts.Watches {
			b = b.Watches(w.Object, w.Handler)
		}
	}
	return b.Complete(r)
}

// Reconciler keeps the ServiceAccount of every object of one kind, in every
// workspace that bound the add-on.
type Reconciler struct {
	clusters  virtualworkspace.Clusters
	owner     Owner
	gvk       schema.GroupVersionKind
	addonName string
	prefix    string
	uses      Uses
}

func newReconciler(clusters virtualworkspace.Clusters, scheme *runtime.Scheme, opts Options) (*Reconciler, error) {
	if opts.Owner == nil || opts.AddonName == "" {
		return nil, errors.New("workloadidentity: Owner and AddonName are required")
	}
	if errs := validation.IsDNS1123Label(opts.Prefix); len(errs) > 0 {
		return nil, fmt.Errorf("workloadidentity: prefix %q: %v", opts.Prefix, errs)
	}
	gvk, err := apiutil.GVKForObject(opts.Owner, scheme)
	if err != nil {
		return nil, fmt.Errorf("workloadidentity: %w", err)
	}
	return &Reconciler{clusters: clusters, owner: opts.Owner, gvk: gvk, addonName: opts.AddonName, prefix: opts.Prefix, uses: opts.Uses}, nil
}

// Reconcile brings the object's ServiceAccount, the role and binding that
// grant it what the object names, and the status that records it, to what
// they should be. An object that is gone, or going, is left to kcp's garbage
// collector.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()

	owner := r.owner.DeepCopyObject().(Owner)
	if err := c.Get(ctx, req.NamespacedName, owner); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if owner.GetNamespace() != "" {
		// A namespaced owner cannot own an object in another namespace: kcp's
		// garbage collector would take its ServiceAccount for an orphan.
		return ctrl.Result{}, reconcile.TerminalError(fmt.Errorf("%s %s/%s is namespaced; a workload identity's owner is cluster-scoped", r.gvk.Kind, owner.GetNamespace(), owner.GetName()))
	}
	if !owner.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, nil
	}

	name, err := r.ensure(ctx, c, owner)
	if err != nil {
		return ctrl.Result{}, err
	}
	if r.uses != nil {
		grants, err := r.uses(ctx, c, owner)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("what %s %s uses: %w", r.gvk.Kind, owner.GetName(), err)
		}
		if err := r.grant(ctx, c, owner, name, grants); err != nil {
			return ctrl.Result{}, err
		}
	}
	if ns, n := owner.ServiceAccount(); ns == Namespace && n == name {
		return ctrl.Result{}, nil
	}
	patch := client.MergeFrom(owner.DeepCopyObject().(Owner))
	owner.SetServiceAccount(Namespace, name)
	if err := c.Status().Patch(ctx, owner, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("recording the ServiceAccount on %s %s: %w", r.gvk.Kind, owner.GetName(), err)
	}
	return ctrl.Result{}, nil
}

// ensure makes the object's ServiceAccount exist, labelled for the add-on's
// claim and owned by this incarnation of the object, and returns its name.
// One that was relabelled or disowned by hand is put back.
func (r *Reconciler) ensure(ctx context.Context, c client.Client, owner Owner) (string, error) {
	name := Name(r.prefix, owner.GetName(), owner.GetUID())
	ref := r.ownerReference(owner)

	account := &corev1.ServiceAccount{}
	err := c.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, account)
	if apierrors.IsNotFound(err) {
		account = &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Namespace:       Namespace,
			Name:            name,
			Labels:          map[string]string{OwnerLabel: r.addonName},
			OwnerReferences: []metav1.OwnerReference{ref},
		}}
		err = c.Create(ctx, account)
		if apierrors.IsAlreadyExists(err) {
			// It exists, and the claim does not reach it: someone took the
			// label off. Only they can put it back.
			return "", fmt.Errorf("ServiceAccount %s/%s exists without %s=%s, outside the add-on's reach", Namespace, name, OwnerLabel, r.addonName)
		}
		if err != nil {
			return "", fmt.Errorf("creating ServiceAccount %s/%s: %w", Namespace, name, err)
		}
		return name, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading ServiceAccount %s/%s: %w", Namespace, name, err)
	}

	owned := []metav1.OwnerReference{ref}
	if account.Labels[OwnerLabel] == r.addonName && equality.Semantic.DeepEqual(account.OwnerReferences, owned) {
		return name, nil
	}
	labels := maps.Clone(account.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[OwnerLabel] = r.addonName
	account.Labels = labels
	account.OwnerReferences = owned
	if err := c.Update(ctx, account); err != nil {
		return "", fmt.Errorf("repairing ServiceAccount %s/%s: %w", Namespace, name, err)
	}
	return name, nil
}

// ownerReference makes this incarnation of owner the controller of what the
// reconciler writes for it. No blockOwnerDeletion: that needs update on the
// owner's finalizers, which the add-on does not claim.
func (r *Reconciler) ownerReference(owner Owner) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: r.gvk.GroupVersion().String(),
		Kind:       r.gvk.Kind,
		Name:       owner.GetName(),
		UID:        owner.GetUID(),
		Controller: ptr.To(true),
	}
}

// ownerOf maps a ServiceAccount, role or binding to the object it belongs
// to (OwnerOf).
func (r *Reconciler) ownerOf(ctx context.Context, obj client.Object) []reconcile.Request {
	return OwnerOf(r.gvk)(ctx, obj)
}

// OwnerOf maps an object the reconciler wrote to the owner of kind gvk it
// belongs to, by its controller reference; another add-on's reconciler of the
// owner kind watches the roles with it. An update is mapped from the old
// object as well as the new, so one whose owner reference was removed by hand
// still reaches its owner.
func OwnerOf(gvk schema.GroupVersionKind) handler.MapFunc {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		ref := metav1.GetControllerOf(obj)
		if ref == nil || ref.Kind != gvk.Kind {
			return nil
		}
		if gv, err := schema.ParseGroupVersion(ref.APIVersion); err != nil || gv.Group != gvk.Group {
			return nil
		}
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Name: ref.Name}}}
	}
}
