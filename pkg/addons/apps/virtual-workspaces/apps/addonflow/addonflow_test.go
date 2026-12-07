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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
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
	scheme := runtime.NewScheme()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		addonRequestsGVR: "AddonRequestList",
		instancesGVR:     "InstanceList",
	})
	e := &env{t: t, client: client}
	s := New(func(c string, caller user.Info) (dynamic.Interface, error) {
		if c != cluster {
			t.Errorf("a client for cluster %q", c)
		}
		e.as = append(e.as, caller.GetName())
		return client, nil
	})
	tt := &turnTools{s: s, cluster: cluster, person: &user.DefaultInfo{Name: person}}
	e.tools = map[string]tools.Tool{}
	for _, tool := range []tools.Tool{tt.list(), tt.request(), tt.deploy(), tt.bind()} {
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

func TestRequestDeployBind(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	if _, err := e.call(ToolRequest, map[string]any{"displayName": "Greetings Bot!", "bind": true}); err != nil {
		t.Fatal(err)
	}
	ar := e.request("greetings-bot")
	if ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation] != person || ar.Spec.DisplayName != "Greetings Bot!" || !ar.Spec.Bind {
		t.Fatalf("the AddonRequest: %+v", ar)
	}

	// Not Ready: nothing is deployed.
	if _, err := e.call(ToolDeploy, map[string]any{"request": "greetings-bot", "image": "ghcr.io/acme/greetings/addon:sha-1"}); err == nil || !strings.Contains(err.Error(), "not Ready") {
		t.Fatalf("deploying before Ready: %v", err)
	}

	// The hub made it Ready.
	ar.Status = extensionsv1alpha1.AddonRequestStatus{Phase: extensionsv1alpha1.AddonRequestPhaseReady, Addon: "addon-1", KubeconfigSecret: "addon-1-server-kubeconfig"}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ar)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.Resource(addonRequestsGVR).Update(ctx, &unstructured.Unstructured{Object: obj}, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.call(ToolDeploy, map[string]any{"request": "greetings-bot", "image": "ghcr.io/acme/greetings/addon:sha-1"}); err != nil {
		t.Fatal(err)
	}
	inst, err := e.client.Resource(instancesGVR).Get(ctx, "greetings-bot", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	template, _, _ := unstructured.NestedString(inst.Object, "spec", "template")
	image, _, _ := unstructured.NestedString(inst.Object, "spec", "values", "image")
	secret, _, _ := unstructured.NestedString(inst.Object, "spec", "values", "secretFiles", "kubeconfig")
	if template != AddonTemplate || image != "ghcr.io/acme/greetings/addon:sha-1" || secret != "addon-1-server-kubeconfig" {
		t.Fatalf("the Instance: %v", inst.Object["spec"])
	}

	// A new image rolls the same Instance.
	if _, err := e.call(ToolDeploy, map[string]any{"request": "greetings-bot", "image": "ghcr.io/acme/greetings/addon:sha-2"}); err != nil {
		t.Fatal(err)
	}
	inst, _ = e.client.Resource(instancesGVR).Get(ctx, "greetings-bot", metav1.GetOptions{})
	if image, _, _ := unstructured.NestedString(inst.Object, "spec", "values", "image"); image != "ghcr.io/acme/greetings/addon:sha-2" {
		t.Fatalf("the image after a second deploy: %s", image)
	}

	if _, err := e.call(ToolBind, map[string]any{"request": "greetings-bot", "bind": false}); err != nil {
		t.Fatal(err)
	}
	if e.request("greetings-bot").Spec.Bind {
		t.Error("bind=false left it bound")
	}
	if _, err := e.call(ToolBind, map[string]any{"request": "greetings-bot"}); err != nil {
		t.Fatal(err)
	}
	if !e.request("greetings-bot").Spec.Bind {
		t.Error("bind did not bind")
	}

	out, err := e.call(ToolList, nil)
	if err != nil || !strings.Contains(out, `"addon":"addon-1"`) {
		t.Fatalf("list: %v %s", err, out)
	}
	for _, who := range e.as {
		if who != person {
			t.Errorf("acted as %q, not the session's person", who)
		}
	}
}

// What kcp refuses the person is said so.
func TestRefusalIsThePersons(t *testing.T) {
	e := newEnv(t)
	e.client.PrependReactor("create", "addonrequests", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(addonRequestsGVR.GroupResource(), "", nil)
	})
	_, err := e.call(ToolRequest, map[string]any{"displayName": "Greetings"})
	if err == nil || !strings.Contains(err.Error(), "only an admin of this workspace") {
		t.Fatalf("a refused request: %v", err)
	}
}

func TestDeployRefusesAnotherTemplatesInstance(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ar := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": extensionsv1alpha1.SchemeGroupVersion.String(), "kind": "AddonRequest",
		"metadata": map[string]any{"name": "g"},
		"status":   map[string]any{"phase": "Ready", "kubeconfigSecret": "s"},
	}}
	if _, err := e.client.Resource(addonRequestsGVR).Create(ctx, ar, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": instancesGVR.GroupVersion().String(), "kind": "Instance",
		"metadata": map[string]any{"name": "g"}, "spec": map[string]any{"template": "database"},
	}}
	if _, err := e.client.Resource(instancesGVR).Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(ToolDeploy, map[string]any{"request": "g", "image": "x"}); err == nil {
		t.Fatal("a database Instance was taken for the add-on's")
	}
}
