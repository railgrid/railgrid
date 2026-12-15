// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package virtualworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kcp-dev/logicalcluster/v3"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
)

const testPrefix = "/services/things"

func prefixedServer(t *testing.T) http.Handler {
	t.Helper()
	answer := func(w http.ResponseWriter, r *http.Request) {
		req, _ := RequestFrom(r.Context())
		out := seen{Request: req}
		if caller, ok := CallerFrom(r.Context()); ok {
			out.Caller = caller.GetName()
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	server, err := New(Options{
		Name:         "things",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("things", http.HandlerFunc(answer), WorkspacesOptions{
				Group:      testGroup,
				Reviewer:   NewReviewer(&fakeReviews{}),
				PathPrefix: testPrefix,
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler()
}

func TestAPrefixedAddonIsServedAtItsPrefixOnly(t *testing.T) {
	h := prefixedServer(t)
	verb := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/w1/poke"

	code, got := do(t, h, http.MethodPost, testPrefix+verb, kcpToken, map[string]string{"X-Remote-User": "alice"})
	if code != http.StatusOK {
		t.Fatalf("%s%s: got %d, want 200", testPrefix, verb, code)
	}
	if got.Caller != "alice" || got.Request.Resource != "widgets" || got.Request.Name != "w1" || got.Request.Verb != "poke" {
		t.Errorf("the handler was handed %+v", got)
	}

	for _, path := range []string{verb, "/services/other" + verb, testPrefix + "x" + verb} {
		if code, _ := do(t, h, http.MethodPost, path, kcpToken, map[string]string{"X-Remote-User": "alice"}); code == http.StatusOK {
			t.Errorf("%s: served, want refused", path)
		}
	}
}

// addonRequest is r as the framework hands it on once it resolved it to a
// Workspaces.
func addonRequest(r *http.Request) *http.Request {
	ctx := genericapirequest.WithCluster(r.Context(), genericapirequest.Cluster{Name: logicalcluster.Name(testCluster)})
	return r.WithContext(context.WithValue(ctx, reviewerKey{}, NewReviewer(&fakeReviews{})))
}

func TestHostedAuthenticationBelievesKCPOnlyForAddons(t *testing.T) {
	hub := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return &authenticator.Response{User: &user.DefaultInfo{Name: "hub-caller"}}, true, nil
	})
	authn, err := HostedAuthentication(hub, kcp().CAFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	who := func(r *http.Request) string {
		r.Header.Set("X-Remote-User", "alice")
		r.Header.Set("X-Remote-Group", user.SystemPrivilegedGroup)
		response, ok, err := authn.AuthenticateRequest(r)
		if err != nil || !ok {
			return ""
		}
		return response.User.GetName()
	}

	// The hub's own requests are the hub's to decide, headers or not.
	own := httptest.NewRequest(http.MethodGet, "/services/tenancy/x", nil)
	kcp().Vouch(own)
	if got := who(own); got != "hub-caller" {
		t.Errorf("a hub request was authenticated as %q, want the hub's answer", got)
	}

	// An add-on's request names its caller only over kcp's certificate.
	forwarded := httptest.NewRequest(http.MethodGet, testPrefix+"/clusters/"+testCluster+"/apis/"+testGroup+"/v1alpha1/mcp", nil)
	forwarded = addonRequest(forwarded)
	kcp().Vouch(forwarded)
	if got := who(forwarded); got != "alice" {
		t.Errorf("a request kcp forwarded was authenticated as %q, want alice", got)
	}
	unvouched := addonRequest(httptest.NewRequest(http.MethodGet, testPrefix+"/clusters/"+testCluster+"/apis/"+testGroup+"/v1alpha1/mcp", nil))
	if got := who(unvouched); got != "" {
		t.Errorf("a request without kcp's certificate was authenticated as %q from its headers", got)
	}
}

func TestHostedAuthorizationLetsNoGroupThroughForAddons(t *testing.T) {
	hub := authorizer.AuthorizerFunc(func(context.Context, authorizer.Attributes) (authorizer.Decision, string, error) {
		return authorizer.DecisionAllow, "", nil
	})
	authz := HostedAuthorization(hub, func() []rootapiserver.NamedVirtualWorkspace { return nil })
	masters := authorizer.AttributesRecord{
		User:            &user.DefaultInfo{Name: "alice", Groups: []string{user.SystemPrivilegedGroup}},
		Verb:            "get",
		APIGroup:        testGroup,
		Resource:        "mcp",
		ResourceRequest: true,
	}

	if decision, _, _ := authz.Authorize(context.Background(), masters); decision != authorizer.DecisionAllow {
		t.Errorf("the hub's own request: %v, want the hub's Allow", decision)
	}
	ctx := context.WithValue(context.Background(), reviewerKey{}, NewReviewer(&fakeReviews{}))
	if decision, _, _ := authz.Authorize(ctx, masters); decision == authorizer.DecisionAllow {
		t.Error("an add-on's request was allowed without the add-on: a group kcp named got through")
	}
}
