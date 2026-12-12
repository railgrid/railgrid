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

package addonflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

const (
	cluster = "teamcluster"
	person  = "railgrid:alice"
)

type env struct {
	t      *testing.T
	client *dynamicfake.FakeDynamicClient
	tools  map[string]tools.Tool
	// as is who each client was asked for.
	as []string
}

func newEnv(t *testing.T) *env {
	return newEnvWith(t, nil, "")
}

// newEnvWith is an env whose turn is of project, read with projects. The hub
// names an add-on as soon as it is asked for.
func newEnvWith(t *testing.T, projects client.Client, project string) *env {
	scheme := runtime.NewScheme()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		addonRequestsGVR: "AddonRequestList",
	})
	client.PrependReactor("create", "addonrequests", func(action clienttesting.Action) (bool, runtime.Object, error) {
		obj := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(obj.Object, "addon-"+obj.GetName(), "status", "addon")
		return false, nil, nil
	})
	e := &env{t: t, client: client}
	s := New(func(c string, caller user.Info) (dynamic.Interface, error) {
		if c != cluster {
			t.Errorf("a client for cluster %q", c)
		}
		e.as = append(e.as, caller.GetName())
		return client, nil
	})
	tt := &turnTools{s: s, cluster: cluster, person: &user.DefaultInfo{Name: person}, project: project, projects: projects}
	e.tools = map[string]tools.Tool{}
	for _, tool := range []tools.Tool{tt.list(), tt.request(), tt.bind()} {
		if err := tool.Validate(); err != nil {
			t.Fatal(err)
		}
		e.tools[tool.Name] = tool
	}
	return e
}

func (e *env) call(name string, args any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.tools[name].Exec(context.Background(), raw)
}

func (e *env) request(name string) *extensionsv1alpha1.AddonRequest {
	obj, err := e.client.Resource(addonRequestsGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	var ar extensionsv1alpha1.AddonRequest
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ar); err != nil {
		e.t.Fatal(err)
	}
	return &ar
}

// Every effect waits for the person, whatever the session's mode.
func TestEffectsAlwaysAsk(t *testing.T) {
	e := newEnv(t)
	for name, tool := range e.tools {
		if tool.Effect == assistant.ToolRead {
			continue
		}
		if tool.Approval != tools.ApprovalAlways {
			t.Errorf("%s does not always ask", name)
		}
	}
	if e.tools[ToolList].Effect != assistant.ToolRead {
		t.Errorf("%s is not a read", ToolList)
	}
}

// There is one way to production, and it is promoting the project: no tool
// runs an image or asks for the production add-on, and the instructions say
// to promote.
func TestNoSecondWayToProduction(t *testing.T) {
	e := newEnv(t)
	if len(e.tools) != 3 {
		t.Errorf("tools %v", e.tools)
	}
	for name := range e.tools {
		if strings.Contains(name, "deploy") {
			t.Errorf("a deploy tool: %s", name)
		}
	}
	if schema := string(e.tools[ToolRequest].Schema); strings.Contains(schema, "displayName") || strings.Contains(schema, "development") {
		t.Errorf("%s takes arguments for another add-on: %s", ToolRequest, schema)
	}
	if !strings.Contains(instructions, "promoting the project") || strings.Contains(instructions, "deploy_addon") {
		t.Errorf("the instructions do not send shipping to promotion: %s", instructions)
	}
}

// projectOf is a workspace with project p, of the Template template, in its
// catalog.
func projectOf(t *testing.T, p *appsv1alpha1.Project, template *unstructured.Unstructured) client.Client {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(template.GroupVersionKind(), meta.RESTScopeRoot)
	mapper.Add(appsv1alpha1.SchemeGroupVersion.WithKind("Project"), meta.RESTScopeRoot)
	return fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(p, template).Build()
}

// addonTemplateObject is an add-on Template as the catalog has it: known by
// the serving-certificate input, a database flavour by its database input.
func addonTemplateObject(name string, database bool) *unstructured.Unstructured {
	properties := map[string]any{templateinfo.AddonServingInput: map[string]any{"type": "string"}}
	if database {
		properties[templateinfo.DatabaseInput] = map[string]any{"type": "object", "properties": map[string]any{
			"size": map[string]any{"type": "string", "enum": []any{"small", "medium", "large"}},
		}}
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"schema": map[string]any{"properties": properties}}}}
	obj.SetAPIVersion(templateinfo.InstanceAPIVersion)
	obj.SetKind("Template")
	obj.SetName(name)
	return obj
}

// addonProject is a project of an add-on Template with a development
// sandbox.
func addonProject(name, template string) *appsv1alpha1.Project {
	raw, _ := json.Marshal(map[string]any{"name": name + "-dev", "railgridMode": "development"})
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Notes",
			Template:    &appsv1alpha1.ProjectTemplateSpec{Name: template},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.DevelopmentEnvironment,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name: bindings.DevelopmentBinding, Provider: bindings.DevelopmentProvider,
					Kind: appsv1alpha1.ProjectBindingKindProviderResource, Values: runtime.RawExtension{Raw: raw},
				}},
			}},
		},
	}
}

// request_addon asks, as the person, for the project's development add-on
// (whatever the add-on Template is called) and hands its kubeconfig to the
// sandbox; list reports it, and nothing of the database's credentials.
func TestRequestAsksForTheDevelopmentAddon(t *testing.T) {
	projects := projectOf(t, addonProject("notes", "team-notes-flavour"), addonTemplateObject("team-notes-flavour", true))
	e := newEnvWith(t, projects, "notes")
	if _, err := e.call(ToolRequest, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	ar := e.request("notes-dev")
	if ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != person || addonrequests.Stage(ar) != addonrequests.StageDevelopment ||
		len(ar.OwnerReferences) != 1 || ar.OwnerReferences[0].UID != "uid-notes" {
		t.Fatalf("the development request %+v", ar)
	}
	var p appsv1alpha1.Project
	if err := projects.Get(context.Background(), client.ObjectKey{Name: "notes"}, &p); err != nil {
		t.Fatal(err)
	}
	if got := bindings.DevelopmentSecretFile(&p, addonrequests.KubeconfigSlot); got != extensionsv1alpha1.ServerKubeconfigSecretName("addon-notes-dev") {
		t.Errorf("the sandbox's kubeconfig %q", got)
	}
	out, err := e.call(ToolList, nil)
	if err != nil || !strings.Contains(out, `"development":{"request":"notes-dev"`) {
		t.Fatalf("list: %v %s", err, out)
	}
	for _, secret := range []string{"password", "uri", "db-credentials"} {
		if strings.Contains(out, secret) {
			t.Errorf("list shows %q: %s", secret, out)
		}
	}
	for _, who := range e.as {
		if who != person {
			t.Errorf("acted as %q, not the session's person", who)
		}
	}

	// If the development request fails, calling request_addon again replaces it instead of returning stale Failed state.
	obj, err := e.client.Resource(addonRequestsGVR).Get(context.Background(), "notes-dev", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	obj.SetUID("uid-failed-notes-dev")
	_ = unstructured.SetNestedField(obj.Object, extensionsv1alpha1.AddonRequestPhaseFailed, "status", "phase")
	_ = unstructured.SetNestedField(obj.Object, "failed once", "status", "message")
	if _, err := e.client.Resource(addonRequestsGVR).Update(context.Background(), obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(ToolRequest, map[string]any{}); err != nil {
		t.Fatalf("retry Failed development request via %s: %v", ToolRequest, err)
	}
	if retried := e.request("notes-dev"); retried.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed || retried.UID == "uid-failed-notes-dev" {
		t.Fatalf("expected replacement non-Failed AddonRequest, got %+v", retried)
	}
}

// A project of another Template has no add-on to ask for.
func TestRequestWithoutAnAddonProject(t *testing.T) {
	web := addonTemplateObject("web", false)
	unstructured.RemoveNestedField(web.Object, "spec", "schema", "properties", templateinfo.AddonServingInput)
	e := newEnvWith(t, projectOf(t, addonProject("shop", "web"), web), "shop")
	if out, _ := e.call(ToolList, nil); strings.Contains(out, `"development"`) {
		t.Errorf("a project of another Template reports a development add-on: %s", out)
	}
	if _, err := e.call(ToolRequest, map[string]any{}); err == nil || !strings.Contains(err.Error(), "add-on Template") {
		t.Errorf("asking for a development add-on of another Template's project: %v", err)
	}
}

// What kcp refuses the person is said so.
func TestRefusalIsThePersons(t *testing.T) {
	projects := projectOf(t, addonProject("notes", "addon"), addonTemplateObject("addon", false))
	e := newEnvWith(t, projects, "notes")
	e.client.PrependReactor("create", "addonrequests", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(addonRequestsGVR.GroupResource(), "", nil)
	})
	_, err := e.call(ToolRequest, map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "only an admin of this workspace") {
		t.Fatalf("a refused request: %v", err)
	}
	var p appsv1alpha1.Project
	if err := projects.Get(context.Background(), client.ObjectKey{Name: "notes"}, &p); err != nil {
		t.Fatal(err)
	}
	if got := p.Annotations[addonrequests.DevelopmentAnnotation]; got != "" {
		t.Fatalf("refused request mutated DevelopmentAnnotation: %q", got)
	}
}

type conflictTemplateSwapClient struct {
	client.Client
	swapped bool
}

func (c *conflictTemplateSwapClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if !c.swapped {
		c.swapped = true
		var stored appsv1alpha1.Project
		if err := c.Client.Get(ctx, client.ObjectKey{Name: obj.GetName()}, &stored); err != nil {
			return err
		}
		stored.Spec.Template.Name = "web"
		if err := c.Client.Update(ctx, &stored); err != nil {
			return err
		}
		return apierrors.NewConflict(appsv1alpha1.SchemeGroupVersion.WithResource("projects").GroupResource(), obj.GetName(), apierrors.NewBadRequest("template changed"))
	}
	return c.Client.Update(ctx, obj, opts...)
}

func TestRequestAbortsOnConcurrentTemplateChangeConflict(t *testing.T) {
	baseProjects := projectOf(t, addonProject("notes", "addon"), addonTemplateObject("addon", false))
	projects := &conflictTemplateSwapClient{Client: baseProjects}
	e := newEnvWith(t, projects, "notes")
	_, err := e.call(ToolRequest, map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "changed while recording development add-on") {
		t.Fatalf("expected conflict abort on template switch, got: %v", err)
	}
	var stored appsv1alpha1.Project
	if err := baseProjects.Get(context.Background(), client.ObjectKey{Name: "notes"}, &stored); err != nil {
		t.Fatal(err)
	}
	if secret := bindings.DevelopmentSecretFile(&stored, addonrequests.KubeconfigSlot); secret != "" {
		t.Fatalf("wrote kubeconfig secret %q after template changed", secret)
	}
}

// bind_addon switches which of the project's add-ons the workspace binds,
// and refuses the second while the first is bound.
func TestBindSwitches(t *testing.T) {
	e := newEnvWith(t, nil, "notes")
	ctx := context.Background()
	for _, ar := range []struct {
		name, stage string
		bind        bool
	}{{"notes-dev", addonrequests.StageDevelopment, true}, {"notes-prod", addonrequests.StageProduction, false}} {
		obj, err := addonrequests.New(ar.name, ar.name, person, ar.stage, ar.bind, addonProject("notes", "addon"))
		if err != nil {
			t.Fatal(err)
		}
		obj.SetOwnerReferences(nil)
		if _, err := e.client.Resource(addonRequestsGVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.call(ToolBind, map[string]any{"request": "notes-prod"}); err == nil || !strings.Contains(err.Error(), "notes-dev") {
		t.Fatalf("binding production beside development: %v", err)
	}
	if _, err := e.call(ToolBind, map[string]any{"request": "notes-dev", "bind": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(ToolBind, map[string]any{"request": "notes-prod"}); err != nil {
		t.Fatal(err)
	}
	if !e.request("notes-prod").Spec.Bind || e.request("notes-dev").Spec.Bind {
		t.Error("bind did not switch")
	}
}
