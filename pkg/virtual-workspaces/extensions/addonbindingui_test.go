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
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/registry/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/portal"
)

// fakeUI is the add-ons' main.js as the hub reads it, per org/addon.
type fakeUI struct{ scripts map[string]string }

func (f *fakeUI) Bundle(_ context.Context, org, name string) (*portal.AddonBundle, error) {
	script, ok := f.scripts[org+"/"+name]
	if !ok {
		return nil, nil
	}
	return &portal.AddonBundle{Script: []byte(script), Digest: portal.ScriptDigest([]byte(script))}, nil
}

func (f *fakeUI) ScriptPath(_ context.Context, org, name, digest string) (string, error) {
	return "/grant/" + org + "/" + name + "/" + digest, nil
}

// uiEnv is o1 with an add-on with pages, Widgets, written by lead and bound
// in o1's team workspace; dev is a member there, owner the organization's
// admin; stranger is the admin of another organization.
func uiEnv(t *testing.T) (*env, *fakeUI, string) {
	t.Helper()
	e := newEnv(t)
	people(e)
	widgets := e.request("lead", "o1", "Widgets")
	e.kcp.publish("o1", widgets, "widgets")
	e.kcp.addons["o1/"+widgets].Spec.UI = &extensionsv1alpha1.AddonUI{Group: "widgets.example.com", Version: "v1"}
	ui := &fakeUI{scripts: map[string]string{"o1/" + widgets: "build 1"}}
	e.mgr.WithAddonUI(ui)
	if _, err := e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: widgets}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.org("o2")
	e.kcp.join("stranger", "o2", "", admin)
	return e, ui, widgets
}

func uiOf(t *testing.T, e *env, who, scope, name string) *extensionsv1alpha1.AddonBindingUIStatus {
	t.Helper()
	obj, err := e.mgr.addonBindings().Get(as(who, scope), name, nil)
	wantCode(t, err, 0)
	return obj.(*extensionsv1alpha1.AddonBinding).Status.UI
}

func approve(e *env, who, name, digest string) error {
	_, _, err := e.mgr.addonBindings().Update(as(who, "o1:team"), name, rest.DefaultUpdatedObjectInfo(&extensionsv1alpha1.AddonBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       extensionsv1alpha1.AddonBindingSpec{UI: &extensionsv1alpha1.AddonBindingUI{ApprovedDigest: digest}},
	}), nil, nil, false, nil)
	return err
}

func wantAccess(t *testing.T, what string, got *extensionsv1alpha1.AddonBindingUIStatus, access string) {
	t.Helper()
	if got == nil || got.Access != access {
		t.Fatalf("%s: status.ui is %+v, want access %s", what, got, access)
	}
	if (access == extensionsv1alpha1.AddonUIAccessAllowed) != (got.Script != "") {
		t.Fatalf("%s: script %q with access %s", what, got.Script, access)
	}
}

// The platform switch: off, nobody runs an organization's add-on's pages,
// its authors included, and nothing can be approved.
func TestAddonUISwitchedOff(t *testing.T) {
	e, ui, widgets := uiEnv(t)
	e.mgr.ui = nil
	wantAccess(t, "the author", uiOf(t, e, "lead", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessDisabled)
	wantAccess(t, "a member", uiOf(t, e, "dev", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessDisabled)
	wantCode(t, approve(e, "owner", widgets, portal.ScriptDigest([]byte(ui.scripts["o1/"+widgets]))), http.StatusBadRequest)
}

// The authors run every build; a member runs only the build an admin
// approved, and a new build needs a new approval.
func TestAddonUIApproval(t *testing.T) {
	e, ui, widgets := uiEnv(t)
	build1 := portal.ScriptDigest([]byte("build 1"))

	author := uiOf(t, e, "lead", "o1:team", widgets)
	wantAccess(t, "the author", author, extensionsv1alpha1.AddonUIAccessAllowed)
	if !author.Author || author.Digest != build1 || author.Script != "/grant/o1/"+widgets+"/"+build1 {
		t.Fatalf("the author's status.ui is %+v", author)
	}
	member := uiOf(t, e, "dev", "o1:team", widgets)
	wantAccess(t, "a member, before approval", member, extensionsv1alpha1.AddonUIAccessApprovalRequired)
	if member.Author || member.CanApprove || member.Digest != build1 {
		t.Fatalf("a member's status.ui is %+v", member)
	}
	// The organization's admin is admin of the workspace, and no author.
	orgAdmin := uiOf(t, e, "owner", "o1:team", widgets)
	wantAccess(t, "the organization's admin, before approval", orgAdmin, extensionsv1alpha1.AddonUIAccessApprovalRequired)
	if !orgAdmin.CanApprove {
		t.Fatalf("the organization's admin may not approve: %+v", orgAdmin)
	}

	wantCode(t, approve(e, "dev", widgets, build1), http.StatusForbidden)
	wantCode(t, approve(e, "owner", widgets, portal.ScriptDigest([]byte("another build"))), http.StatusConflict)
	wantCode(t, approve(e, "owner", widgets, build1), 0)
	if got := e.kcp.approvals["o1/team"][widgets]; got != [2]string{build1, "owner"} {
		t.Fatalf("the binding records %v", got)
	}
	member = uiOf(t, e, "dev", "o1:team", widgets)
	wantAccess(t, "a member, after approval", member, extensionsv1alpha1.AddonUIAccessAllowed)
	obj, _ := e.mgr.addonBindings().Get(as("dev", "o1:team"), widgets, nil)
	if spec := obj.(*extensionsv1alpha1.AddonBinding).Spec.UI; spec == nil || spec.ApprovedDigest != build1 || spec.ApprovedBy != "owner" {
		t.Fatalf("the approval is served as %+v", spec)
	}

	// A new build.
	ui.scripts["o1/"+widgets] = "build 2"
	member = uiOf(t, e, "dev", "o1:team", widgets)
	wantAccess(t, "a member, after a new build", member, extensionsv1alpha1.AddonUIAccessApprovalRequired)
	if !strings.Contains(member.Message, "changed") {
		t.Fatalf("the member is not told the add-on changed: %q", member.Message)
	}
	wantAccess(t, "the author, after a new build", uiOf(t, e, "lead", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessAllowed)

	// Withdrawn.
	wantCode(t, approve(e, "owner", widgets, portal.ScriptDigest([]byte("build 2"))), 0)
	wantCode(t, approve(e, "owner", widgets, ""), 0)
	wantAccess(t, "a member, approval withdrawn", uiOf(t, e, "dev", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessApprovalRequired)
}

// A development add-on runs for its authors alone and cannot be approved.
func TestAddonUIDevelopment(t *testing.T) {
	e, _, widgets := uiEnv(t)
	e.kcp.development["o1/"+widgets] = true
	build1 := portal.ScriptDigest([]byte("build 1"))

	author := uiOf(t, e, "lead", "o1:team", widgets)
	wantAccess(t, "the author", author, extensionsv1alpha1.AddonUIAccessAllowed)
	if !author.Development || author.CanApprove {
		t.Fatalf("the author's status.ui is %+v", author)
	}
	wantAccess(t, "a member", uiOf(t, e, "dev", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessAuthorsOnly)
	wantAccess(t, "the organization's admin", uiOf(t, e, "owner", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessAuthorsOnly)
	wantCode(t, approve(e, "owner", widgets, build1), http.StatusBadRequest)
	// An approval made before it became one opens nothing.
	e.kcp.approvals["o1/team"] = map[string][2]string{widgets: {build1, "owner"}}
	wantAccess(t, "a member, approved earlier", uiOf(t, e, "dev", "o1:team", widgets), extensionsv1alpha1.AddonUIAccessAuthorsOnly)
}

// When a development add-on's bundle cannot be read (e.g. while restarting),
// the message explains that it may be rebuilding instead of blaming a stopped server.
func TestAddonUIDevelopmentUnavailableMessage(t *testing.T) {
	e, ui, widgets := uiEnv(t)
	e.kcp.development["o1/"+widgets] = true
	delete(ui.scripts, "o1/"+widgets)

	devStatus := uiOf(t, e, "lead", "o1:team", widgets)
	wantAccess(t, "development add-on unavailable (author)", devStatus, extensionsv1alpha1.AddonUIAccessUnavailable)
	if !devStatus.Development {
		t.Fatalf("expected Development=true, got %+v", devStatus)
	}
	if !strings.Contains(devStatus.Message, "development") || !strings.Contains(devStatus.Message, "rebuilding") {
		t.Fatalf("expected dev rebuilding message, got %q", devStatus.Message)
	}

	// Non-authors see AuthorsOnly even when the development add-on's bundle is unavailable.
	memberStatus := uiOf(t, e, "dev", "o1:team", widgets)
	wantAccess(t, "development add-on unavailable (member)", memberStatus, extensionsv1alpha1.AddonUIAccessAuthorsOnly)

	// Non-development add-ons keep the standard unavailable message.
	e.kcp.development["o1/"+widgets] = false
	prodStatus := uiOf(t, e, "lead", "o1:team", widgets)
	wantAccess(t, "non-development add-on unavailable", prodStatus, extensionsv1alpha1.AddonUIAccessUnavailable)
	if !strings.Contains(prodStatus.Message, "Is the add-on running?") {
		t.Fatalf("expected standard unavailable message, got %q", prodStatus.Message)
	}
}

// Another organization's people get nothing of the add-on, and a core
// add-on has no access to decide.
func TestAddonUIScope(t *testing.T) {
	e, _, widgets := uiEnv(t)
	_, err := e.mgr.addonBindings().Get(as("stranger", "o1:team"), widgets, nil)
	wantCode(t, err, http.StatusForbidden)
	wantCode(t, approve(e, "stranger", widgets, portal.ScriptDigest([]byte("build 1"))), http.StatusForbidden)

	e.kcp.coreAddon("edges")
	e.kcp.publish("", "edges", "edges")
	e.kcp.addons["/edges"].Spec.UI = &extensionsv1alpha1.AddonUI{Group: "edges.railgrid.ai", Version: "v1alpha1"}
	if _, err := e.mgr.addonBindings().Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: "edges"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := uiOf(t, e, "dev", "o1:team", "edges"); got != nil {
		t.Fatalf("a core add-on's status.ui is %+v", got)
	}
	wantCode(t, approve(e, "owner", "edges", portal.ScriptDigest([]byte("x"))), http.StatusBadRequest)
}
