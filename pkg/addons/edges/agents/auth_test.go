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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// edgeIdentity is the ServiceAccount of the edge "edge-1" in these tests, and
// the token it presents.
const (
	edgeIdentity      = "system:serviceaccount:default:edges-0123456789abcdef"
	edgeIdentityToken = "aaa.bbb.ccc"

	testCluster         = "11tcw27t4rdtnacy"
	testGroup           = edgesv1alpha1.GroupName
	testVersion         = edgesv1alpha1.Version
	linuxServerResource = edgesv1alpha1.LinuxServerResource
)

// testServer is the agent endpoint over one workspace.
func testServer(workspace *clustertest.Workspace) *Server {
	return New(Options{
		Conns:          tunnel.NewConnManager(),
		Clusters:       workspace,
		HubExternalURL: "https://kcp.example.com",
	})
}

// reviewingWorkspace is a workspace in which edgeIdentityToken authenticates
// as edgeIdentity, and edgeIdentity may hold the tunnel of linuxservers/edge-1
// open and nothing else. It records the access review it was asked.
func reviewingWorkspace(asked *authorizationv1.SubjectAccessReviewSpec, objects ...client.Object) *clustertest.Workspace {
	return clustertest.New(testCluster, clustertest.Reviews{
		Token: func(token string) (authenticationv1.UserInfo, bool) {
			if token != edgeIdentityToken {
				return authenticationv1.UserInfo{}, false
			}
			return authenticationv1.UserInfo{Username: edgeIdentity, Groups: []string{"system:serviceaccounts"}}, true
		},
		Access: func(spec authorizationv1.SubjectAccessReviewSpec) bool {
			if asked != nil {
				*asked = spec
			}
			attrs := spec.ResourceAttributes
			return spec.User == edgeIdentity && attrs.Verb == "create" && attrs.Group == testGroup &&
				attrs.Resource == linuxServerResource && attrs.Subresource == Verb && attrs.Name == "edge-1"
		},
	}, objects...)
}

// A token is whoever kcp says it is, and may do what the workspace's RBAC
// says that identity may: nothing about it is decided here.
func TestAuthorize(t *testing.T) {
	var asked authorizationv1.SubjectAccessReviewSpec
	workspace := reviewingWorkspace(&asked).Client
	check := func(token, name string) error {
		return authorize(t.Context(), workspace, token, "create", testGroup, testVersion, linuxServerResource, Verb, name)
	}

	if err := check(edgeIdentityToken, "edge-1"); err != nil {
		t.Fatalf("the edge's own identity on its own edge: %v", err)
	}
	if asked.User != edgeIdentity || len(asked.Groups) != 1 || asked.ResourceAttributes.Version != testVersion {
		t.Fatalf("the access review asked about %+v / %+v", asked, asked.ResourceAttributes)
	}
	if err := check(edgeIdentityToken, "edge-2"); err == nil {
		t.Fatal("an edge's identity was allowed on another edge")
	}
	if err := check("xxx.yyy.zzz", "edge-1"); err == nil {
		t.Fatal("a token kcp does not know was allowed")
	}
}

// What an agent presents is its edge's join token or its edge's
// ServiceAccount token, and the two never look alike.
func TestIsJWT(t *testing.T) {
	for token, want := range map[string]bool{
		edgeIdentityToken:  true,
		"3f9a1c0d5e7b42a8": false,
		"":                 false,
		"a.b":              false,
		"a.b.c.d":          false,
	} {
		if got := isJWT(token); got != want {
			t.Errorf("isJWT(%q) = %v, want %v", token, got, want)
		}
	}
}

// The agent tunnel lets in the edge's own identity, and only on its own edge:
// a valid token of this workspace that belongs to another edge is refused
// before any connection is upgraded.
func TestAgentTunnelRefusesAnotherEdgesIdentity(t *testing.T) {
	s := testServer(reviewingWorkspace(nil))
	dial := func(name, token string) int {
		req := httptest.NewRequest(http.MethodGet, "/agent/clusters/"+testCluster+"/linuxservers/"+name+"/proxy", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		return rr.Code
	}
	if code := dial("edge-2", edgeIdentityToken); code != http.StatusUnauthorized {
		t.Fatalf("edge-1's identity on edge-2's tunnel: %d, want 401", code)
	}
	if code := dial("edge-1", "xxx.yyy.zzz"); code != http.StatusUnauthorized {
		t.Fatalf("an unknown token: %d, want 401", code)
	}
	// Its own edge: past authentication, refused only because a test recorder
	// is not a connection that can be upgraded.
	if code := dial("edge-1", edgeIdentityToken); code == http.StatusUnauthorized {
		t.Fatalf("the edge's own identity on its own tunnel: %d", code)
	}
	if code := dial("edge-1", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", code)
	}
}

// An agent's durable credential is minted by the add-on and cannot be
// renewed once expired. An edge offline longer than that lifetime returns with
// a credential the add-on refuses and — before this — a join token the
// provider had cleared, so it was locked out until an operator regenerated the
// token by hand. The digest kept beside the cleared plaintext is what lets the
// agent enroll again with the token it already has.
func TestMatchJoinToken(t *testing.T) {
	const token = "bootstrap-token"
	hash := edgesv1alpha1.HashJoinToken(token)

	for _, tc := range []struct {
		name      string
		joinToken string
		hash      string
		presented string
		wantErr   string
	}{
		{name: "plaintext matches before registration", joinToken: token, presented: token},
		{name: "plaintext rejects another token", joinToken: token, presented: "other", wantErr: "mismatch"},
		// The case this fixes: registered, plaintext cleared, agent re-enrolls.
		{name: "hash matches after registration", hash: hash, presented: token},
		{name: "hash rejects another token", hash: hash, presented: "other", wantErr: "mismatch"},
		// A rotated token replaces the hash, so the previous one stops working.
		{name: "rotated hash rejects the previous token", hash: edgesv1alpha1.HashJoinToken("rotated"), presented: token, wantErr: "mismatch"},
		{name: "neither set", wantErr: "has no join token set"},
		{name: "empty presented against a hash", hash: hash, presented: "", wantErr: "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := matchJoinToken(tc.joinToken, tc.hash, tc.presented)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("matchJoinToken = %v, want accepted", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("matchJoinToken = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// The plaintext still wins while it is present, so a pre-registration edge
// whose hash belongs to an older token is not authenticated by that older one.
func TestMatchJoinTokenPrefersThePlaintext(t *testing.T) {
	if err := matchJoinToken("current", edgesv1alpha1.HashJoinToken("previous"), "previous"); err == nil {
		t.Fatal("a stale hash authenticated while a fresh plaintext token was set")
	}
	if err := matchJoinToken("current", edgesv1alpha1.HashJoinToken("previous"), "current"); err != nil {
		t.Fatalf("the current plaintext token was refused: %v", err)
	}
}

func TestHashJoinTokenIsStableAndEmptyForEmpty(t *testing.T) {
	if got := edgesv1alpha1.HashJoinToken(""); got != "" {
		t.Fatalf("HashJoinToken(\"\") = %q, want empty so an unset token cannot match", got)
	}
	a, b := edgesv1alpha1.HashJoinToken("x"), edgesv1alpha1.HashJoinToken("x")
	if a != b || len(a) != 64 {
		t.Fatalf("HashJoinToken not a stable hex sha256: %q / %q", a, b)
	}
}
