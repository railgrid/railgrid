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

// Package metering gives every Organization its billing objects in the
// metering platform service (contrib-metering, the SystemWorkspace
// "metering"): what is used is counted, limited and billed per Organization.
//
// For each Organization the hub writes three objects into metering's
// workspace, all named after it:
//
//	Account            the billing unit
//	Entitlement        the Account's plan; created on the default plan and
//	                   then left alone
//	MembershipReport   which workspaces are the Organization's: its own and
//	                   its team workspaces
//
// The Entitlement is the one place a plan lives. A platform manager or
// metering's own billing changes it there; the hub never writes it again, so
// nothing the hub does can undo a purchase or an operator's assignment.
//
// Metering is optional. Until a platform manager installs it there is nothing
// to write to, and an Organization is looked at again later.
package metering

import (
	"context"
	"fmt"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

const (
	// Reporter is the hub's name on the MembershipReports it writes. Each
	// reporter owns its own report per account; metering unions them.
	Reporter = "railgrid-hub"
	// FieldManager is the hub's server-side-apply manager in metering's
	// workspace.
	FieldManager = "railgrid-hub"
	// LabelOrganization marks the objects the hub keeps for an Organization
	// with its name.
	LabelOrganization = "tenants.railgrid.ai/organization"

	// DefaultPlan is the Plan an Organization starts on unless the hub is
	// told another.
	DefaultPlan = "free"

	// EndpointsConfigMap is the object metering's own init publishes in its
	// workspace; that it is there is what "metering is installed" means.
	EndpointsConfigMap = "metering-endpoints"
	endpointsNamespace = "default"

	// membershipRefresh is the backstop for a workspace that changed without
	// the hub: every create and delete the hub serves reaches this
	// reconciler at once, through WorkspacesChangedAnnotation.
	membershipRefresh = 10 * time.Minute
	// notInstalledRetry is how long to wait for metering to appear before
	// looking at an Organization again.
	notInstalledRetry = time.Minute
)

var (
	gvrAccounts          = schema.GroupVersionResource{Group: "metering.contrib.kcp.io", Version: "v1alpha1", Resource: "accounts"}
	gvrEntitlements      = schema.GroupVersionResource{Group: "metering.contrib.kcp.io", Version: "v1alpha1", Resource: "entitlements"}
	gvrMembershipReports = schema.GroupVersionResource{Group: "metering.contrib.kcp.io", Version: "v1alpha1", Resource: "membershipreports"}
	gvrConfigMaps        = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
)

// Members lists the workspaces whose usage is an Organization's;
// kcp.Bootstrapper implements it.
type Members interface {
	OrganizationMembers(ctx context.Context, orgUUID string) (members []kcp.AccountMember, ok bool, err error)
}

// Options configures the controller.
type Options struct {
	// Metering is a client for metering's workspace.
	Metering dynamic.Interface
	// Members lists an Organization's workspaces.
	Members Members
	// DefaultPlan is the Plan a new Organization's Entitlement names.
	DefaultPlan string
}

// SetupWithManager registers the controller with a manager of the workspace
// Organizations are stored in.
func SetupWithManager(mgr manager.Manager, opts Options) error {
	if opts.Metering == nil || opts.Members == nil {
		return fmt.Errorf("metering controller: Metering and Members are required")
	}
	if opts.DefaultPlan == "" {
		opts.DefaultPlan = DefaultPlan
	}
	r := &reconciler{client: mgr.GetClient(), opts: opts}
	if err := builder.ControllerManagedBy(mgr).
		Named("metering-accounts").
		For(&tenancyv1alpha1.Organization{}).
		Complete(r); err != nil {
		return fmt.Errorf("setting up the metering account controller: %w", err)
	}
	// An Organization deleted while no hub was leading never reaches
	// Reconcile: what it left in metering's workspace is removed once, at
	// the start of each term.
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if !mgr.GetCache().WaitForCacheSync(ctx) {
			return nil
		}
		if err := r.removeOrphans(ctx); err != nil {
			klog.FromContext(ctx).Error(err, "Removing the metering objects of deleted organizations failed; it is tried again when a hub next takes the lead")
		}
		return nil
	}))
}

type reconciler struct {
	client client.Client
	opts   Options
}

func (r *reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("organization", req.Name)
	installed, err := r.installed(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !installed {
		return ctrl.Result{RequeueAfter: notInstalledRetry}, nil
	}

	var org tenancyv1alpha1.Organization
	if err := r.client.Get(ctx, req.NamespacedName, &org); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.remove(ctx, req.Name)
		}
		return ctrl.Result{}, err
	}
	members, ok, err := r.opts.Members.OrganizationMembers(ctx, org.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ok {
		// Its workspace is not there yet. The organization controller's
		// status update when it is brings the Organization back here.
		return ctrl.Result{}, nil
	}
	if err := r.applyAccount(ctx, &org); err != nil {
		return ctrl.Result{}, fmt.Errorf("account: %w", err)
	}
	if err := r.ensureEntitlement(ctx, &org, logger); err != nil {
		return ctrl.Result{}, fmt.Errorf("entitlement: %w", err)
	}
	if err := r.applyMembership(ctx, org.Name, members); err != nil {
		return ctrl.Result{}, fmt.Errorf("membership report: %w", err)
	}
	return ctrl.Result{RequeueAfter: membershipRefresh}, nil
}

// installed reports whether metering is in its workspace: the workspace
// exists and metering's init has published its endpoints there.
func (r *reconciler) installed(ctx context.Context) (bool, error) {
	return installed(ctx, r.opts.Metering)
}

func (r *reconciler) applyAccount(ctx context.Context, org *tenancyv1alpha1.Organization) error {
	displayName := org.Spec.DisplayName
	if displayName == "" {
		displayName = org.Name
	}
	u := newObject("Account", org.Name, org.Name)
	_ = unstructured.SetNestedMap(u.Object, map[string]any{"displayName": displayName}, "spec")
	return applyObject(ctx, r.opts.Metering.Resource(gvrAccounts), u)
}

// ensureEntitlement creates the Organization's Entitlement on the default
// plan when it has none. One that exists is somebody else's to change.
func (r *reconciler) ensureEntitlement(ctx context.Context, org *tenancyv1alpha1.Organization, logger klog.Logger) error {
	res := r.opts.Metering.Resource(gvrEntitlements)
	_, err := res.Get(ctx, org.Name, metav1.GetOptions{})
	if err == nil || !apierrors.IsNotFound(err) {
		return err
	}
	u := newObject("Entitlement", org.Name, org.Name)
	_ = unstructured.SetNestedMap(u.Object, map[string]any{"account": org.Name, "plan": r.opts.DefaultPlan}, "spec")
	if _, err := res.Create(ctx, u, metav1.CreateOptions{FieldManager: FieldManager}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	logger.Info("Organization placed on the default plan", "plan", r.opts.DefaultPlan)
	return nil
}

func (r *reconciler) applyMembership(ctx context.Context, orgName string, members []kcp.AccountMember) error {
	res := r.opts.Metering.Resource(gvrMembershipReports)
	name := reportName(orgName)
	want := make([]any, 0, len(members))
	for _, m := range members {
		want = append(want, map[string]any{"cluster": m.Cluster, "path": m.Path})
	}
	// observedAt changes on every write, so an unchanged report is not
	// written: metering rebuilds its index on each update.
	if existing, err := res.Get(ctx, name, metav1.GetOptions{}); err == nil {
		current, _, _ := unstructured.NestedSlice(existing.Object, "spec", "members")
		account, _, _ := unstructured.NestedString(existing.Object, "spec", "account")
		if account == orgName && reflect.DeepEqual(memberSet(current), memberSet(want)) {
			return nil
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	u := newObject("MembershipReport", name, orgName)
	_ = unstructured.SetNestedField(u.Object, map[string]any{
		"account":    orgName,
		"reporter":   Reporter,
		"observedAt": time.Now().UTC().Format(time.RFC3339),
		"members":    want,
	}, "spec")
	return applyObject(ctx, res, u)
}

// remove deletes what the hub keeps for an Organization that is gone. The
// Account goes last: the other two name it.
func (r *reconciler) remove(ctx context.Context, orgName string) error {
	for _, d := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{
		{gvrMembershipReports, reportName(orgName)},
		{gvrEntitlements, orgName},
		{gvrAccounts, orgName},
	} {
		if err := r.opts.Metering.Resource(d.gvr).Delete(ctx, d.name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s %s: %w", d.gvr.Resource, d.name, err)
		}
	}
	return nil
}

// removeOrphans removes the objects of every Organization that no longer
// exists, found by the label the hub put on their Accounts.
func (r *reconciler) removeOrphans(ctx context.Context) error {
	installed, err := r.installed(ctx)
	if err != nil || !installed {
		return err
	}
	accounts, err := r.opts.Metering.Resource(gvrAccounts).List(ctx, metav1.ListOptions{LabelSelector: LabelOrganization})
	if err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}
	for i := range accounts.Items {
		orgName := accounts.Items[i].GetLabels()[LabelOrganization]
		var org tenancyv1alpha1.Organization
		err := r.client.Get(ctx, types.NamespacedName{Name: orgName}, &org)
		if err == nil {
			continue
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
		if err := r.remove(ctx, orgName); err != nil {
			return err
		}
		klog.FromContext(ctx).Info("Removed the metering objects of a deleted organization", "organization", orgName)
	}
	return nil
}

func reportName(orgName string) string { return Reporter + "." + orgName }

func newObject(kind, name, orgName string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	u.SetKind(kind)
	u.SetName(name)
	u.SetLabels(map[string]string{LabelOrganization: orgName})
	return u
}

// applyObject is apply, replaced in tests: the fake dynamic client does not
// serve server-side apply.
var applyObject = apply

func apply(ctx context.Context, res dynamic.ResourceInterface, u *unstructured.Unstructured) error {
	data, err := u.MarshalJSON()
	if err != nil {
		return err
	}
	force := true
	_, err = res.Patch(ctx, u.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{FieldManager: FieldManager, Force: &force})
	return err
}

// memberSet is a report's members without their order.
func memberSet(members []any) map[string]bool {
	out := map[string]bool{}
	for _, m := range members {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		c, _ := mm["cluster"].(string)
		p, _ := mm["path"].(string)
		out[c+" "+p] = true
	}
	return out
}
