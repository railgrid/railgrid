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

package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fakeSessionPullRequests struct {
	listFn    func(context.Context, assistant.Scope, assistant.Viewer, *rest.Config, string) ([]engine.TrackedPullRequest, bool, error)
	dismissFn func(context.Context, assistant.Scope, assistant.Viewer, string, string) error
}

func (f *fakeSessionPullRequests) ListSessionPullRequests(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cfg *rest.Config, sessionID string) ([]engine.TrackedPullRequest, bool, error) {
	return f.listFn(ctx, scope, viewer, cfg, sessionID)
}

func (f *fakeSessionPullRequests) DismissSessionPullRequest(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, prKey string) error {
	return f.dismissFn(ctx, scope, viewer, sessionID, prKey)
}

type prMapReviews struct {
	allowFn func(attrs authorizationv1.ResourceAttributes) bool
}

func (r *prMapReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (r *prMapReviews) SubjectAccessReview(_ context.Context, _ string, rev *authorizationv1.SubjectAccessReview) error {
	if rev.Spec.ResourceAttributes != nil && r.allowFn != nil {
		rev.Status.Allowed = r.allowFn(*rev.Spec.ResourceAttributes)
	}
	return nil
}

func TestSessionPullRequestsVerb(t *testing.T) {
	c := fakes.Client(agent())
	turns := assistantmemory.New()
	own := memory.New()
	var gotCfg *rest.Config
	var allowCodeList, allowPRDelete bool
	allowCodeList = true
	allowPRDelete = true

	srv := New(Options{
		Clusters: fakes.Manager{C: c},
		Store:    own,
		Turns:    turns,
		Reviewer: virtualworkspace.NewReviewer(&prMapReviews{
			allowFn: func(attrs authorizationv1.ResourceAttributes) bool {
				if attrs.Group == "code.railgrid.ai" && attrs.Resource == "pullrequests" && attrs.Verb == "list" {
					return allowCodeList
				}
				if attrs.Group == agentsv1alpha1.GroupName && attrs.Resource == "agents" && attrs.Subresource == "pull-requests" && attrs.Verb == "delete" {
					return allowPRDelete
				}
				return true
			},
		}),
		PullRequests: &fakeSessionPullRequests{
			listFn: func(_ context.Context, scope assistant.Scope, viewer assistant.Viewer, cfg *rest.Config, sessionID string) ([]engine.TrackedPullRequest, bool, error) {
				gotCfg = cfg
				if viewer.User == "intruder" {
					return nil, false, assistantstore.ErrNotFound
				}
				return []engine.TrackedPullRequest{{
					Key:      "github:github.com/railgrid/railgrid#1451",
					URL:      "https://github.com/railgrid/railgrid/pull/1451",
					Provider: "github",
					Host:     "github.com",
					Owner:    "railgrid",
					Repo:     "railgrid",
					Number:   1451,
					Title:    "Track PRs",
					State:    "open",
					Source:   "tool",
				}}, true, nil
			},
			dismissFn: func(_ context.Context, _ assistant.Scope, viewer assistant.Viewer, sessionID, prKey string) error {
				if viewer.User == "viewer" {
					return assistantengine.ErrForbidden
				}
				if sessionID == "missing" {
					return assistantstore.ErrNotFound
				}
				if prKey == "bad" {
					return assistantengine.ErrInvalid
				}
				return nil
			},
		},
	})

	callPR := func(method, target, caller string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "agents", Name: "helper", Verb: "pull-requests",
		})
		if caller != "" {
			ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r.WithContext(ctx))
		return w
	}

	if w := callPR(http.MethodPost, "/?sessionId=s1", "alice"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, DELETE" {
		t.Fatalf("POST 405: code=%d allow=%q body=%s", w.Code, w.Header().Get("Allow"), w.Body)
	}
	if w := callPR(http.MethodGet, "/?sessionId=s1", ""); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated GET: want 403, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodGet, "/", "alice"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing sessionId GET: want 400, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodGet, "/?sessionId=s1", "intruder"); w.Code != http.StatusNotFound {
		t.Fatalf("not found GET: want 404, got %d %s", w.Code, w.Body)
	}

	// Confused-deputy gate: allowed caller receives workspaceConfig; denied caller receives nil.
	allowCodeList = true
	allowPRDelete = true
	w := callPR(http.MethodGet, "/?sessionId=s1", "alice")
	if w.Code != http.StatusOK {
		t.Fatalf("GET ok: want 200, got %d %s", w.Code, w.Body)
	}
	if gotCfg == nil {
		t.Fatal("expected non-nil workspaceConfig when caller may list code pullrequests")
	}
	var payload struct {
		Items      []engine.TrackedPullRequest `json:"items"`
		CanDismiss bool                        `json:"canDismiss"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 1 || payload.Items[0].Number != 1451 || !payload.CanDismiss {
		t.Fatalf("unexpected GET payload: %+v", payload)
	}

	allowCodeList = false
	allowPRDelete = false
	wDenied := callPR(http.MethodGet, "/?sessionId=s1", "bob")
	if wDenied.Code != http.StatusOK {
		t.Fatalf("GET denied code/delete: want 200, got %d %s", wDenied.Code, wDenied.Body)
	}
	if gotCfg != nil {
		t.Fatal("expected nil workspaceConfig when caller may not list code pullrequests")
	}
	var deniedPayload struct {
		Items      []engine.TrackedPullRequest `json:"items"`
		CanDismiss bool                        `json:"canDismiss"`
	}
	if err := json.Unmarshal(wDenied.Body.Bytes(), &deniedPayload); err != nil {
		t.Fatal(err)
	}
	if deniedPayload.CanDismiss {
		t.Fatalf("expected canDismiss=false when caller lacks delete RBAC, got %+v", deniedPayload)
	}

	// End-to-end via real engine.Adapter: ServiceAccount DELETE on a shared subagent session returns 403 Forbidden.
	adapter, err := engine.New(engine.Options{
		Hooks:    &engine.Hooks{Store: own},
		Store:    turns,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	ag := agent()
	subScope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: ag.Name, OwnerUID: string(ag.UID)}
	if _, err := turns.CreateSession(context.Background(), assistant.Session{
		Scope:      subScope,
		ID:         "s-shared-sub",
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"subagent","parentSessionId":"p-1","parentAgentRef":"helper","owner":"alice"}`),
	}); err != nil {
		t.Fatal(err)
	}
	realSrv := New(Options{
		Clusters:     fakes.Manager{C: c},
		Store:        own,
		Turns:        turns,
		PullRequests: adapter,
	})
	subReq := httptest.NewRequest(http.MethodDelete, "/?sessionId=s-shared-sub&key=github:github.com/railgrid/railgrid#1451", nil)
	subCtx := virtualworkspace.WithRequest(subReq.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: "helper", Verb: "pull-requests",
	})
	subCtx = genericapirequest.WithUser(subCtx, &user.DefaultInfo{Name: "system:serviceaccount:default:other"})
	subW := httptest.NewRecorder()
	realSrv.ServeHTTP(subW, subReq.WithContext(subCtx))
	if subW.Code != http.StatusForbidden {
		t.Fatalf("SA DELETE on shared subagent via real adapter: want 403, got %d %s", subW.Code, subW.Body)
	}

	if w := callPR(http.MethodDelete, "/?sessionId=s1", "alice"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key DELETE: want 400, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodDelete, "/?sessionId=s1&key=k", "viewer"); w.Code != http.StatusForbidden {
		t.Fatalf("forbidden DELETE: want 403, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodDelete, "/?sessionId=missing&key=k", "alice"); w.Code != http.StatusNotFound {
		t.Fatalf("not found DELETE: want 404, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodDelete, "/?sessionId=s1&key=bad", "alice"); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid DELETE: want 400, got %d %s", w.Code, w.Body)
	}
	if w := callPR(http.MethodDelete, "/?sessionId=s1&key=github:github.com/railgrid/railgrid#1451", "alice"); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE ok: want 204, got %d %s", w.Code, w.Body)
	}
}
