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
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

func TestReexportedCallerExtraConstants(t *testing.T) {
	if ExtraEmail != virtualworkspace.ExtraEmail ||
		ExtraUserID != virtualworkspace.ExtraUserID ||
		ExtraDisplayName != virtualworkspace.ExtraDisplayName ||
		ExtraWorkspaceRole != virtualworkspace.ExtraWorkspaceRole {
		t.Fatalf("re-exported constants diverged from virtualworkspace")
	}
}

func TestCallCallerIdentityHelpers(t *testing.T) {
	t.Run("nil caller is safe", func(t *testing.T) {
		var call Call
		if call.CallerEmail() != "" || call.CallerUserID() != "" || call.CallerDisplayName() != "" || call.CallerWorkspaceRole() != "" {
			t.Fatalf("expected empty strings for nil caller, got %+v", call.CallerIdentity())
		}
		if !reflect.DeepEqual(call.CallerIdentity(), CallerIdentity{}) {
			t.Fatalf("expected zero CallerIdentity, got %+v", call.CallerIdentity())
		}
	})

	t.Run("human caller with verified extras", func(t *testing.T) {
		call := Call{
			Caller: &user.DefaultInfo{
				Name:   "railgrid:alice@example.com",
				UID:    "uid-alice",
				Groups: []string{"system:authenticated", "railgrid:platform"},
				Extra: map[string][]string{
					ExtraEmail:         {"alice@example.com"},
					ExtraUserID:        {"user-alice"},
					ExtraDisplayName:   {"Alice"},
					ExtraWorkspaceRole: {"admin"},
				},
			},
		}
		if call.CallerEmail() != "alice@example.com" ||
			call.CallerUserID() != "user-alice" ||
			call.CallerDisplayName() != "Alice" ||
			call.CallerWorkspaceRole() != "admin" {
			t.Fatalf("helpers returned unexpected values: %+v", call.CallerIdentity())
		}
		want := CallerIdentity{
			Username:         "railgrid:alice@example.com",
			UID:              "uid-alice",
			Email:            "alice@example.com",
			UserID:           "user-alice",
			DisplayName:      "Alice",
			WorkspaceRole:    "admin",
			Groups:           []string{"system:authenticated", "railgrid:platform"},
			IsServiceAccount: false,
		}
		if !reflect.DeepEqual(call.CallerIdentity(), want) {
			t.Fatalf("CallerIdentity = %+v, want %+v", call.CallerIdentity(), want)
		}
	})

	t.Run("service account caller", func(t *testing.T) {
		call := Call{
			Caller: &user.DefaultInfo{
				Name:   "system:serviceaccount:default:bot",
				UID:    "sa-uid",
				Groups: []string{"system:serviceaccounts", "system:authenticated"},
			},
		}
		id := call.CallerIdentity()
		if !id.IsServiceAccount || id.Username != "system:serviceaccount:default:bot" || id.UID != "sa-uid" || id.Email != "" {
			t.Fatalf("unexpected SA CallerIdentity: %+v", id)
		}
	})
}

func TestCallCallerIdentityFlowsThroughAddonVerbHandler(t *testing.T) {
	var got CallerIdentity
	a := Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs: fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		Verbs: []Verb{{
			Resource: "widgets",
			Name:     "whoami",
			Handle: func(w http.ResponseWriter, _ *http.Request, call Call) {
				got = call.CallerIdentity()
				Result(w, got)
			},
		}},
	}
	who := &user.DefaultInfo{
		Name:   "railgrid:bob@example.com",
		UID:    "uid-bob",
		Groups: []string{"system:authenticated"},
		Extra: map[string][]string{
			ExtraEmail:         {"bob@example.com"},
			ExtraUserID:        {"user-bob"},
			ExtraDisplayName:   {"Bob"},
			ExtraWorkspaceRole: {"member"},
		},
	}
	req := virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widgets", Name: "w1", Verb: "whoami", KubeVerb: "create"}
	srv := serve(a, &reviews{}, req, who)
	defer srv.Close()

	resp, err := http.Post(srv.URL, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got.Email != "bob@example.com" || got.UserID != "user-bob" || got.DisplayName != "Bob" || got.WorkspaceRole != "member" || got.IsServiceAccount {
		t.Fatalf("verb handler received %+v", got)
	}
}

func TestCallDirectoryUsesBaseConfigCacheAndRejectsAPIExportFallback(t *testing.T) {
	var hits atomic.Int32
	var gotPath, gotAuth string
	kcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(directory.WorkspaceDirectory{
			Workspace:    "w1",
			Organization: "o1",
			Cluster:      "team1",
			Members: []directory.Member{
				{UserID: "user-alice", Email: "alice@example.com", DisplayName: "Alice", Role: "admin", RBACIdentity: "railgrid:alice@example.com"},
			},
		})
	}))
	defer kcpSrv.Close()

	// When served with a front-door baseConfig, handlerWithBase creates one
	// shared directory.Cache reused across calls (Call.Directory + Call.ResolveCaller).
	a := Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs: fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		Verbs: []Verb{{
			Resource: "widgets",
			Name:     "members",
			Handle: func(w http.ResponseWriter, r *http.Request, call Call) {
				id, err := call.ResolveCaller(r.Context())
				if err != nil {
					Fail(w, http.StatusInternalServerError, "DirectoryError", err.Error())
					return
				}
				dir, err := call.Directory()
				if err != nil {
					Fail(w, http.StatusInternalServerError, "DirectoryError", err.Error())
					return
				}
				members, err := dir.List(r.Context())
				if err != nil {
					Fail(w, http.StatusForbidden, "Forbidden", err.Error())
					return
				}
				Result(w, map[string]any{"caller": id, "members": members})
			},
		}},
	}
	baseCfg := &rest.Config{Host: kcpSrv.URL + "/clusters/root:railgrid:system:addons:widgets", BearerToken: "addon-front-door"}
	h := a.handlerWithBase(workspaces.NewDynamic(engaged{}), virtualworkspace.NewReviewer(&reviews{}), baseCfg)
	req := virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widgets", Name: "w1", Verb: "members", KubeVerb: "create"}
	for range 2 {
		httpReq := httptest.NewRequest(http.MethodPost, "/", nil)
		httpReq = httpReq.WithContext(virtualworkspace.WithCaller(virtualworkspace.WithRequest(httpReq.Context(), req), &user.DefaultInfo{Name: "railgrid:alice@example.com"}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httpReq)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("invalid json: %s", rec.Body.String())
		}
	}
	wantPath := "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/team1/directory"
	if gotPath != wantPath || gotAuth != "Bearer addon-front-door" {
		t.Fatalf("path=%q auth=%q, want %q Bearer addon-front-door", gotPath, gotAuth, wantPath)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected shared directory cache to hit upstream once across 2 requests, got %d", hits.Load())
	}

	// APIExport shard URLs must NOT be used as a silent fallback when baseConfig is nil.
	shardCall := Call{
		Request: virtualworkspace.Request{Cluster: "team1"},
		Config:  &rest.Config{Host: kcpSrv.URL + "/services/apiexport/root:x/widgets/clusters/team1", BearerToken: "shard-token"},
	}
	if _, err := shardCall.Directory(); err == nil {
		t.Fatal("expected Directory() to reject apiexport shard Config when baseConfig is nil")
	}

	// Front-door Call.Config still works when baseConfig is nil (e.g. direct Call construction in unit tests).
	direct := Call{
		Request: virtualworkspace.Request{Cluster: "team1"},
		Config:  &rest.Config{Host: kcpSrv.URL, BearerToken: "front-door-fallback"},
	}
	dirClient, err := direct.Directory()
	if err != nil {
		t.Fatal(err)
	}
	members, err := dirClient.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].UserID != "user-alice" || gotAuth != "Bearer front-door-fallback" {
		t.Fatalf("fallback members=%+v auth=%q", members, gotAuth)
	}
}
