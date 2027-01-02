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

package release

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// hub is the caller-side kcp of the add-on tests: the AddonRequests of the
// workspace, and kcp's answer to whether the caller may create one.
type hub struct {
	client *dynamicfake.FakeDynamicClient
	admin  bool
	// as is who each client was asked for.
	as []string
}

func newHub(admin bool) *hub {
	h := &hub{admin: admin, client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{addonrequests.GVR: "AddonRequestList"})}
	h.client.PrependReactor("create", "selfsubjectaccessreviews", func(action clienttesting.Action) (bool, runtime.Object, error) {
		review := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(review.Object, h.admin, "status", "allowed")
		return true, review, nil
	})
	return h
}

func (h *hub) options() Options {
	return Options{Callers: func(_ string, caller user.Info) (dynamic.Interface, error) {
		h.as = append(h.as, caller.GetName())
		return h.client, nil
	}}
}

func (h *hub) requests(t *testing.T) []extensionsv1alpha1.AddonRequest {
	t.Helper()
	list, err := h.client.Resource(addonrequests.GVR).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []extensionsv1alpha1.AddonRequest
	for i := range list.Items {
		ar, err := addonrequests.Decode(&list.Items[i])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, *ar)
	}
	return out
}

// addonProject is a project of the addon-database Template, its build
// published for both commits.
func addonProject() *appsv1alpha1.Project {
	p := project("acme")
	p.Spec.Template.Name = "addon-database"
	return p
}

func addonTemplate() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"schema": map[string]any{"type": "object", "properties": map[string]any{
			"name":                         map[string]any{"type": "string"},
			"image":                        map[string]any{"type": "string"},
			templateinfo.AddonServingInput: map[string]any{"type": "string", "description": "Computed by the platform — do NOT set."},
			bindings.SecretFilesField:      map[string]any{"type": "object", "properties": map[string]any{"kubeconfig": map[string]any{"type": "string"}}},
			templateinfo.DatabaseInput:     map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "string", "enum": []any{"small", "medium", "large"}, "default": "small"}}},
			"railgridMode":                 map[string]any{"type": "string"},
			"railgridRedeployRevision":     map[string]any{"type": "string"},
			"expose":                       map[string]any{"type": "object", "properties": map[string]any{"hostnamePrefix": map[string]any{"type": "string"}}},
		}},
		"development": map[string]any{"components": map[string]any{
			"addon": map[string]any{"workspacePath": ".", "imageInput": "image"},
		}},
	}}}
	obj.SetGroupVersionKind(templateGVK)
	obj.SetName("addon-database")
	obj.SetAnnotations(map[string]string{templateinfo.ImmutableInputsAnnotation: "database.size"})
	return obj
}

func addonObjects(p *appsv1alpha1.Project, extra ...client.Object) []client.Object {
	now := time.Now()
	return append([]client.Object{
		p, addonTemplate(), connection(),
		commit("c-old", shaOld, "Succeeded", now.Add(-2*time.Hour)),
		commit("c-new", shaNew, "Succeeded", now.Add(-time.Hour)),
		pkg("addon", shaNew, shaOld),
	}, extra...)
}

// release is the release of sha, as releases offers it.
func (e *env) release(sha string) PromoteRequest {
	e.t.Helper()
	var releases ReleasesResponse
	e.result("release-list", nil, &releases)
	for _, r := range releases.Items {
		if r.CommitSHA == sha {
			commit, id := r.CommitSHA, r.ReleaseID
			return PromoteRequest{CommitSHA: &commit, ReleaseID: &id}
		}
	}
	e.t.Fatalf("no release of %s", sha)
	return PromoteRequest{}
}

func (e *env) stored() *appsv1alpha1.Project {
	e.t.Helper()
	p := &appsv1alpha1.Project{}
	if err := e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// Someone who may not ask for an add-on here may not promote an add-on
// project: refused before anything is written, and said why.
func TestPromoteAddonRefusesANonAdmin(t *testing.T) {
	h := newHub(false)
	e := newEnv(t, h.options(), addonObjects(addonProject())...)
	status, envelope := e.do(http.MethodPost, "promote", e.release(shaNew))
	if status != http.StatusForbidden || !strings.Contains(envelope.Error.Message, "only an admin of this workspace may promote an add-on project") {
		t.Fatalf("answered %d %+v", status, envelope.Error)
	}
	if got := h.requests(t); len(got) != 0 {
		t.Errorf("asked for %d add-ons", len(got))
	}
	if p := e.stored(); productionBinding(p) != nil || p.Status.ProductionAddon != nil {
		t.Errorf("a refused promotion wrote the project: %+v", p.Status.ProductionAddon)
	}
	if e.mints.Load() != 0 {
		t.Errorf("minted %d pull credentials for a refused promotion", e.mints.Load())
	}

	// The promotion view says so, and does not offer the promotion.
	var view PromotionResponse
	e.result("promotion", nil, &view)
	if view.Addon == nil || view.Addon.MayPromote || !strings.Contains(view.Addon.Refusal, "only an admin") {
		t.Errorf("promotion view %+v", view.Addon)
	}
}

// The first promotion asks for the production add-on as the person, records
// it, and writes the production binding on the built digest with the pull
// credential and without a kubeconfig, which is the reconciler's to set; a
// later one reuses the request and rolls the same Instance.
func TestPromoteAddon(t *testing.T) {
	h := newHub(true)
	e := newEnv(t, h.options(), addonObjects(addonProject())...)

	req := e.release(shaOld)
	req.Values = map[string]any{"database": map[string]any{"size": "medium"}, "secretFiles": map[string]any{"kubeconfig": "someone-elses"}}
	var got PromoteResponse
	e.result("promote", req, &got)
	if got.Instance != "shop-prod" || got.Addon == nil || got.Addon.Request != "shop-prod" || got.Addon.DisplayName != "Shop" {
		t.Fatalf("promoted %+v (addon %+v)", got, got.Addon)
	}
	requests := h.requests(t)
	if len(requests) != 1 {
		t.Fatalf("%d requests", len(requests))
	}
	ar := requests[0]
	if ar.Name != "shop-prod" || ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "alice" || ar.Spec.Bind ||
		len(ar.OwnerReferences) != 0 || ar.Labels[bindings.ProjectLabel] != "shop" || addonrequests.Stage(&ar) != addonrequests.StageProduction {
		t.Fatalf("the production request %+v", ar)
	}
	for _, who := range h.as {
		if who != "alice" {
			t.Errorf("acted as %q, not the promoter", who)
		}
	}

	p := e.stored()
	if p.Status.ProductionAddon == nil || p.Status.ProductionAddon.Request != "shop-prod" || p.Status.ProductionAddon.Author != "alice" {
		t.Fatalf("recorded %+v", p.Status.ProductionAddon)
	}
	binding := productionBinding(p)
	values := bindingValues(binding)
	if values["image"] != "ghcr.io/acme/shop/addon@sha256:addonb" || values["railgridMode"] != "production" {
		t.Errorf("production values %v, want the old commit's digest in production", values)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(values, "secretFiles", "kubeconfig"); found {
		t.Errorf("the caller set the kubeconfig: %v", values["secretFiles"])
	}
	if size, _, _ := unstructured.NestedString(values, "database", "size"); size != "medium" {
		t.Errorf("database size %q", size)
	}
	if binding.ImagePullSecretRef == nil || binding.ImagePullSecretRef.Name != "shop-prod-pull-credential" {
		t.Errorf("pull credential %+v", binding.ImagePullSecretRef)
	}

	// A new commit rolls the same Instance with the same request; the
	// database's size stays, and changing it is refused.
	req = e.release(shaNew)
	e.result("promote", req, &got)
	if len(h.requests(t)) != 1 {
		t.Errorf("a second promotion asked again: %d requests", len(h.requests(t)))
	}
	values = bindingValues(productionBinding(e.stored()))
	if values["image"] != "ghcr.io/acme/shop/addon@sha256:addona" {
		t.Errorf("the second promotion runs %v", values["image"])
	}
	if size, _, _ := unstructured.NestedString(values, "database", "size"); size != "medium" {
		t.Errorf("database size after a roll %q", size)
	}
	req.Values = map[string]any{"database": map[string]any{"size": "large"}}
	status, envelope := e.do(http.MethodPost, "promote", req)
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, `"database.size" is locked`) {
		t.Errorf("resizing the database answered %d %+v", status, envelope.Error)
	}
}

// Promoting an add-on's older release is refused until the person accepts
// what a rollback does, and then goes ahead.
func TestPromoteAddonRollback(t *testing.T) {
	h := newHub(true)
	e := newEnv(t, h.options(), addonObjects(addonProject())...)
	var got PromoteResponse
	e.result("promote", e.release(shaNew), &got)

	var releases ReleasesResponse
	e.result("release-list", nil, &releases)
	if !releases.Items[0].Live || releases.Items[0].OlderThanLive || !releases.Items[1].OlderThanLive {
		t.Fatalf("releases %+v", releases.Items)
	}

	req := e.release(shaOld)
	status, envelope := e.do(http.MethodPost, "promote", req)
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "older than the one in production") ||
		!strings.Contains(envelope.Error.Message, "no down-migration") {
		t.Fatalf("a rollback answered %d %+v", status, envelope.Error)
	}
	req.AcknowledgeRollback = true
	e.result("promote", req, &got)
	if got.CommitSHA != shaOld {
		t.Errorf("rolled back to %s", got.CommitSHA)
	}
}

// A request the hub refused stops the promotion with the hub's reason.
func TestPromoteAddonRefusedByTheHub(t *testing.T) {
	h := newHub(true)
	failed, err := addonrequests.New("shop-prod", "Shop", "alice", addonrequests.StageProduction, false, addonProject())
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(failed.Object, extensionsv1alpha1.AddonRequestPhaseFailed, "status", "phase")
	_ = unstructured.SetNestedField(failed.Object, "The organization has reached its add-on limit.", "status", "message")
	if _, err := h.client.Resource(addonrequests.GVR).Create(context.Background(), failed, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, h.options(), addonObjects(addonProject())...)
	status, envelope := e.do(http.MethodPost, "promote", e.release(shaNew))
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "add-on limit") {
		t.Fatalf("answered %d %+v", status, envelope.Error)
	}
	if productionBinding(e.stored()) != nil {
		t.Error("a refused add-on got a production binding")
	}
}

// The promotion view of an add-on project says where the promotion is, step
// by step, from the project's status.
func TestAddonPromotionView(t *testing.T) {
	p := addonProject()
	p.Status.ProductionAddon = &appsv1alpha1.ProjectProductionAddonStatus{
		Request: "shop-prod", Addon: "addon-1", Phase: "Provisioning",
		Conditions: []metav1.Condition{
			{Type: appsv1alpha1.ProductionAddonRequested, Status: metav1.ConditionTrue, Reason: "Requested", Message: "requested"},
			{Type: appsv1alpha1.ProductionAddonKubeconfigReady, Status: metav1.ConditionFalse, Reason: "WaitingForHub", Message: "writing"},
		},
	}
	view := addonPromotionView(p, templateinfo.Info{DatabaseSizes: []string{"small"}})
	if len(view.Steps) != 3 || view.Steps[0].State != "done" || view.Steps[1].State != "waiting" || view.Steps[1].Message != "writing" || view.Steps[2].State != "pending" {
		t.Errorf("steps %+v", view.Steps)
	}
	if view.BindingNote == "" || view.PagesNote == "" || view.RollbackNote == "" || len(view.DatabaseSizes) != 1 {
		t.Errorf("view %+v", view)
	}
}
