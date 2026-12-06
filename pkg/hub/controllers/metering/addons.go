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

package metering

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

const (
	// AddonBindingName is the APIBinding a core add-on's workspace carries
	// to metering's export for those who report usage, which is also the
	// export's name. It serves UsageRecord, the kind an add-on writes into
	// its own workspace to say how many of its objects each workspace holds
	// (pkg/addons/sdk/usage).
	AddonBindingName = "metering-provider"
	// LabelManagedBy marks the bindings the hub created.
	LabelManagedBy = "metering.railgrid.ai/managed-by"
)

var gvrAPIBindings = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}

// AddonBindingOptions configures the add-on binding controller.
type AddonBindingOptions struct {
	// Metering is a client for metering's workspace.
	Metering dynamic.Interface
	// Addons is a rest.Config for the workspace of every core add-on, by
	// name.
	Addons map[string]*rest.Config
}

// SetupAddonBindings registers the controller that binds metering's
// AddonBindingName export into the workspace of every core add-on, once
// metering is installed. The binding is the whole wiring: metering engages
// any workspace that binds the export, and an add-on starts reporting when
// the kind is served in its workspace.
//
// mgr is a manager of the workspace SystemWorkspaces are stored in. The
// SystemWorkspace named after metering is what the controller follows: a
// platform manager asking for it is how metering comes to be, and a hub that
// takes the lead sees it again, which covers a core add-on named since.
//
// Only core add-ons are bound. A UsageRecord states usage for any workspace
// its writer names, so writing one is the platform's own add-ons' to do, not
// an organization's. A binding is never removed: kcp refuses to delete one
// while objects of it remain.
func SetupAddonBindings(mgr manager.Manager, opts AddonBindingOptions) error {
	if opts.Metering == nil {
		return fmt.Errorf("metering add-on bindings: Metering is required")
	}
	r := &addonBindings{client: mgr.GetClient(), metering: opts.Metering, addons: map[string]dynamic.Interface{}}
	for name, config := range opts.Addons {
		workspace, err := dynamic.NewForConfig(config)
		if err != nil {
			return fmt.Errorf("creating the client for the workspace of add-on %s: %w", name, err)
		}
		r.addons[name] = workspace
	}
	if err := builder.ControllerManagedBy(mgr).
		Named("metering-addon-bindings").
		For(&managementv1alpha1.SystemWorkspace{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			return o.GetName() == kcp.MeteringServiceName
		}))).
		Complete(r); err != nil {
		return fmt.Errorf("setting up the metering add-on binding controller: %w", err)
	}
	return nil
}

type addonBindings struct {
	client   client.Client
	metering dynamic.Interface
	addons   map[string]dynamic.Interface
}

func (r *addonBindings) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx)
	var sw managementv1alpha1.SystemWorkspace
	if err := r.client.Get(ctx, req.NamespacedName, &sw); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if sw.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	ok, err := installed(ctx, r.metering)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ok {
		// The workspace is asked for and metering's own init has not run in
		// it yet. That happens in another logical cluster, where this
		// manager has no watch.
		return ctrl.Result{RequeueAfter: notInstalledRetry}, nil
	}
	var errs []error
	for name, workspace := range r.addons {
		if err := ensureAddonBinding(ctx, workspace, logger.WithValues("addon", name)); err != nil {
			errs = append(errs, fmt.Errorf("binding %s in the workspace of add-on %s: %w", AddonBindingName, name, err))
		}
	}
	return ctrl.Result{}, errors.Join(errs...)
}

// ensureAddonBinding creates the binding in the add-on workspace when it is
// missing. One of that name that points at another export is left alone and
// logged: kcp does not let a binding change its export, and the object is
// not the hub's.
func ensureAddonBinding(ctx context.Context, workspace dynamic.Interface, logger klog.Logger) error {
	res := workspace.Resource(gvrAPIBindings)
	want := addonBinding()
	existing, err := res.Get(ctx, AddonBindingName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := res.Create(ctx, want, metav1.CreateOptions{FieldManager: FieldManager}); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
		logger.Info("Add-on workspace bound to metering; the add-on can report usage")
		return nil
	}
	if err != nil {
		return err
	}
	path, _, _ := unstructured.NestedString(existing.Object, "spec", "reference", "export", "path")
	name, _, _ := unstructured.NestedString(existing.Object, "spec", "reference", "export", "name")
	if path != kcp.SystemServicePath(kcp.MeteringServiceName) || name != AddonBindingName {
		logger.Info("The add-on workspace's metering binding points at another export; leaving it", "export", path+":"+name)
	}
	return nil
}

func addonBinding() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(gvrAPIBindings.GroupVersion().String())
	u.SetKind("APIBinding")
	u.SetName(AddonBindingName)
	u.SetLabels(map[string]string{LabelManagedBy: FieldManager})
	_ = unstructured.SetNestedMap(u.Object, map[string]any{
		"reference": map[string]any{
			"export": map[string]any{"path": kcp.SystemServicePath(kcp.MeteringServiceName), "name": AddonBindingName},
		},
	}, "spec")
	return u
}
