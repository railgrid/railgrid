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

package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// previewSandbox resolves the preview to one development Instance, or to
// none.
type previewSandbox struct {
	Sandbox
	target development.Target
	bound  bool
}

func (s previewSandbox) PreviewOf(context.Context, verbs.Call, *appsv1alpha1.Project) (development.AuthorizePreviewResponse, bool, error) {
	return development.AuthorizePreviewResponse{Target: s.target, Ready: true, PreviewURL: "https://shop-dev.apps.example.test"}, s.bound, nil
}

// The Studio's browser is signed in to a private preview by infrastructure's
// access verb on the development Instance, called as the add-on in the
// project's workspace.
func TestPreviewHandoffCallsTheAccessVerb(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]json.RawMessage
	infra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"verb":"access","result":{"url":"https://console.example.test/services/authentication/apps/handoff?code=one-use","private":true}}`)
	}))
	defer infra.Close()

	sandbox := previewSandbox{bound: true, target: development.Target{
		ResourceName: "shop-dev", Resource: "instances", APIVersion: "infrastructure.railgrid.ai/v1alpha1",
	}}
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: infra.URL + "/clusters/c1"}}}
	got, err := previewHandoff(context.Background(), sandbox, call, &appsv1alpha1.Project{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://console.example.test/services/authentication/apps/handoff?code=one-use" {
		t.Fatalf("handoff = %q", got)
	}
	if gotMethod != http.MethodPost || gotPath != "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-dev/access" || gotBody["input"] == nil {
		t.Fatalf("infrastructure was asked %s %s with %v", gotMethod, gotPath, gotBody)
	}
}

// Without a development Instance there is nothing to sign in to.
func TestPreviewHandoffWithoutAnInstance(t *testing.T) {
	call := verbs.Call{Workspace: verbs.Workspace{Config: &rest.Config{Host: "https://unused.example.test"}}}
	if _, err := previewHandoff(context.Background(), previewSandbox{}, call, &appsv1alpha1.Project{}); err == nil {
		t.Fatal("a handoff without a development instance")
	}
	if _, err := previewHandoff(context.Background(), nil, call, &appsv1alpha1.Project{}); err == nil {
		t.Fatal("a handoff without a sandbox")
	}
}
