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

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

func TestCallResolveTurnNoContext(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	call := Call{
		Request: virtualworkspace.Request{Cluster: "team1"},
		Config:  &rest.Config{Host: srv.URL},
		group:   "worksuite.railgrid.ai",
	}
	res, err := call.ResolveTurn(t.Context())
	if err != nil || res != nil {
		t.Fatalf("ResolveTurn() = (%+v, %v), want (nil, nil)", res, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests without turn context, got %d", hits.Load())
	}
}

func TestCallResolveTurnSuccessAndDirectoryEnrichment(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody resolveTurnRequest
	var dirHits atomic.Int32

	turnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"agentRef":         "default/helper",
			"agentUid":         "agent-uid-1",
			"sessionId":        "sess-1",
			"turnId":           "turn-1",
			"actor":            "railgrid:alice@example.com",
			"createdBy":        "railgrid:alice@example.com",
			"threadVisibility": "private",
			"trigger":          "chat",
			"isInteractive":    true,
		})
	}))
	defer turnSrv.Close()

	dirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dirHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(directory.WorkspaceDirectory{
			Cluster: "team1",
			Members: []directory.Member{
				{
					UserID:       "user-alice",
					Email:        "alice@example.com",
					DisplayName:  "Alice",
					Role:         "admin",
					RBACIdentity: "railgrid:alice@example.com",
				},
			},
		})
	}))
	defer dirSrv.Close()

	call := Call{
		Request:    virtualworkspace.Request{Cluster: "team1"},
		Config:     &rest.Config{Host: turnSrv.URL + "/", BearerToken: "ws-token"},
		baseConfig: &rest.Config{Host: dirSrv.URL, BearerToken: "front-door"},
		group:      "worksuite.railgrid.ai",
		turnID:     "turn-1",
		turnToken:  "tok-1",
	}
	res, err := call.ResolveTurn(t.Context())
	if err != nil {
		t.Fatalf("ResolveTurn: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/apis/agents.ai.railgrid.ai/v1alpha1/resolve-turn" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotBody.TurnID != "turn-1" || gotBody.TurnToken != "tok-1" || gotBody.TargetGroup != "worksuite.railgrid.ai" {
		t.Fatalf("request body = %+v", gotBody)
	}
	if res.AgentRef != "default/helper" || res.AgentUID != "agent-uid-1" || res.SessionID != "sess-1" || res.TurnID != "turn-1" {
		t.Fatalf("turn metadata = %+v", res)
	}
	if res.Actor != "railgrid:alice@example.com" || res.CreatedBy != "railgrid:alice@example.com" || res.ThreadVisibility != "private" || res.Trigger != "chat" || !res.IsInteractive {
		t.Fatalf("turn fields = %+v", res)
	}
	if dirHits.Load() != 1 || res.ActorIdentity == nil {
		t.Fatalf("expected 1 directory hit and enriched ActorIdentity, got hits=%d identity=%+v", dirHits.Load(), res.ActorIdentity)
	}
	if res.ActorIdentity.UserID != "user-alice" || res.ActorIdentity.Email != "alice@example.com" || res.ActorIdentity.DisplayName != "Alice" || res.ActorIdentity.WorkspaceRole != "admin" || res.ActorIdentity.Username != "railgrid:alice@example.com" {
		t.Fatalf("ActorIdentity = %+v", res.ActorIdentity)
	}
}

func TestCallResolveTurnSkipsDirectoryForSystemActorsAndHandlesLookupErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		actor     string
		dirStatus int
		dirBody   string
		wantHits  int32
	}{
		"empty actor": {
			actor: "", dirStatus: http.StatusOK, wantHits: 0,
		},
		"system actor": {
			actor: "system", dirStatus: http.StatusOK, wantHits: 0,
		},
		"system prefixed actor": {
			actor: "system:serviceaccount:default:bot", dirStatus: http.StatusOK, wantHits: 0,
		},
		"directory failure degrades gracefully": {
			actor: "railgrid:alice@example.com", dirStatus: http.StatusInternalServerError, dirBody: `{"message":"boom"}`, wantHits: 1,
		},
		"actor not in directory degrades gracefully": {
			actor: "railgrid:ghost@example.com", dirStatus: http.StatusOK, dirBody: `{"cluster":"team1","members":[]}`, wantHits: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var dirHits atomic.Int32
			turnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"agentRef":      "default/helper",
					"agentUid":      "agent-uid-1",
					"sessionId":     "sess-1",
					"turnId":        "turn-1",
					"actor":         tc.actor,
					"isInteractive": false,
				})
			}))
			defer turnSrv.Close()

			dirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				dirHits.Add(1)
				w.WriteHeader(tc.dirStatus)
				_, _ = w.Write([]byte(tc.dirBody))
			}))
			defer dirSrv.Close()

			call := Call{
				Request:    virtualworkspace.Request{Cluster: "team1"},
				Config:     &rest.Config{Host: turnSrv.URL},
				baseConfig: &rest.Config{Host: dirSrv.URL},
				group:      "worksuite.railgrid.ai",
				turnID:     "turn-1",
				turnToken:  "tok-1",
			}
			res, err := call.ResolveTurn(t.Context())
			if err != nil {
				t.Fatalf("ResolveTurn: %v", err)
			}
			if res.ActorIdentity != nil {
				t.Fatalf("ActorIdentity = %+v, want nil", res.ActorIdentity)
			}
			if dirHits.Load() != tc.wantHits {
				t.Fatalf("directory hits = %d, want %d", dirHits.Load(), tc.wantHits)
			}
		})
	}
}

func TestCallResolveTurnErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		wantErr error
		wantMsg string
	}{
		"404 agents unavailable": {
			status:  http.StatusNotFound,
			body:    `{"kind":"Status","status":"Failure","message":"not bound"}`,
			wantErr: ErrAgentsUnavailable,
			wantMsg: "not bound",
		},
		"403 forbidden": {
			status:  http.StatusForbidden,
			body:    `{"error":"invalid turn token"}`,
			wantErr: ErrTurnForbidden,
			wantMsg: "invalid turn token",
		},
		"500 server error": {
			status:  http.StatusInternalServerError,
			body:    `{"error":{"code":"Internal","message":"db down"}}`,
			wantMsg: "db down",
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			call := Call{
				Request:   virtualworkspace.Request{Cluster: "team1"},
				Config:    &rest.Config{Host: srv.URL},
				group:     "worksuite.railgrid.ai",
				turnID:    "turn-1",
				turnToken: "tok-1",
			}
			res, err := call.ResolveTurn(t.Context())
			if err == nil || res != nil {
				t.Fatalf("ResolveTurn() = (%+v, %v), want (nil, error)", res, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantErr)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsg)
			}
		})
	}

	t.Run("missing config", func(t *testing.T) {
		call := Call{turnID: "turn-1", turnToken: "tok-1"}
		if _, err := call.ResolveTurn(context.Background()); err == nil {
			t.Fatal("expected error when Config is nil")
		}
	})
}

func TestHandlerWithBaseSetsCallGroup(t *testing.T) {
	var gotGroup string
	a := Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs: fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		Endpoints: []Endpoint{{
			Name: "widget-stats",
			Handle: func(w http.ResponseWriter, _ *http.Request, call Call) {
				gotGroup = call.group
				Result(w, "ok")
			},
		}},
	}
	h := a.handlerWithBase(workspaces.NewDynamic(engaged{}), virtualworkspace.NewReviewer(&reviews{}), nil)
	req := virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widget-stats", KubeVerb: "list"}
	httpReq := httptest.NewRequest(http.MethodGet, "/", nil)
	httpReq = httpReq.WithContext(virtualworkspace.WithCaller(virtualworkspace.WithRequest(httpReq.Context(), req), &user.DefaultInfo{Name: "alice"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK || gotGroup != "example.dev" {
		t.Fatalf("code=%d group=%q, want 200 example.dev", rec.Code, gotGroup)
	}
}
