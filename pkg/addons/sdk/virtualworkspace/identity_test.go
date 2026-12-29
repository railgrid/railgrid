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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
)

func TestCanonicalExtraConstants(t *testing.T) {
	if ExtraEmail != "railgrid.ai/email" ||
		ExtraUserID != "railgrid.ai/user-id" ||
		ExtraDisplayName != "railgrid.ai/display-name" ||
		ExtraWorkspaceRole != "railgrid.ai/workspace-role" {
		t.Fatalf("unexpected canonical extra constants: %q %q %q %q", ExtraEmail, ExtraUserID, ExtraDisplayName, ExtraWorkspaceRole)
	}
}

func TestCallerIdentityFrom(t *testing.T) {
	t.Run("nil caller", func(t *testing.T) {
		got := CallerIdentityFrom(nil)
		if !reflect.DeepEqual(got, CallerIdentity{}) {
			t.Fatalf("got %+v, want zero CallerIdentity", got)
		}
	})

	t.Run("full verified extras", func(t *testing.T) {
		who := &user.DefaultInfo{
			Name:   "railgrid:alice@example.com",
			UID:    "uid-alice",
			Groups: []string{"system:authenticated", "railgrid:eng"},
			Extra: map[string][]string{
				ExtraEmail:         {"alice@example.com"},
				ExtraUserID:        {"user-alice"},
				ExtraDisplayName:   {"Alice Example"},
				ExtraWorkspaceRole: {"admin"},
			},
		}
		got := CallerIdentityFrom(who)
		want := CallerIdentity{
			Username:         "railgrid:alice@example.com",
			UID:              "uid-alice",
			Email:            "alice@example.com",
			UserID:           "user-alice",
			DisplayName:      "Alice Example",
			WorkspaceRole:    "admin",
			Groups:           []string{"system:authenticated", "railgrid:eng"},
			IsServiceAccount: false,
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		// Mutating returned Groups must not mutate the underlying user.Info.
		got.Groups[0] = "tampered"
		if who.Groups[0] != "system:authenticated" {
			t.Fatal("CallerIdentityFrom aliased user.Info.Groups")
		}
	})

	t.Run("explicit email extra overrides username", func(t *testing.T) {
		who := &user.DefaultInfo{
			Name:  "railgrid:old@example.com",
			Extra: map[string][]string{ExtraEmail: {"  new@example.com  "}},
		}
		if got := CallerIdentityFrom(who).Email; got != "new@example.com" {
			t.Fatalf("email = %q, want new@example.com", got)
		}
	})

	t.Run("oidc username email fallback", func(t *testing.T) {
		who := &user.DefaultInfo{Name: "railgrid:alice@example.com"}
		got := CallerIdentityFrom(who)
		if got.Email != "alice@example.com" || got.IsServiceAccount {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("static token user has no email", func(t *testing.T) {
		who := &user.DefaultInfo{
			Name:  "railgrid:static:0123456789abcdef",
			UID:   "0123456789abcdef",
			Extra: map[string][]string{ExtraUserID: {"static-user-0123456789abcdef"}},
		}
		got := CallerIdentityFrom(who)
		if got.Email != "" || got.IsServiceAccount || got.UserID != "static-user-0123456789abcdef" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("service accounts", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			who  user.Info
		}{
			{"local sa", &user.DefaultInfo{Name: "system:serviceaccount:default:bot"}},
			{"kcp sa", &user.DefaultInfo{Name: "system:kcp:serviceaccount:abc123:default:agents"}},
			{"sa group", &user.DefaultInfo{Name: "railgrid:alice@example.com", Groups: []string{"system:serviceaccounts"}}},
		} {
			got := CallerIdentityFrom(tc.who)
			if !got.IsServiceAccount {
				t.Errorf("%s: IsServiceAccount = false, want true", tc.name)
			}
			if got.Email != "" {
				t.Errorf("%s: Email = %q, want empty for service account", tc.name, got.Email)
			}
		}
	})
}

func TestWithIdentityExtrasPreservesUnrelatedAndDoesNotMutateInput(t *testing.T) {
	orig := &user.DefaultInfo{
		Name:   "railgrid:alice@example.com",
		UID:    "uid-1",
		Groups: []string{"system:authenticated"},
		Extra: map[string][]string{
			"authentication.kcp.io/scopes": {"cluster:team"},
			"Railgrid.AI/Email":            {"stale@example.com"},
		},
	}
	enriched := WithIdentityExtras(orig, IdentityExtras{
		Email:         "alice@example.com",
		UserID:        "user-alice",
		DisplayName:   "Alice",
		WorkspaceRole: "admin",
	})
	if orig.Extra[ExtraEmail] != nil || orig.Extra["Railgrid.AI/Email"][0] != "stale@example.com" {
		t.Fatalf("input user.Info was mutated: %+v", orig.Extra)
	}
	extra := enriched.GetExtra()
	if extra["Railgrid.AI/Email"] != nil {
		t.Fatalf("stale case-variant key was not replaced: %+v", extra)
	}
	if ExtraValue(enriched, ExtraEmail) != "alice@example.com" ||
		ExtraValue(enriched, ExtraUserID) != "user-alice" ||
		ExtraValue(enriched, ExtraDisplayName) != "Alice" ||
		ExtraValue(enriched, ExtraWorkspaceRole) != "admin" {
		t.Fatalf("missing canonical extras: %+v", extra)
	}
	if !reflect.DeepEqual(extra["authentication.kcp.io/scopes"], []string{"cluster:team"}) {
		t.Fatalf("unrelated extra lost: %+v", extra)
	}

	// Clearing WorkspaceRole (or any canonical identity field) removes stale
	// values including case-variant keys so roles never leak across workspaces.
	withCaseVariant := CloneUserInfo(enriched)
	withCaseVariant.Extra["Railgrid.AI/Workspace-Role"] = []string{"admin"}
	cleared := WithIdentityExtras(withCaseVariant, IdentityExtras{
		UserID:        "user-alice",
		DisplayName:   "Alice",
		Email:         "",
		WorkspaceRole: "",
	})
	if ExtraValue(cleared, ExtraWorkspaceRole) != "" {
		t.Fatalf("stale workspace role leaked: %+v", cleared.GetExtra())
	}
	if ExtraValue(cleared, ExtraEmail) != "" {
		t.Fatalf("stale email leaked: %+v", cleared.GetExtra())
	}
	if ExtraValue(cleared, ExtraUserID) != "user-alice" || ExtraValue(cleared, ExtraDisplayName) != "Alice" {
		t.Fatalf("retained fields corrupted: %+v", cleared.GetExtra())
	}
	if !reflect.DeepEqual(cleared.GetExtra()["authentication.kcp.io/scopes"], []string{"cluster:team"}) {
		t.Fatalf("unrelated extra lost after clearing canonical fields: %+v", cleared.GetExtra())
	}
}

func TestServiceAccountCluster(t *testing.T) {
	for _, tc := range []struct {
		name        string
		who         user.Info
		wantCluster string
		wantNS      string
		wantSA      string
		wantOK      bool
	}{
		{
			name:        "kcp cross-cluster sa",
			who:         &user.DefaultInfo{Name: "system:kcp:serviceaccount:11tcw27t4rdtnacy:default:agents"},
			wantCluster: "11tcw27t4rdtnacy", wantNS: "default", wantSA: "agents", wantOK: true,
		},
		{
			name: "local sa with kcp cluster extra",
			who: &user.DefaultInfo{
				Name:  "system:serviceaccount:default:my-token",
				Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"11tcw27t4rdtnacy"}},
			},
			wantCluster: "11tcw27t4rdtnacy", wantNS: "default", wantSA: "my-token", wantOK: true,
		},
		{
			name: "local sa with kube cluster extra",
			who: &user.DefaultInfo{
				Name:  "system:serviceaccount:default:railgrid-addon-server",
				Extra: map[string][]string{"authentication.kubernetes.io/cluster-name": {"addoncluster1"}},
			},
			wantCluster: "addoncluster1", wantNS: "default", wantSA: "railgrid-addon-server", wantOK: true,
		},
		{
			name: "matching both extras",
			who: &user.DefaultInfo{
				Name: "system:serviceaccount:default:agents",
				Extra: map[string][]string{
					"authentication.kcp.io/cluster-name":        {"c1"},
					"authentication.kubernetes.io/cluster-name": {"c1"},
				},
			},
			wantCluster: "c1", wantNS: "default", wantSA: "agents", wantOK: true,
		},
		{
			name: "conflicting extras rejected",
			who: &user.DefaultInfo{
				Name: "system:serviceaccount:default:agents",
				Extra: map[string][]string{
					"authentication.kcp.io/cluster-name":        {"c1"},
					"authentication.kubernetes.io/cluster-name": {"c2"},
				},
			},
		},
		{
			name: "missing cluster extra rejected",
			who:  &user.DefaultInfo{Name: "system:serviceaccount:default:bot"},
		},
		{
			name: "workspace path instead of cluster id rejected",
			who: &user.DefaultInfo{
				Name:  "system:serviceaccount:default:bot",
				Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"root:org:ws"}},
			},
		},
		{
			name: "human user rejected",
			who:  &user.DefaultInfo{Name: "railgrid:alice@example.com"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster, ns, name, ok := ServiceAccountCluster(tc.who)
			if ok != tc.wantOK || cluster != tc.wantCluster || ns != tc.wantNS || name != tc.wantSA {
				t.Fatalf("got (%q, %q, %q, %v), want (%q, %q, %q, %v)",
					cluster, ns, name, ok, tc.wantCluster, tc.wantNS, tc.wantSA, tc.wantOK)
			}
		})
	}
}

type richReviews struct {
	lastSAR *authorizationv1.SubjectAccessReview
}

func (r *richReviews) TokenReview(_ context.Context, cluster string, review *authenticationv1.TokenReview) error {
	if cluster != testCluster || review.Spec.Token != "alice-token" {
		return nil
	}
	review.Status = authenticationv1.TokenReviewStatus{
		Authenticated: true,
		User: authenticationv1.UserInfo{
			Username: "railgrid:alice@example.com",
			UID:      "uid-alice",
			Groups:   []string{"system:authenticated"},
			Extra: map[string]authenticationv1.ExtraValue{
				ExtraEmail:         {"alice@example.com"},
				ExtraUserID:        {"user-alice"},
				ExtraDisplayName:   {"Alice Verified"},
				ExtraWorkspaceRole: {"member"},
			},
		},
	}
	return nil
}

func (r *richReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	r.lastSAR = review.DeepCopy()
	review.Status.Allowed = review.Spec.User == "railgrid:alice@example.com"
	return nil
}

// Verified identity extras arrive either via kcp's vouched X-Remote-Extra-*
// proxy headers or via a verified TokenReview — NEVER from untrusted client
// headers. All X-Remote-* headers are stripped before the handler runs.
func TestCallerIdentityExtrasNeverForgedFromUntrustedHeaders(t *testing.T) {
	reviews := &richReviews{}
	type observed struct {
		Identity      CallerIdentity `json:"identity"`
		RemoteHeaders []string       `json:"remoteHeaders"`
	}
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, _ := CallerFrom(r.Context())
		var leaked []string
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-remote-") {
				leaked = append(leaked, k)
			}
		}
		_ = json.NewEncoder(w).Encode(observed{
			Identity:      CallerIdentityFrom(who),
			RemoteHeaders: leaked,
		})
	})
	srv, err := New(Options{
		Name:         "identity-test",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("identity-test", answer, WorkspacesOptions{
				Group:     testGroup,
				Resources: []string{"mcp"},
				Reviewer:  NewReviewer(reviews),
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/mcp"

	t.Run("kcp vouched proxy headers preserve UID and canonical extras", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		kcp().Vouch(r)
		r.Header.Set("X-Remote-User", "railgrid:alice@example.com")
		r.Header.Set("X-Remote-Uid", "uid-from-kcp")
		r.Header.Set("X-Remote-Group", "system:authenticated")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2femail", "alice@example.com")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2fuser-id", "user-alice")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2fdisplay-name", "Alice Proxy")
		r.Header.Set("X-Remote-Extra-railgrid.ai%2fworkspace-role", "admin")
		r.Header.Set("X-Remote-Extra-authorization.kcp.io%2fwarrant", `{"user":"admin"}`)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var got observed
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Identity.Username != "railgrid:alice@example.com" ||
			got.Identity.UID != "uid-from-kcp" ||
			got.Identity.Email != "alice@example.com" ||
			got.Identity.UserID != "user-alice" ||
			got.Identity.DisplayName != "Alice Proxy" ||
			got.Identity.WorkspaceRole != "admin" {
			t.Fatalf("unexpected identity: %+v", got.Identity)
		}
		if len(got.RemoteHeaders) != 0 {
			t.Fatalf("X-Remote-* headers leaked to handler: %v", got.RemoteHeaders)
		}
		// SubjectAccessReview preserves railgrid.ai/* extras and strips warrant.
		if reviews.lastSAR == nil {
			t.Fatal("expected SAR to be recorded")
		}
		if got := reviews.lastSAR.Spec.Extra[ExtraWorkspaceRole]; !reflect.DeepEqual([]string(got), []string{"admin"}) {
			t.Fatalf("SAR extra %s = %v, want [admin]", ExtraWorkspaceRole, got)
		}
		if _, hasWarrant := reviews.lastSAR.Spec.Extra[WarrantExtra]; hasWarrant {
			t.Fatal("warrant leaked into SAR")
		}
	})

	t.Run("untrusted bearer request ignores and strips forged X-Remote-Extra headers", func(t *testing.T) {
		for _, withRemoteUser := range []bool{true, false} {
			r := httptest.NewRequest(http.MethodPost, path, nil)
			r.Header.Set("Authorization", "Bearer alice-token")
			if withRemoteUser {
				r.Header.Set("X-Remote-User", "railgrid:evil@attacker.com")
			}
			r.Header.Set("X-Remote-Uid", "forged-uid")
			r.Header.Set("X-Remote-Group", "system:masters")
			r.Header.Set("X-Remote-Extra-railgrid.ai%2femail", "evil@attacker.com")
			r.Header.Set("X-Remote-Extra-railgrid.ai%2fuser-id", "user-evil")
			r.Header.Set("X-Remote-Extra-railgrid.ai%2fdisplay-name", "Evil")
			r.Header.Set("X-Remote-Extra-railgrid.ai%2fworkspace-role", "admin")

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Fatalf("withRemoteUser=%v: status = %d, body = %s", withRemoteUser, rec.Code, rec.Body.String())
			}
			var got observed
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Identity.Username != "railgrid:alice@example.com" ||
				got.Identity.UID != "uid-alice" ||
				got.Identity.Email != "alice@example.com" ||
				got.Identity.UserID != "user-alice" ||
				got.Identity.DisplayName != "Alice Verified" ||
				got.Identity.WorkspaceRole != "member" {
				t.Fatalf("withRemoteUser=%v: forged headers polluted identity: %+v", withRemoteUser, got.Identity)
			}
			if len(got.RemoteHeaders) != 0 {
				t.Fatalf("withRemoteUser=%v: X-Remote-* headers leaked to handler: %v", withRemoteUser, got.RemoteHeaders)
			}
		}
	})
}

func TestReviewerAuthenticatePreservesExtrasAndIsolatesCache(t *testing.T) {
	reviewer := NewReviewer(&richReviews{})
	first, err := reviewer.Authenticate(context.Background(), testCluster, "alice-token")
	if err != nil {
		t.Fatal(err)
	}
	if ExtraValue(first, ExtraEmail) != "alice@example.com" || ExtraValue(first, ExtraUserID) != "user-alice" ||
		ExtraValue(first, ExtraDisplayName) != "Alice Verified" || ExtraValue(first, ExtraWorkspaceRole) != "member" {
		t.Fatalf("missing extras on first auth: %+v", first.GetExtra())
	}
	// Mutate returned extras and groups; cached entry must stay intact.
	first.GetExtra()[ExtraWorkspaceRole][0] = "admin"
	first.GetExtra()[ExtraEmail] = []string{"tampered@example.com"}
	first.GetGroups()[0] = "system:masters"

	second, err := reviewer.Authenticate(context.Background(), testCluster, "alice-token")
	if err != nil {
		t.Fatal(err)
	}
	if ExtraValue(second, ExtraWorkspaceRole) != "member" || ExtraValue(second, ExtraEmail) != "alice@example.com" {
		t.Fatalf("cache was mutated: %+v", second.GetExtra())
	}
	if second.GetGroups()[0] != "system:authenticated" {
		t.Fatalf("cached groups were mutated: %v", second.GetGroups())
	}
}

func TestHostedAuthenticationStripsRemoteHeadersOnHubRoutes(t *testing.T) {
	var seenHeaders http.Header
	hub := authenticator.RequestFunc(func(r *http.Request) (*authenticator.Response, bool, error) {
		seenHeaders = r.Header.Clone()
		return &authenticator.Response{User: &user.DefaultInfo{Name: "hub-caller"}}, true, nil
	})
	authn, err := HostedAuthentication(hub, kcp().CAFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users/me", nil)
	r.Header.Set("X-Remote-User", "evil")
	r.Header.Set("X-Remote-Uid", "evil-uid")
	r.Header.Set("X-Remote-Group", "system:masters")
	r.Header.Set("X-Remote-Extra-railgrid.ai%2femail", "evil@attacker.com")
	r.Header.Set("X-Custom", "kept")

	resp, ok, err := authn.AuthenticateRequest(r)
	if err != nil || !ok || resp.User.GetName() != "hub-caller" {
		t.Fatalf("AuthenticateRequest = (%v, %v, %v)", resp, ok, err)
	}
	for k := range seenHeaders {
		if strings.HasPrefix(strings.ToLower(k), "x-remote-") {
			t.Fatalf("X-Remote-* header reached hub authenticator: %s", k)
		}
	}
	if seenHeaders.Get("X-Custom") != "kept" {
		t.Fatalf("unrelated header dropped: %v", seenHeaders)
	}
}
