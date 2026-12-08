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

package virtualworkspace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"
)

func TestRefuseImpersonation(t *testing.T) {
	allowAll := RefuseImpersonation(authorizer.AuthorizerFunc(func(context.Context, authorizer.Attributes) (authorizer.Decision, string, error) {
		return authorizer.DecisionAllow, "", nil
	}))
	alice := &user.DefaultInfo{Name: "alice", Groups: []string{user.AllAuthenticated}}
	// The legacy verb on every kind the chain asks about, and constrained
	// impersonation's.
	for _, attrs := range []authorizer.AttributesRecord{
		{User: alice, Verb: "impersonate", Resource: "users", Name: "bob"},
		{User: alice, Verb: "impersonate", Resource: "groups", Name: "system:masters"},
		{User: alice, Verb: "impersonate", Resource: "serviceaccounts", Namespace: "default", Name: "default"},
		{User: alice, Verb: "impersonate", Resource: "uids", Name: "1"},
		{User: alice, Verb: "impersonate", APIGroup: "authentication.k8s.io", Resource: "userextras", Subresource: "scopes"},
		{User: alice, Verb: "impersonate:user-info", Resource: "users", Name: "bob"},
		{User: alice, Verb: "impersonate-on:user-info:get", Resource: "users"},
	} {
		if decision, _, _ := allowAll.Authorize(t.Context(), attrs); decision != authorizer.DecisionDeny {
			t.Errorf("%s %s/%s: %v, want denied", attrs.Verb, attrs.Resource, attrs.Subresource, decision)
		}
	}
	for _, verb := range []string{"get", "create", "list"} {
		if decision, _, _ := allowAll.Authorize(t.Context(), authorizer.AttributesRecord{User: alice, Verb: verb, Resource: "users"}); decision != authorizer.DecisionAllow {
			t.Errorf("%s: %v, want what the wrapped authorizer decides", verb, decision)
		}
	}
}

// An add-on's server honours no Impersonate-* header, whatever its virtual
// workspaces would allow: one that admits everybody still does not let
// anybody act as somebody else.
func TestTheServerHonoursNoImpersonation(t *testing.T) {
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := genericapirequest.UserFrom(r.Context())
		_, _ = w.Write([]byte("as " + u.GetName()))
	})
	open := rootapiserver.NamedVirtualWorkspace{
		Name:     "open",
		Patterns: []string{"/open"},
		VirtualWorkspace: &handler.VirtualWorkspace{
			RootPathResolver: framework.RootPathResolverFunc(func(ctx context.Context, match framework.PathMatch) (bool, string, context.Context) {
				return true, "", ctx
			}),
			Authorizer: authorizer.AuthorizerFunc(func(context.Context, authorizer.Attributes) (authorizer.Decision, string, error) {
				return authorizer.DecisionAllow, "", nil
			}),
			ReadyChecker:   framework.ReadyFunc(func() error { return nil }),
			HandlerFactory: func(genericapiserver.CompletedConfig) (http.Handler, error) { return answer, nil },
		},
	}
	server, err := New(Options{Name: "open", ClientCAFile: kcp().CAFile, VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{open}})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	get := func(header http.Header) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/open/x", nil)
		for k, v := range header {
			r.Header[k] = v
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	if code, body := get(nil); code != http.StatusOK || body != "as system:anonymous" {
		t.Fatalf("a plain request: %d %q, want 200 as system:anonymous", code, body)
	}
	for name, header := range map[string]http.Header{
		"a user":           {"Impersonate-User": {"alice"}},
		"a group":          {"Impersonate-User": {"alice"}, "Impersonate-Group": {"system:masters"}},
		"a uid":            {"Impersonate-User": {"alice"}, "Impersonate-Uid": {"1"}},
		"an extra":         {"Impersonate-User": {"alice"}, "Impersonate-Extra-Scopes": {"x"}},
		"a serviceaccount": {"Impersonate-User": {"system:serviceaccount:default:default"}},
	} {
		if code, body := get(header); code != http.StatusForbidden || !strings.Contains(body, "impersonate") {
			t.Errorf("impersonating %s: %d %q, want 403 refusing impersonation", name, code, body)
		}
	}

	// Nor on the add-on's own virtual workspace, for a caller kcp names.
	ws, _ := testServer(t)
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/w1/poke"
	naming := map[string]string{"X-Remote-User": "bob", "X-Remote-Group": "system:authenticated", "Impersonate-User": "alice"}
	if code, got := do(t, ws, http.MethodGet, path, kcpToken, naming); code != http.StatusForbidden {
		t.Fatalf("kcp forwarding bob impersonating alice: %d as %q, want 403", code, got.Caller)
	}
}
