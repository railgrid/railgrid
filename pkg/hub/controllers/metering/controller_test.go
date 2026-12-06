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
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

const org = "0f6f6d6e-0000-4000-8000-000000000001"

type members map[string][]kcp.AccountMember

func (m members) OrganizationMembers(_ context.Context, orgUUID string) ([]kcp.AccountMember, bool, error) {
	got, ok := m[orgUUID]
	return got, ok, nil
}

func init() {
	// The fake dynamic client does not serve server-side apply.
	applyObject = func(ctx context.Context, res dynamic.ResourceInterface, u *unstructured.Unstructured) error {
		existing, err := res.Get(ctx, u.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = res.Create(ctx, u, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		u.SetResourceVersion(existing.GetResourceVersion())
		_, err = res.Update(ctx, u, metav1.UpdateOptions{})
		return err
	}
}

func endpoints() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	u.SetNamespace(endpointsNamespace)
	u.SetName(EndpointsConfigMap)
	return u
}

func newReconciler(t *testing.T, m members, tenants []client.Object, metering ...runtime.Object) (*reconciler, dynamic.Interface) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrAccounts:          "AccountList",
		gvrEntitlements:      "EntitlementList",
		gvrMembershipReports: "MembershipReportList",
		gvrConfigMaps:        "ConfigMapList",
	}, metering...)
	return &reconciler{
		client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(tenants...).Build(),
		opts:   Options{Metering: dyn, Members: m, DefaultPlan: "free"},
	}, dyn
}

func organization() *tenancyv1alpha1.Organization {
	return &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: org},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Acme"},
	}
}

func reconcile(t *testing.T, r *reconciler) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: org}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func get(t *testing.T, dyn dynamic.Interface, gvr schema.GroupVersionResource, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := dyn.Resource(gvr).Get(context.Background(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestNotInstalledWritesNothing(t *testing.T) {
	r, dyn := newReconciler(t, members{org: {{Cluster: "c1", Path: "root:railgrid:tenants:" + org}}}, []client.Object{organization()})
	if res := reconcile(t, r); res.RequeueAfter != notInstalledRetry {
		t.Fatalf("RequeueAfter = %v, want %v", res.RequeueAfter, notInstalledRetry)
	}
	if get(t, dyn, gvrAccounts, org) != nil {
		t.Fatal("an Account was written without metering installed")
	}
}

func TestOrganizationGetsItsObjects(t *testing.T) {
	path := "root:railgrid:tenants:" + org
	m := members{org: {{Cluster: "c1", Path: path}, {Cluster: "c2", Path: path + ":team"}}}
	r, dyn := newReconciler(t, m, []client.Object{organization()}, endpoints())
	if res := reconcile(t, r); res.RequeueAfter != membershipRefresh {
		t.Fatalf("RequeueAfter = %v, want %v", res.RequeueAfter, membershipRefresh)
	}

	account := get(t, dyn, gvrAccounts, org)
	if account == nil {
		t.Fatal("no Account")
	}
	if name, _, _ := unstructured.NestedString(account.Object, "spec", "displayName"); name != "Acme" {
		t.Errorf("Account displayName = %q", name)
	}
	if account.GetLabels()[LabelOrganization] != org {
		t.Errorf("Account labels = %v", account.GetLabels())
	}
	entitlement := get(t, dyn, gvrEntitlements, org)
	if plan, _, _ := unstructured.NestedString(entitlement.Object, "spec", "plan"); plan != "free" {
		t.Errorf("Entitlement plan = %q, want free", plan)
	}
	report := get(t, dyn, gvrMembershipReports, reportName(org))
	got, _, _ := unstructured.NestedSlice(report.Object, "spec", "members")
	if len(got) != 2 {
		t.Fatalf("report members = %v", got)
	}

	// A workspace more is reported; the same members are not written again.
	before := report.GetResourceVersion()
	reconcile(t, r)
	if rv := get(t, dyn, gvrMembershipReports, reportName(org)).GetResourceVersion(); rv != before {
		t.Errorf("an unchanged report was rewritten")
	}
	m[org] = append(m[org], kcp.AccountMember{Cluster: "c3", Path: path + ":other"})
	reconcile(t, r)
	got, _, _ = unstructured.NestedSlice(get(t, dyn, gvrMembershipReports, reportName(org)).Object, "spec", "members")
	if len(got) != 3 {
		t.Fatalf("report members after a create = %v", got)
	}
}

func TestExistingPlanIsLeftAlone(t *testing.T) {
	bought := newObject("Entitlement", org, org)
	_ = unstructured.SetNestedMap(bought.Object, map[string]any{"account": org, "plan": "team"}, "spec")
	r, dyn := newReconciler(t, members{org: {{Cluster: "c1", Path: "p"}}}, []client.Object{organization()}, endpoints(), bought)
	reconcile(t, r)
	if plan, _, _ := unstructured.NestedString(get(t, dyn, gvrEntitlements, org).Object, "spec", "plan"); plan != "team" {
		t.Fatalf("Entitlement plan = %q: the hub changed a plan it did not set", plan)
	}
}

func TestWorkspaceNotThereYet(t *testing.T) {
	r, dyn := newReconciler(t, members{}, []client.Object{organization()}, endpoints())
	if res := reconcile(t, r); res.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %v, want none", res.RequeueAfter)
	}
	if get(t, dyn, gvrAccounts, org) != nil {
		t.Fatal("an Account was written for an organization without a workspace")
	}
}

func TestDeletedOrganizationIsRemoved(t *testing.T) {
	m := members{org: {{Cluster: "c1", Path: "p"}}}
	r, dyn := newReconciler(t, m, []client.Object{organization()}, endpoints())
	reconcile(t, r)
	if err := r.client.Delete(context.Background(), organization()); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r)
	for _, gone := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{{gvrAccounts, org}, {gvrEntitlements, org}, {gvrMembershipReports, reportName(org)}} {
		if get(t, dyn, gone.gvr, gone.name) != nil {
			t.Errorf("%s %s outlived its organization", gone.gvr.Resource, gone.name)
		}
	}
}

func TestOrphansAreRemoved(t *testing.T) {
	const gone = "0f6f6d6e-0000-4000-8000-000000000002"
	orphan := newObject("Account", gone, gone)
	foreign := &unstructured.Unstructured{}
	foreign.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	foreign.SetKind("Account")
	foreign.SetName("somebody-elses")
	r, dyn := newReconciler(t, members{org: {{Cluster: "c1", Path: "p"}}}, []client.Object{organization()}, endpoints(), orphan, foreign)
	reconcile(t, r)
	if err := r.removeOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if get(t, dyn, gvrAccounts, gone) != nil {
		t.Error("the Account of a deleted organization is still there")
	}
	if get(t, dyn, gvrAccounts, org) == nil {
		t.Error("the Account of a living organization was removed")
	}
	if get(t, dyn, gvrAccounts, "somebody-elses") == nil {
		t.Error("an Account the hub did not write was removed")
	}
}
