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

package projects

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// scriptedModel answers each request with the next reply of its script, or
// an error, or waits for the request's context to end.
type scriptedModel struct {
	mu       sync.Mutex
	replies  []scriptedReply
	requests []model.Request
	settings []resolve.Settings
}

type scriptedReply struct {
	content string
	err     error
	hang    bool
}

func (m *scriptedModel) Stream(ctx context.Context, req model.Request, _ func(model.Delta)) (model.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	if len(m.replies) == 0 {
		m.mu.Unlock()
		return model.Response{}, &model.APIError{Status: 400, Message: "script exhausted"}
	}
	reply := m.replies[0]
	m.replies = m.replies[1:]
	m.mu.Unlock()
	if reply.hang {
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	}
	return model.Response{Content: reply.content}, reply.err
}

// allowing is a Reviewer answering use on the Models it names.
type allowing struct {
	models map[string]bool
	asked  []authorizationv1.ResourceAttributes
}

func (a *allowing) Allowed(_ context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	if cluster != testCluster || who.GetName() != "alice" {
		return false, nil
	}
	a.asked = append(a.asked, attrs)
	return attrs.Verb == "use" && attrs.Resource == "models" && attrs.Group == aiv1alpha1.GroupName && a.models[attrs.Name], nil
}

// planFixture is a fixture whose workspace has the ai add-on's kinds: a
// provider with its key, and the Models given.
func planFixture(t *testing.T, script *scriptedModel, reviewer Reviewer, models []aiv1alpha1.Model, objects ...client.Object) (*fixture, *Server) {
	t.Helper()
	f := newFixture(t, objects...)
	ai := []client.Object{
		&aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "openai"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: "https://models.example/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "openai-key"}},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: aiv1alpha1.SecretNamespace, Name: "openai-key"}, Data: map[string][]byte{"apiKey": []byte("sk-test")}},
	}
	for i := range models {
		ai = append(ai, &models[i])
	}
	reader := fake.NewClientBuilder().WithScheme(modelScheme).WithObjects(ai...).Build()
	server := New(Options{
		Files:    f.files,
		Fetch:    func(context.Context, string, string) ([]workspace.File, error) { return nil, nil },
		Reviewer: reviewer,
		ModelReader: func(context.Context, verbs.Call) (client.Reader, error) {
			return reader, nil
		},
		PlanModel: func(s resolve.Settings) (PlanModel, error) {
			script.mu.Lock()
			script.settings = append(script.settings, s)
			script.mu.Unlock()
			return script, nil
		},
	})
	server.followTimeout, server.createWaitTimeout = 200*time.Millisecond, 200*time.Millisecond
	f.table = server.Table()
	return f, server
}

func readyModel(name string, isDefault bool) aiv1alpha1.Model {
	return aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"}, Model: "gpt-test", Default: isDefault},
		Status:     aiv1alpha1.ModelStatus{Conditions: []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue}}},
	}
}

type planView struct {
	DisplayName        string            `json:"displayName"`
	RepositoryName     string            `json:"repositoryName"`
	Template           string            `json:"template"`
	AllowEmptyTemplate bool              `json:"allowEmptyTemplate"`
	Components         map[string]string `json:"components"`
	Scaffold           *struct {
		Repository string `json:"repository"`
		Ref        string `json:"ref"`
	} `json:"scaffold"`
	AvailableTemplates []developmentTemplateView `json:"availableTemplates"`
}

// A prompt is planned by the workspace's default Model: a name, the Template
// of the catalog that fits, its components and starter code, and the catalog.
func TestPlan(t *testing.T) {
	script := &scriptedModel{replies: []scriptedReply{{content: "```json\n{\"displayName\":\"Team Feedback Tracker\",\"repositoryName\":\"Team Feedback Tracker!\",\"templateName\":\"web\"}\n```"}}}
	reviewer := &allowing{models: map[string]bool{"fast": true}}
	f, _ := planFixture(t, script, reviewer, []aiv1alpha1.Model{readyModel("fast", true)}, previewTemplate("web", nil), previewTemplate("other", nil))

	var plan planView
	result(t, f.call(http.MethodPost, "studios", "studio", "plan", "", input(map[string]any{"prompt": "a feedback tracker for my team"}), nil), &plan)
	if plan.DisplayName != "Team Feedback Tracker" || plan.RepositoryName != "team-feedback-tracker" || plan.Template != "web" {
		t.Errorf("plan %+v", plan)
	}
	if plan.Components["web"] != "." || plan.Scaffold == nil || plan.Scaffold.Repository != "https://github.com/railgrid/scaffold-application" {
		t.Errorf("plan components %v scaffold %+v", plan.Components, plan.Scaffold)
	}
	if len(plan.AvailableTemplates) != 2 {
		t.Errorf("available templates %v", plan.AvailableTemplates)
	}
	// The request is bounded, names the catalog by structure only, and is
	// made with the Model's own settings.
	if len(script.requests) != 1 {
		t.Fatalf("model asked %d times", len(script.requests))
	}
	req := script.requests[0]
	if req.MaxOutputTokens != planMaxOutputTokens || !strings.Contains(req.System[0], `"name":"web"`) || !strings.Contains(req.Messages[0].Content, "a feedback tracker for my team") {
		t.Errorf("request %+v", req)
	}
	if script.settings[0].Model != "fast" || script.settings[0].APIKey != "sk-test" {
		t.Errorf("model settings %s", script.settings[0])
	}
	if len(reviewer.asked) != 1 || reviewer.asked[0].Name != "fast" {
		t.Errorf("use asked %+v", reviewer.asked)
	}

	// A pinned Template is named by the model and not chosen by it.
	script.replies = []scriptedReply{{content: `{"displayName":"Shop","repositoryName":"shop"}`}}
	result(t, f.call(http.MethodPost, "studios", "studio", "plan", "", input(map[string]any{"prompt": "a shop", "templateName": "other"}), nil), &plan)
	if plan.Template != "other" || plan.DisplayName != "Shop" || strings.Contains(script.requests[1].System[0], "catalog") {
		t.Errorf("pinned plan %+v, system %q", plan, script.requests[1].System[0])
	}

	// A blank project needs no Template.
	script.replies = []scriptedReply{{content: `{"displayName":"Blank","repositoryName":"blank","templateName":""}`}}
	plan = planView{}
	result(t, f.call(http.MethodPost, "studios", "studio", "plan", "", input(map[string]any{"prompt": "create an empty project"}), nil), &plan)
	if plan.Template != "" || !plan.AllowEmptyTemplate {
		t.Errorf("blank plan %+v", plan)
	}
}

// The Studio's defaultModel is asked before the workspace's default.
func TestPlanUsesTheStudioDefault(t *testing.T) {
	script := &scriptedModel{replies: []scriptedReply{{content: `{"displayName":"Shop","repositoryName":"shop","templateName":"web"}`}}}
	studio := &appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}, Spec: appsv1alpha1.StudioSpec{DefaultModel: "careful"}}
	f, _ := planFixture(t, script, &allowing{models: map[string]bool{"careful": true}},
		[]aiv1alpha1.Model{readyModel("fast", true), readyModel("careful", false)}, previewTemplate("web", nil), studio)
	result(t, f.call(http.MethodPost, "studios", "studio", "plan", "", input(map[string]any{"prompt": "a shop"}), nil), nil)
	if script.settings[0].Model != "careful" {
		t.Errorf("planned on %s", script.settings[0].Model)
	}
}

// What the model answers is validated, and what goes wrong is said so a
// person can act on it.
func TestPlanRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		reply   scriptedReply
		models  []aiv1alpha1.Model
		allowed bool
		status  int
		message string
	}{
		"invalid JSON from the model": {
			reply: scriptedReply{content: "I would build it on the web template."}, models: []aiv1alpha1.Model{readyModel("fast", true)}, allowed: true,
			status: http.StatusBadGateway, message: `Model "fast" did not answer with a usable plan`,
		},
		"a template not in the catalog": {
			reply: scriptedReply{content: `{"displayName":"Shop","repositoryName":"shop","templateName":"rails"}`}, models: []aiv1alpha1.Model{readyModel("fast", true)}, allowed: true,
			status: http.StatusBadGateway, message: `templateName "rails" is not a development template`,
		},
		"no model": {
			status: http.StatusConflict, message: "this workspace has none Ready",
		},
		"a model the caller may not use": {
			models: []aiv1alpha1.Model{readyModel("fast", true)}, allowed: false,
			status: http.StatusForbidden, message: `Model "fast", which you may not use`,
		},
		"a provider refusing the key": {
			reply: scriptedReply{err: &model.APIError{Status: 401, Message: "Incorrect API key provided"}}, models: []aiv1alpha1.Model{readyModel("fast", true)}, allowed: true,
			status: http.StatusBadGateway, message: "its provider refused the credential (HTTP 401: Incorrect API key provided)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			script := &scriptedModel{replies: []scriptedReply{tc.reply}}
			f, _ := planFixture(t, script, &allowing{models: map[string]bool{"fast": tc.allowed}}, tc.models, previewTemplate("web", nil))
			verr := failure(t, f.call(http.MethodPost, "studios", "studio", "plan", "", input(map[string]any{"prompt": "a shop"}), nil))
			if verr.Status != tc.status || !strings.Contains(verr.Message, tc.message) {
				t.Errorf("%d %q, want %d containing %q", verr.Status, verr.Message, tc.status, tc.message)
			}
		})
	}
}

// A model that does not answer in time is given up on.
func TestPlanTimeout(t *testing.T) {
	script := &scriptedModel{replies: []scriptedReply{{hang: true}}}
	f, server := planFixture(t, script, &allowing{models: map[string]bool{"fast": true}}, []aiv1alpha1.Model{readyModel("fast", true)}, previewTemplate("web", nil))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := server.inferPlan(ctx, verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster}, Workspace: verbs.Workspace{Client: f.client}, Caller: &user.DefaultInfo{Name: "alice"}}, "a shop", nil)
	verr := verbs.AsError(err)
	if verr.Status != http.StatusGatewayTimeout || !strings.Contains(verr.Message, "timed out") {
		t.Errorf("%d %q", verr.Status, verr.Message)
	}
}

// Creation from a prompt alone plans first, says so in the stream, and
// creates the project on the planned Template and name.
func TestCreateProjectFromAPrompt(t *testing.T) {
	script := &scriptedModel{replies: []scriptedReply{{content: `{"displayName":"Feedback Tracker","repositoryName":"feedback-tracker","templateName":"web"}`}}}
	f, _ := planFixture(t, script, &allowing{models: map[string]bool{"fast": true}}, []aiv1alpha1.Model{readyModel("fast", true)}, previewTemplate("web", nil))
	w := f.call(http.MethodPost, "studios", "studio", "create-project-stream", "", input(map[string]any{"prompt": "a feedback tracker"}), nil)
	body := w.Body.String()
	planning, preparing := strings.Index(body, `{"message":"Planning project"}`), strings.Index(body, `{"message":"Preparing project"}`)
	if planning < 0 || preparing < planning || !strings.Contains(body, "event: created") {
		t.Fatalf("stream:\n%s", body)
	}
	p := f.project("feedback-tracker")
	if p.Spec.DisplayName != "Feedback Tracker" || p.Spec.Template == nil || p.Spec.Template.Name != "web" {
		t.Errorf("project %+v", p.Spec)
	}

	// A caller that names the project keeps its name; only the Template is
	// planned.
	script.replies = []scriptedReply{{content: `{"displayName":"Other","repositoryName":"other","templateName":"web"}`}}
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"prompt": "a shop", "displayName": "My Shop"}), nil), nil)
	if f.project("my-shop").Spec.DisplayName != "My Shop" {
		t.Errorf("caller's name replaced")
	}

	// With no model, a prompt alone is refused with the reason; a pinned
	// Template needs none.
	f, _ = planFixture(t, script, &allowing{}, nil, previewTemplate("web", nil))
	if verr := failure(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"prompt": "a shop"}), nil)); verr.Status != http.StatusConflict {
		t.Errorf("%d %q", verr.Status, verr.Message)
	}
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"prompt": "a shop", "templateName": "web"}), nil), nil)
}
