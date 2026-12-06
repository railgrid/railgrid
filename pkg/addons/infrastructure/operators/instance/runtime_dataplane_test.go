// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package instance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	infravw "github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func TestMirroredRuntimeStatusAllowsHandlerWithoutTenantPhaseSpec(t *testing.T) {
	instance := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Instance",
		"metadata": map[string]any{
			"name":       "app",
			"namespace":  "default",
			"generation": int64(2),
		},
		"spec": map[string]any{
			"template": infrav1alpha1.UniversalCodingSandboxTemplateName,
			"values":   map[string]any{},
		},
	}}
	instance.SetGroupVersionKind(instanceGVK)
	tmpl := developmentTemplate()
	tmpl.Name = infrav1alpha1.UniversalCodingSandboxTemplateName
	tmpl.Spec.InstanceCRD = infrav1alpha1.TemplateInstanceCRD{
		Group: infrav1alpha1.GroupName, Version: infrav1alpha1.Version,
		Resource: infrav1alpha1.InstancesResource, Kind: "Instance",
	}
	runtimeObj := runtimeForNetwork(2, 2, infrav1alpha1.RailgridNetworkPhaseRuntime, "True")
	runtimeObj.SetName("app")
	runtimeObj.SetNamespace("ws-default")
	tenantClient := mirroredStatusClient{}
	controller := &Controller{}
	if _, err := controller.mirrorStatus(context.Background(), tenantClient, instance, tmpl, runtimeObj,
		validCondition(metav1.ConditionTrue, infrav1alpha1.ReasonReady, ""), nil); err != nil {
		t.Fatalf("mirrorStatus: %v", err)
	}
	status, found, err := unstructured.NestedMap(instance.Object, "status")
	if err != nil || !found {
		t.Fatalf("mirrored status = %#v/%v (err %v), want status", status, found, err)
	}
	if got := status[infrav1alpha1.RailgridNetworkPhaseStatusField]; got != infrav1alpha1.RailgridNetworkPhaseRuntime {
		t.Fatalf("mirrored network phase = %#v, want runtime", got)
	}
	if values, _, _ := unstructured.NestedMap(instance.Object, "spec", "values"); values[infrav1alpha1.RailgridNetworkPhaseField] != nil {
		t.Fatalf("tenant spec carried network phase %#v; controller status must be authoritative", values[infrav1alpha1.RailgridNetworkPhaseField])
	}

	contract := &infrav1alpha1.TemplateDataPlane{
		RuntimeNamespacePath: "status.runtimeNamespace",
		Components: map[string]infrav1alpha1.TemplateDataPlaneComponent{
			"backend": {Exec: &infrav1alpha1.TemplateDataPlaneExec{MaxTimeoutSeconds: 30, MaxOutputBytes: 8}},
		},
	}
	// ResolveComponentExecTarget needs the control Service reference even
	// though the fake executor handles the request locally.
	status["runtimeNamespace"] = "ws-default"
	status["components"] = map[string]any{"backend": map[string]any{
		"controlServiceRef": map[string]any{"name": "backend", "namespace": "ws-default"},
	}}
	if err := unstructured.SetNestedMap(instance.Object, status, "status"); err != nil {
		t.Fatalf("set mirrored runtime status: %v", err)
	}
	contract.Components["backend"] = infrav1alpha1.TemplateDataPlaneComponent{
		Exec: &infrav1alpha1.TemplateDataPlaneExec{MaxTimeoutSeconds: 30, MaxOutputBytes: 8},
		Endpoints: map[string]infrav1alpha1.TemplateDataPlaneEndpoint{
			"sync": {ServicePath: "status.components.backend.controlServiceRef", Port: "control", UpstreamPath: "/sync", Methods: []string{http.MethodPost}},
		},
	}
	callers := mirroredCallers(instance)
	handler := infravw.New(infravw.Options{
		Workspaces: callers,
		Templates:  mirroredTemplates{contract: contract},
		Runtime:    mirroredRuntime{},
		Executor:   mirroredExecutor{},
	})
	body, err := json.Marshal(map[string]any{
		"action": "start", "requestID": "run-1", "sourceRevision": int64(1),
		"sourceDigest": "sha256:test", "argv": []string{"true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The exec verb as the add-on's server hands it over: the parsed path,
	// the component as a query parameter and the authenticated caller in the
	// context, and no bearer.
	target := "/clusters/ws/apis/" + infrav1alpha1.GroupName + "/" + infrav1alpha1.Version + "/" + infrav1alpha1.InstancesResource + "/app/exec?component=backend"
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(string(body)))
	req.Header.Set("Idempotency-Key", "run-1")
	ctx := genericapirequest.WithUser(req.Context(), &user.DefaultInfo{Name: "caller@railgrid.test", Groups: []string{"system:authenticated"}})
	ctx = virtualworkspace.WithRequest(ctx, virtualworkspace.Request{
		Cluster: "ws", Group: infrav1alpha1.GroupName, Version: infrav1alpha1.Version,
		Resource: infrav1alpha1.InstancesResource, Name: "app", Verb: "exec", KubeVerb: "create",
	})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("handler status = %d, body %q; mirrored status %#v", recorder.Code, recorder.Body.String(), status)
	}
}

// mirroredCallers is the add-on's reach into cluster "ws", where the Instance
// is, with the caller allowed what they ask: this test exercises the status
// mirror rather than RBAC.
func mirroredCallers(instance *unstructured.Unstructured) *mirroredWorkspace {
	object := instance.DeepCopy()
	object.SetAPIVersion("infrastructure.railgrid.ai/v1alpha1")
	object.SetKind("Instance")
	// Instances are cluster-scoped in the tenant workspace.
	object.SetNamespace("")
	instancesGVR := schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}
	return &mirroredWorkspace{client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{instancesGVR: "InstanceList"}, object)}
}

type mirroredWorkspace struct{ client dynamic.Interface }

func (m *mirroredWorkspace) For(_ context.Context, cluster string) (dynamic.Interface, error) {
	if cluster != "ws" {
		return nil, fmt.Errorf("workspace %s is not engaged", cluster)
	}
	return m.client, nil
}

func (m *mirroredWorkspace) Allowed(context.Context, string, user.Info, authorizationv1.ResourceAttributes) (bool, error) {
	return true, nil
}

type mirroredTemplates struct {
	contract *infrav1alpha1.TemplateDataPlane
}

func (g mirroredTemplates) DataPlane(context.Context, string) (*infrav1alpha1.TemplateDataPlane, error) {
	return g.contract, nil
}

func (mirroredTemplates) Development(context.Context, string, string) (*infrav1alpha1.TemplateDevelopmentComponent, error) {
	return &infrav1alpha1.TemplateDevelopmentComponent{}, nil
}

type mirroredRuntime struct{}

func (mirroredRuntime) Host() string { return "https://runtime.example" }

func (mirroredRuntime) Transport() (http.RoundTripper, error) { return http.DefaultTransport, nil }

func (mirroredRuntime) ControlToken(context.Context, string, string) (string, error) {
	return "token", nil
}

func (mirroredRuntime) RecordActivity(context.Context, *unstructured.Unstructured) error { return nil }

func (mirroredRuntime) PutSecret(context.Context, *corev1.Secret) error { return nil }

func (mirroredRuntime) DeleteSecret(context.Context, string, string) error { return nil }

type mirroredExecutor struct{}

func (mirroredExecutor) Start(context.Context, infravw.ExecCall) (infravw.ExecResult, error) {
	return infravw.ExecResult{SessionID: "session-1", State: "running"}, nil
}

func (mirroredExecutor) Poll(context.Context, infravw.ExecCall) (infravw.ExecResult, error) {
	return infravw.ExecResult{SessionID: "session-1", State: "running"}, nil
}

func (mirroredExecutor) Cancel(context.Context, infravw.ExecCall) (infravw.ExecResult, error) {
	return infravw.ExecResult{SessionID: "session-1", State: "canceled"}, nil
}
