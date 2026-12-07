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

package extensions

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// An AddonRequest's author is held to the rules a Request with spec.server
// naming their team workspace is held to.
func TestDelegatedAdmission(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.kcp.workspace("o1", "other")
	ctx := context.Background()

	if user, err := e.mgr.UserOf(ctx, identityOf("lead")); err != nil || user != "lead" {
		t.Fatalf("UserOf: %q %v", user, err)
	}
	if user, err := e.mgr.UserOf(ctx, "system:serviceaccount:default:tools"); err != nil || user != "" {
		t.Fatalf("UserOf a Token: %q %v", user, err)
	}
	for _, tc := range []struct {
		who, ws string
		may     bool
	}{
		{who: "lead", ws: "team", may: true},
		{who: "owner", ws: "team", may: true},
		{who: "owner", ws: "other", may: true},
		{who: "lead", ws: "other"},          // not theirs to administer
		{who: "dev", ws: "team"},            // a member, not an admin
		{who: "stranger", ws: "team"},       // not in the organization
		{who: "owner", ws: "addon-x"},       // an add-on's own workspace
		{who: "owner", ws: "missing-space"}, // no such workspace
	} {
		why, err := e.mgr.AdmitAddonRequest(ctx, tc.who, "o1", tc.ws)
		if err != nil {
			t.Fatalf("%s in %s: %v", tc.who, tc.ws, err)
		}
		if (why == "") != tc.may {
			t.Errorf("%s in %s: refusal %q, want may=%v", tc.who, tc.ws, why, tc.may)
		}
	}
}

func TestDelegatedStoreBindAndDelete(t *testing.T) {
	e := newEnv(t)
	people(e)
	ctx := context.Background()
	const name = "addon-greetings"

	ws, err := e.mgr.StoreAddonWorkspace(ctx, "lead", "o1", name, "Greetings", "team", func(meta *metav1.ObjectMeta) {
		meta.Annotations = map[string]string{"mark": "mine"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Spec.Creator != "lead" || ws.Spec.Type != tenancyv1alpha1.WorkspaceTypeAddon || ws.Spec.AddonServer.Workspace != "team" || ws.Annotations["mark"] != "mine" {
		t.Fatalf("stored: %+v", ws)
	}
	// Storing again finds what is there.
	again, err := e.mgr.StoreAddonWorkspace(ctx, "lead", "o1", name, "Greetings", "team", nil)
	if err != nil || again.UID != ws.UID {
		t.Fatalf("storing again: %v %+v", err, again)
	}

	// Nothing to bind before the add-on is published.
	_ = e.kcp.EnsureAddon(ctx, "o1", name, "Greetings")
	e.kcp.workspace("o1", name)
	published, refused, err := e.mgr.BindAddon(ctx, "lead", "o1", "team", name)
	if err != nil || published || refused != "" {
		t.Fatalf("binding an unpublished add-on: %v %v %q", published, err, refused)
	}
	e.kcp.publish("o1", name, "greetings.example.com")
	// A member of the workspace may not bind.
	if _, refused, err := e.mgr.BindAddon(ctx, "dev", "o1", "team", name); err != nil || refused == "" {
		t.Fatalf("a member bound: %v %q", err, refused)
	}
	published, refused, err = e.mgr.BindAddon(ctx, "lead", "o1", "team", name)
	if err != nil || !published || refused != "" {
		t.Fatalf("binding: %v %v %q", published, err, refused)
	}
	if exists, _, err := e.mgr.AddonBinding(ctx, "o1", "team", name); err != nil || !exists {
		t.Fatalf("the binding: %v %v", exists, err)
	}

	// Still bound: the workspace stays.
	if err := e.mgr.DeleteAddonWorkspace(ctx, "o1", name, ws.UID); !apierrors.IsConflict(err) {
		t.Fatalf("deleting a bound add-on: %v", err)
	}
	if err := e.mgr.UnbindAddon(ctx, "o1", "team", name); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.UnbindAddon(ctx, "o1", "team", name); err != nil {
		t.Fatalf("unbinding again: %v", err)
	}
	if err := e.mgr.DeleteAddonWorkspace(ctx, "o1", name, ws.UID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.mgr.StoredAddonWorkspace(ctx, name); !apierrors.IsNotFound(err) {
		t.Fatalf("the stored Workspace: %v", err)
	}
}
