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

package addonrequests

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

func project(name string) *appsv1alpha1.Project {
	values, _ := json.Marshal(map[string]any{"name": name + "-dev", "railgridMode": "development"})
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Widgets",
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.DevelopmentEnvironment,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name: bindings.DevelopmentBinding, Provider: bindings.DevelopmentProvider,
					Kind:   appsv1alpha1.ProjectBindingKindProviderResource,
					Values: runtime.RawExtension{Raw: values},
				}},
			}},
		},
	}
}

func fakeClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{GVR: "AddonRequestList"}, objects...)
}

func request(t *testing.T, name, stage, project string, bind bool, addon string) *unstructured.Unstructured {
	t.Helper()
	obj, err := New(name, name, "alice", stage, bind, nil)
	if err != nil {
		t.Fatal(err)
	}
	labels := obj.GetLabels()
	labels[bindings.ProjectLabel] = project
	obj.SetLabels(labels)
	if addon != "" {
		_ = unstructured.SetNestedField(obj.Object, addon, "status", "addon")
	}
	return obj
}

// A project's development add-on request is named after the project, within
// a name's length, and marked as the development one in the catalog.
func TestDevelopmentNames(t *testing.T) {
	if got := DevelopmentName("widgets"); got != "widgets-dev" {
		t.Errorf("DevelopmentName = %q", got)
	}
	long := strings.Repeat("a", 62) + "-b"
	if got := DevelopmentName(long); len(got) > 63 || !strings.HasSuffix(got, "-dev") || strings.Contains(got, "--") {
		t.Errorf("DevelopmentName(long) = %q", got)
	}
	if got := DevelopmentDisplayName(project("widgets")); got != "Widgets (dev)" {
		t.Errorf("DevelopmentDisplayName = %q", got)
	}
}

// The development request is the person's, owned by the project (deleting
// the project deletes it); the production one outlives the project.
func TestNew(t *testing.T) {
	p := project("widgets")
	dev, err := New("widgets-dev", "Widgets (dev)", "alice", StageDevelopment, true, p)
	if err != nil {
		t.Fatal(err)
	}
	ar, _ := Decode(dev)
	if ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "alice" || !ar.Spec.Bind ||
		ar.Labels[bindings.ProjectLabel] != "widgets" || Stage(ar) != StageDevelopment {
		t.Fatalf("development request = %+v", ar)
	}
	if len(ar.OwnerReferences) != 1 || ar.OwnerReferences[0].UID != p.UID {
		t.Fatalf("development request owners = %v, want the project", ar.OwnerReferences)
	}
	prod, _ := New("widgets", "Widgets", "alice", StageProduction, false, p)
	if ar, _ := Decode(prod); len(ar.OwnerReferences) != 0 || Stage(ar) != StageProduction {
		t.Fatalf("production request = %+v", ar)
	}
}

// One workspace binds one export of a group: the request of the other stage
// that asks to be bound is the conflict; one of the same stage, an unbound
// one, or another project's is not.
func TestBindConflict(t *testing.T) {
	c := fakeClient(
		request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-1"),
		request(t, "widgets", StageProduction, "widgets", false, "addon-2"),
		request(t, "gadgets", StageProduction, "gadgets", true, "addon-3"),
	)
	ctx := context.Background()
	conflict, err := BindConflict(ctx, c, "widgets", StageProduction, "widgets")
	if err != nil || conflict == nil || conflict.Name != "widgets-dev" {
		t.Fatalf("production beside a bound development add-on: %v, %v", conflict, err)
	}
	if conflict, err := BindConflict(ctx, c, "widgets", StageDevelopment, "widgets-dev"); err != nil || conflict != nil {
		t.Fatalf("development beside an unbound production add-on: %v, %v", conflict, err)
	}
}

// A request made before is found, not made again, and the Secret its
// kubeconfig goes to is known from the add-on's name.
func TestEnsureDevelopmentFindsTheRequest(t *testing.T) {
	c := fakeClient(request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-1"))
	ar, err := EnsureDevelopment(context.Background(), c, "alice", project("widgets"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := KubeconfigSecret(ar); got != extensionsv1alpha1.ServerKubeconfigSecretName("addon-1") {
		t.Fatalf("KubeconfigSecret = %q", got)
	}
}

// A request is made when there is none, bound here unless the project's
// production add-on is bound here already.
func TestEnsureDevelopmentCreates(t *testing.T) {
	c := fakeClient(request(t, "widgets", StageProduction, "widgets", true, "addon-2"))
	ar, err := EnsureDevelopment(context.Background(), c, "alice", project("widgets"), 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if ar.Name != "widgets-dev" || ar.Spec.Bind || ar.Spec.DisplayName != "Widgets (dev)" {
		t.Fatalf("created %+v, want an unbound development request", ar)
	}
	if KubeconfigSecret(ar) != "" {
		t.Fatal("a request the hub has not named has a kubeconfig Secret")
	}
}

// Record hands the sandbox the kubeconfig of a named add-on and clears the
// problem; anything short of that names no Secret and says why.
func TestRecord(t *testing.T) {
	p := project("widgets")
	refused := &extensionsv1alpha1.AddonRequest{}
	if changed, err := Record(p, refused, errors.Join(ErrRefused, errors.New("forbidden"))); err != nil || !changed {
		t.Fatalf("Record(refused) = %v, %v", changed, err)
	}
	if problem := p.Annotations[DevelopmentAnnotation]; !strings.Contains(problem, "project card") {
		t.Fatalf("problem = %q, want guidance to retry from the project card", problem)
	}
	if bindings.DevelopmentSecretFile(p, KubeconfigSlot) != "" {
		t.Fatal("a refused request named a Secret")
	}
	named := &extensionsv1alpha1.AddonRequest{ObjectMeta: metav1.ObjectMeta{Name: "widgets-dev"}}
	named.Status.Addon = "addon-1"
	if changed, err := Record(p, named, nil); err != nil || !changed {
		t.Fatalf("Record(named) = %v, %v", changed, err)
	}
	if got := bindings.DevelopmentSecretFile(p, KubeconfigSlot); got != extensionsv1alpha1.ServerKubeconfigSecretName("addon-1") {
		t.Fatalf("sandbox kubeconfig = %q", got)
	}
	if _, ok := p.Annotations[DevelopmentAnnotation]; ok {
		t.Fatal("the problem stayed after the kubeconfig was handed over")
	}
	if changed, _ := Record(p, named, nil); changed {
		t.Fatal("recording the same request again changed the project")
	}
}

func TestRetryDevelopmentReplacesFailedRequest(t *testing.T) {
	failed := request(t, "widgets-dev", StageDevelopment, "widgets", true, "")
	_ = unstructured.SetNestedField(failed.Object, extensionsv1alpha1.AddonRequestPhaseFailed, "status", "phase")
	_ = unstructured.SetNestedField(failed.Object, "the author has no account on the platform", "status", "message")
	c := fakeClient(failed)
	ar, err := RetryDevelopment(context.Background(), c, "railgrid:alice@example.com", project("widgets"), 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
		t.Fatalf("expected failed AddonRequest to be replaced, got %+v", ar.Status)
	}
	if ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "railgrid:alice@example.com" {
		t.Fatalf("author = %q, want railgrid:alice@example.com", ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation])
	}
}

func TestRetryDevelopmentPreconditionsAndTerminatingRejection(t *testing.T) {
	// 1. Delete carries the failed request's UID precondition, and poll exits immediately if replaced by a new UID.
	failed := request(t, "widgets-dev", StageDevelopment, "widgets", true, "")
	failed.SetUID("old-uid-1")
	_ = unstructured.SetNestedField(failed.Object, extensionsv1alpha1.AddonRequestPhaseFailed, "status", "phase")
	c := fakeClient(failed)
	var sawDeleteUID string
	c.PrependReactor("delete", "addonrequests", func(action clienttesting.Action) (bool, runtime.Object, error) {
		da := action.(clienttesting.DeleteAction)
		if da.GetDeleteOptions().Preconditions != nil && da.GetDeleteOptions().Preconditions.UID != nil {
			sawDeleteUID = string(*da.GetDeleteOptions().Preconditions.UID)
		}
		// Simulate immediate recreation by a concurrent actor.
		fresh := request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-new")
		fresh.SetUID("new-uid-2")
		_ = c.Tracker().Update(GVR, fresh, "")
		return true, nil, nil
	})
	ar, err := RetryDevelopment(context.Background(), c, "railgrid:alice@example.com", project("widgets"), 10*time.Millisecond)
	if err != nil || sawDeleteUID != "old-uid-1" || ar.UID != "new-uid-2" {
		t.Fatalf("RetryDevelopment replacement = ar:%+v err:%v sawDeleteUID:%q", ar, err, sawDeleteUID)
	}

	// 2. EnsureDevelopment handles AlreadyExists races by re-fetching the existing request.
	cRace := fakeClient()
	raceObj := request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-race")
	cRace.PrependReactor("create", "addonrequests", func(action clienttesting.Action) (bool, runtime.Object, error) {
		_ = cRace.Tracker().Add(raceObj)
		return true, nil, apierrors.NewAlreadyExists(extensionsv1alpha1.Resource("addonrequests"), "widgets-dev")
	})
	gotRace, err := EnsureDevelopment(context.Background(), cRace, "railgrid:alice@example.com", project("widgets"), 10*time.Millisecond)
	if err != nil || gotRace.Status.Addon != "addon-race" {
		t.Fatalf("EnsureDevelopment AlreadyExists race = ar:%+v err:%v", gotRace, err)
	}

	// 3. Terminating non-Failed AddonRequest is rejected instead of bound.
	terminating := request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-dying")
	now := metav1.Now()
	terminating.SetDeletionTimestamp(&now)
	cTerm := fakeClient(terminating)
	if _, err := EnsureDevelopment(context.Background(), cTerm, "railgrid:alice@example.com", project("widgets"), 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Fatalf("expected terminating error from EnsureDevelopment, got %v", err)
	}
	if got := Problem(&extensionsv1alpha1.AddonRequest{ObjectMeta: metav1.ObjectMeta{Name: "widgets-dev", DeletionTimestamp: &now}}); !strings.Contains(got, "being deleted") {
		t.Fatalf("Problem(terminating) = %q", got)
	}
}

// A project's production add-on request is named after the project, within
// a name's length, and shown under the project's own name.
func TestProductionNames(t *testing.T) {
	if got := ProductionName("widgets"); got != "widgets-prod" {
		t.Errorf("ProductionName = %q", got)
	}
	long := strings.Repeat("a", 61) + "-b"
	if got := ProductionName(long); len(got) > 63 || !strings.HasSuffix(got, "-prod") || strings.Contains(got, "--") {
		t.Errorf("ProductionName(long) = %q", got)
	}
	if got := ProductionDisplayName(project("widgets")); got != "Widgets" {
		t.Errorf("ProductionDisplayName = %q", got)
	}
}

// The production request is made once, as the person, unbound and owned by
// nobody: a later promotion finds the one recorded, a request labelled for
// the project before promotions made them is adopted, and a request of the
// name that is not the project's production one is never taken.
func TestEnsureProduction(t *testing.T) {
	ctx := context.Background()
	p := project("widgets")
	c := fakeClient(request(t, "widgets-dev", StageDevelopment, "widgets", true, "addon-1"))
	ar, err := EnsureProduction(ctx, c, "alice", p, "")
	if err != nil {
		t.Fatal(err)
	}
	if ar.Name != "widgets-prod" || ar.Spec.DisplayName != "Widgets" || ar.Spec.Bind || len(ar.OwnerReferences) != 0 ||
		ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "alice" || !IsProductionOf(ar, "widgets") {
		t.Fatalf("created %+v", ar)
	}
	again, err := EnsureProduction(ctx, c, "bob", p, "widgets-prod")
	if err != nil || again.Name != "widgets-prod" || again.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != "alice" {
		t.Fatalf("a later promotion: %+v %v", again, err)
	}
	list, _ := c.Resource(GVR).List(ctx, metav1.ListOptions{})
	if len(list.Items) != 2 {
		t.Fatalf("%d requests, want the development one and one production one", len(list.Items))
	}

	adopted := fakeClient(request(t, "widgets-addon", StageProduction, "widgets", false, "addon-7"))
	if ar, err := EnsureProduction(ctx, adopted, "alice", p, ""); err != nil || ar.Name != "widgets-addon" {
		t.Fatalf("adopting the project's production request: %+v %v", ar, err)
	}

	foreign := fakeClient(request(t, "widgets-prod", StageProduction, "gadgets", false, ""))
	if _, err := EnsureProduction(ctx, foreign, "alice", p, ""); err == nil || !strings.Contains(err.Error(), "not this project's") {
		t.Fatalf("another project's request: %v", err)
	}
}

// Whether the person may ask for an add-on is kcp's answer for them.
func TestMayRequest(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		c := fakeClient()
		c.PrependReactor("create", "selfsubjectaccessreviews", func(action clienttesting.Action) (bool, runtime.Object, error) {
			review := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
			attrs, _, _ := unstructured.NestedStringMap(review.Object, "spec", "resourceAttributes")
			if attrs["group"] != GVR.Group || attrs["resource"] != "addonrequests" || attrs["verb"] != "create" {
				t.Errorf("asked about %v", attrs)
			}
			_ = unstructured.SetNestedField(review.Object, allowed, "status", "allowed")
			return true, review, nil
		})
		got, err := MayRequest(context.Background(), c)
		if err != nil || got != allowed {
			t.Errorf("MayRequest = %v, %v; want %v", got, err, allowed)
		}
	}
}
