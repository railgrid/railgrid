// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package code

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const testCluster = "1v98kgkp03uox9qw"

// allowAlice: a bearer is the name of who holds it, and alice may do
// everything.
type allowAlice struct{}

func (allowAlice) TokenReview(_ context.Context, _ string, review *authenticationv1.TokenReview) error {
	review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, User: authenticationv1.UserInfo{Username: review.Spec.Token}}
	return nil
}

func (allowAlice) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	review.Status.Allowed = review.Spec.User == "alice"
	return nil
}

// recorded is what the actions or the MCP server were handed.
type recorded struct {
	request virtualworkspace.Request
	caller  string
	bearer  string
	header  http.Header
}

func record(into *recorded) http.Handler {
	return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		into.request, _ = virtualworkspace.RequestFrom(r.Context())
		if caller, ok := virtualworkspace.CallerFrom(r.Context()); ok {
			into.caller = caller.GetName()
		}
		into.bearer = virtualworkspace.BearerFrom(r.Context())
		into.header = r.Header.Clone()
	})
}

func serveThrough(t *testing.T) (http.Handler, *recorded, *recorded) {
	t.Helper()
	acts, mcp := &recorded{}, &recorded{}
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: "code",
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{VirtualWorkspace(Options{
			Reviewer: virtualworkspace.NewReviewer(allowAlice{}),
			Actions:  record(acts),
			MCP:      record(mcp),
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler(), acts, mcp
}

func post(h http.Handler, path, token string) int {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code
}

// A verb reaches the actions with its route and caller in the context, and
// no credential.
func TestAVerbReachesTheActions(t *testing.T) {
	h, acts, _ := serveThrough(t)
	if code := post(h, "/clusters/"+testCluster+"/apis/code.railgrid.ai/v1alpha1/repositories/demo/branch-list", "alice"); code != http.StatusOK {
		t.Fatalf("branch-list: %d", code)
	}
	want := virtualworkspace.Request{Cluster: testCluster, Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories", Name: "demo", Verb: "branch-list", KubeVerb: "create"}
	if acts.request != want || acts.caller != "alice" {
		t.Fatalf("the actions got %+v as %q", acts.request, acts.caller)
	}
	if acts.header.Get("Authorization") != "" {
		t.Fatalf("the actions got Authorization %q", acts.header.Get("Authorization"))
	}
}

// A verb the add-on does not serve is a 404 for a caller who may; one who
// may not is refused before that.
func TestAnUnservedVerb(t *testing.T) {
	h, _, _ := serveThrough(t)
	path := "/clusters/" + testCluster + "/apis/code.railgrid.ai/v1alpha1/repositories/demo/nothing"
	if code := post(h, path, "alice"); code != http.StatusNotFound {
		t.Fatalf("alice: %d, want 404", code)
	}
	if code := post(h, path, "bob"); code != http.StatusForbidden {
		t.Fatalf("bob: %d, want 403", code)
	}
}

// The MCP server acts as the caller: it gets their bearer and the workspace.
func TestTheMCPResourceKeepsTheBearer(t *testing.T) {
	h, _, mcp := serveThrough(t)
	if code := post(h, "/clusters/"+testCluster+"/apis/code.railgrid.ai/v1alpha1/mcp", "alice"); code != http.StatusOK {
		t.Fatalf("mcp: %d", code)
	}
	if mcp.bearer != "alice" || mcp.request.Cluster != testCluster || mcp.caller != "alice" {
		t.Fatalf("the MCP server got bearer %q, workspace %q, caller %q", mcp.bearer, mcp.request.Cluster, mcp.caller)
	}
}
