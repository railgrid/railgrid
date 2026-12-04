// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package restapi

import (
	"encoding/json"
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	tenancy "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridclient "github.com/railgrid/railgrid/pkg/client"
)

func TestWorkspaceMembershipDirectoryIncludesExactGeneration(t *testing.T) {
	const (
		userName   = "user-reader"
		accountUID = "reader-account-uid"
		generation = "1c637cef-50c0-4cd1-b264-ff39ecf37f30"
	)
	user := &tenancy.User{ObjectMeta: metav1.ObjectMeta{Name: userName, UID: accountUID}}
	mgr, _, dyn := newTestManager(t, user)
	// The fake dynamic client cannot pluralize a typed UMI list. Serve the
	// same list shape kcp returns so the request exercises the normal reader.
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(tenancy.SchemeGroupVersion.String())
	list.SetKind("UserMembershipIndexList")
	for _, name := range []string{userName, "account-missing"} {
		index := &tenancy.UserMembershipIndex{
			TypeMeta:   metav1.TypeMeta{APIVersion: tenancy.SchemeGroupVersion.String(), Kind: "UserMembershipIndex"},
			ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("umi-" + name)},
			Spec: tenancy.UserMembershipIndexSpec{Entries: []tenancy.MembershipIndexEntry{
				{OrgUUID: "org-a", WorkspaceUUID: "ws-1", Role: tenancy.MembershipRoleMember, AccessGeneration: generation},
			}},
		}
		data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(index)
		if err != nil {
			t.Fatal(err)
		}
		list.Items = append(list.Items, unstructured.Unstructured{Object: data})
	}
	dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("list", railgridclient.UserMembershipIndexGVR.Resource,
		func(_ clienttesting.Action) (bool, runtime.Object, error) { return true, list.DeepCopy(), nil })
	srv := newTestServer(t, mgr, adminTC("alice", "org-a", "ws-1"))
	defer srv.Close()
	res, err := srv.Client().Get(srv.URL + "/api/orgs/org-a/workspaces/ws-1/memberships")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("directory returned %d", res.StatusCode)
	}
	var output ListResponse[MembershipView]
	if err := json.NewDecoder(res.Body).Decode(&output); err != nil {
		t.Fatal(err)
	}
	if len(output.Items) != 2 || output.Items[0].User != userName ||
		output.Items[0].AccountUID != accountUID || output.Items[0].MembershipGeneration != generation {
		t.Fatalf("directory omitted the exact workspace membership identity: %+v", output.Items)
	}
	if output.Items[1].User != "account-missing" || output.Items[1].MembershipGeneration != "" {
		t.Fatalf("directory exposed a delegable identity without a current account: %+v", output.Items[1])
	}
}
