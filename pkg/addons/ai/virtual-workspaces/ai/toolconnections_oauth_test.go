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

package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func callOAuthVerb(t *testing.T, s *Server, name, caller, body string) (int, envelope) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/clusters/ws/apis/ai.railgrid.ai/v1alpha1/toolconnections/"+name+"/oauth", strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: "ws", Group: aiv1alpha1.GroupName, Version: aiv1alpha1.Version, Resource: ToolConnectionsResource, Name: name, Verb: OAuthVerb, KubeVerb: "create",
	})
	if caller != "" {
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
	}
	r = r.WithContext(ctx)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var env envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("oauth %s answered %d with %q, not an envelope", name, w.Code, w.Body.String())
	}
	return w.Code, env
}

func TestToolConnectionOAuthDiscoverAndUserIsolation(t *testing.T) {
	var oauthSrvURL string
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+oauthSrvURL+`/.well-known/oauth-protected-resource", scope="cal.read"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              oauthSrvURL + "/mcp",
				"authorization_servers": []string{oauthSrvURL},
			})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_endpoint":           oauthSrvURL + "/authorize",
				"token_endpoint":                   oauthSrvURL + "/token",
				"registration_endpoint":            oauthSrvURL + "/register",
				"code_challenge_methods_supported": []string{"S256"},
			})
		case "/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "dcr-cal-id"})
		case "/token":
			_ = r.ParseForm()
			code := r.Form.Get("code")
			tok := "tok-for-" + code
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  tok,
				"refresh_token": "ref-for-" + code,
				"expires_in":    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()
	oauthSrvURL = oauthSrv.URL

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = aiv1alpha1.AddToScheme(scheme)
	_ = aischeme.NewScheme()

	userTC := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "gcal", UID: "uid-gcal"},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  oauthSrvURL + "/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeUser,
					AuthorizationEndpoint: oauthSrvURL + "/authorize",
					TokenEndpoint:         oauthSrvURL + "/token",
					ClientID:              "dcr-cal-id",
				},
			},
		},
	}
	wsTC := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "linear", UID: "uid-linear"},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  oauthSrvURL + "/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeWorkspace,
					AuthorizationEndpoint: oauthSrvURL + "/authorize",
					TokenEndpoint:         oauthSrvURL + "/token",
					ClientID:              "dcr-cal-id",
				},
			},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: "linear-token"},
		},
	}
	wsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "linear-token",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{
			"header-x-custom": []byte("keep-me"),
		},
	}

	dc := dynamicfake.NewSimpleDynamicClient(scheme, userTC, wsTC, wsSecret)
	allowUpdate := true
	reviewer := virtualworkspace.NewReviewer(fakeReviews{allow: func(user, verb, name string) bool {
		if verb == "update" && name == "linear" {
			return allowUpdate
		}
		return true
	}})
	srv := New(Options{
		Reviewer:              reviewer,
		Workspaces:            oneWorkspace{client: dc},
		HTTPClient:            oauthSrv.Client(),
		ConsoleURL:            "https://console.example.com",
		AllowPrivateEndpoints: true,
	})

	// 1. Discovery finds endpoints and DCR client ID.
	code, env := callOAuthVerb(t, srv, "new-conn", "alice", `{"input":{"action":"discover","url":"`+oauthSrvURL+`/mcp"}}`)
	if code != http.StatusOK || env.Error != nil {
		t.Fatalf("discover: %d %+v", code, env)
	}
	var discRes OAuthResult
	_ = json.Unmarshal(env.Result, &discRes)
	if discRes.Discovery == nil || !discRes.Discovery.DCRUsed || discRes.Discovery.ClientID != "dcr-cal-id" {
		t.Fatalf("unexpected discovery: %+v", discRes.Discovery)
	}

	// 2. Unauthenticated caller is refused on user-scoped OAuth exchange/status.
	code, env = callOAuthVerb(t, srv, "gcal", "", `{"input":{"action":"status"}}`)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 without caller, got %d %+v", code, env)
	}

	// 3. Alice and Bob each authorize user-scoped gcal without overwriting each other; raw tokens are never returned.
	code, env = callOAuthVerb(t, srv, "gcal", "alice", `{"input":{"action":"exchange","code":"alice","codeVerifier":"v-a"}}`)
	if code != http.StatusOK || strings.Contains(string(env.Result), "tok-for-alice") {
		t.Fatalf("alice exchange failed or leaked token: %d %s", code, env.Result)
	}
	code, env = callOAuthVerb(t, srv, "gcal", "bob", `{"input":{"action":"exchange","code":"bob","codeVerifier":"v-b"}}`)
	if code != http.StatusOK {
		t.Fatalf("bob exchange failed: %d %+v", code, env)
	}

	aliceSec, err := getSecret(context.Background(), dc, aiv1alpha1.UserOAuthSecretName("gcal", "alice"))
	if err != nil || string(aliceSec.Data[aiv1alpha1.SecretKeyToken]) != "tok-for-alice" || aliceSec.Annotations[aiv1alpha1.AnnotationOAuthActor] != "alice" {
		t.Fatalf("unexpected alice secret: %v %+v", err, aliceSec)
	}
	bobSec, err := getSecret(context.Background(), dc, aiv1alpha1.UserOAuthSecretName("gcal", "bob"))
	if err != nil || string(bobSec.Data[aiv1alpha1.SecretKeyToken]) != "tok-for-bob" || bobSec.Annotations[aiv1alpha1.AnnotationOAuthActor] != "bob" {
		t.Fatalf("unexpected bob secret: %v %+v", err, bobSec)
	}

	// Charlie has not signed in yet.
	code, env = callOAuthVerb(t, srv, "gcal", "charlie", `{"input":{"action":"status"}}`)
	var charlieStatus OAuthResult
	_ = json.Unmarshal(env.Result, &charlieStatus)
	if code != http.StatusOK || charlieStatus.Authorized {
		t.Fatalf("charlie should be unauthorized: %d %+v", code, charlieStatus)
	}

	// Alice disconnecting deletes only her secret, leaving Bob authorized.
	code, _ = callOAuthVerb(t, srv, "gcal", "alice", `{"input":{"action":"disconnect"}}`)
	if code != http.StatusOK {
		t.Fatalf("alice disconnect: %d", code)
	}
	if _, err := getSecret(context.Background(), dc, aiv1alpha1.UserOAuthSecretName("gcal", "alice")); err == nil {
		t.Fatal("alice secret should be deleted after disconnect")
	}
	if sec, err := getSecret(context.Background(), dc, aiv1alpha1.UserOAuthSecretName("gcal", "bob")); err != nil || string(sec.Data[aiv1alpha1.SecretKeyToken]) != "tok-for-bob" {
		t.Fatalf("bob secret should remain intact: %v", err)
	}

	// 4. Workspace-scoped OAuth requires update RBAC, writes token to linear-token while preserving header-x-custom, and disconnect clears only OAuth entries.
	allowUpdate = false
	code, env = callOAuthVerb(t, srv, "linear", "bob", `{"input":{"action":"exchange","code":"ws","codeVerifier":"v-ws"}}`)
	if code != http.StatusForbidden || env.Error == nil || env.Error.Code != "forbidden" {
		t.Fatalf("expected 403 without update RBAC, got %d %+v", code, env)
	}
	allowUpdate = true
	code, env = callOAuthVerb(t, srv, "linear", "alice", `{"input":{"action":"exchange","code":"ws","codeVerifier":"v-ws"}}`)
	if code != http.StatusOK {
		t.Fatalf("workspace exchange: %d %+v", code, env)
	}
	linSec, err := getSecret(context.Background(), dc, "linear-token")
	if err != nil || string(linSec.Data[aiv1alpha1.SecretKeyToken]) != "tok-for-ws" || string(linSec.Data["header-x-custom"]) != "keep-me" {
		t.Fatalf("workspace secret mismatch: %v %+v", err, linSec)
	}
	code, _ = callOAuthVerb(t, srv, "linear", "alice", `{"input":{"action":"disconnect"}}`)
	if code != http.StatusOK {
		t.Fatalf("workspace disconnect: %d", code)
	}
	linSec, _ = getSecret(context.Background(), dc, "linear-token")
	if string(linSec.Data[aiv1alpha1.SecretKeyToken]) != "" || string(linSec.Data["header-x-custom"]) != "keep-me" {
		t.Fatalf("workspace disconnect should preserve header secret: %+v", linSec.Data)
	}
	_ = mcpconnect.CallbackName
}

type fakeReviews struct {
	allow func(user, verb, name string) bool
}

func (f fakeReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (f fakeReviews) SubjectAccessReview(_ context.Context, _ string, r *authorizationv1.SubjectAccessReview) error {
	ok := true
	if f.allow != nil && r.Spec.ResourceAttributes != nil {
		ok = f.allow(r.Spec.User, r.Spec.ResourceAttributes.Verb, r.Spec.ResourceAttributes.Name)
	}
	r.Status.Allowed = ok
	return nil
}

func TestToolConnectionOAuthSecurityGuards(t *testing.T) {
	omitRefresh := false
	var tokenHits int
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tokenHits++
		resp := map[string]any{
			"access_token": "tok-" + r.Form.Get("code"),
			"expires_in":   3600,
		}
		if !omitRefresh {
			resp["refresh_token"] = "ref-" + r.Form.Get("code")
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer oauthSrv.Close()

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = aiv1alpha1.AddToScheme(scheme)
	_ = aischeme.NewScheme()

	aliceUserSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      aiv1alpha1.UserOAuthSecretName("gcal", "alice"),
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: "gcal",
				aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
			},
			Annotations: map[string]string{
				aiv1alpha1.AnnotationOAuthActor: "alice",
			},
		},
		Data: map[string][]byte{aiv1alpha1.SecretKeyToken: []byte("alice-secret")},
	}
	foreignSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "foreign-sec",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: "apps"},
		},
		Data: map[string][]byte{"token": []byte("apps-secret")},
	}
	modelProviderSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "openai-key",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
				Kind:       "ModelProvider",
				Name:       "openai",
				UID:        "uid-mp",
			}},
		},
		Data: map[string][]byte{"apiKey": []byte("sk-provider-secret")},
	}

	userTC := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "gcal", UID: "uid-gcal"},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  oauthSrv.URL + "/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeUser,
					AuthorizationEndpoint: oauthSrv.URL + "/authorize",
					TokenEndpoint:         oauthSrv.URL + "/token",
					ClientID:              "cid-gcal",
				},
			},
		},
	}
	hijackUserSecretTC := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "hijack-user", UID: "uid-hijack-user"},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  oauthSrv.URL + "/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeWorkspace,
					AuthorizationEndpoint: oauthSrv.URL + "/authorize",
					TokenEndpoint:         oauthSrv.URL + "/token",
					ClientID:              "cid",
				},
			},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: aliceUserSecret.Name},
		},
	}
	hijackForeignTC := hijackUserSecretTC.DeepCopy()
	hijackForeignTC.Name = "hijack-foreign"
	hijackForeignTC.Spec.SecretRef.Name = "foreign-sec"

	missingClientSecretTC := userTC.DeepCopy()
	missingClientSecretTC.Name = "missing-csec"
	missingClientSecretTC.Spec.Auth.OAuth.ClientSecretKey = "client_secret"
	missingClientSecretTC.Spec.SecretRef = &aiv1alpha1.LocalObjectReference{Name: "does-not-exist"}

	hijackProviderTC := userTC.DeepCopy()
	hijackProviderTC.Name = "hijack-provider"
	hijackProviderTC.Spec.Auth.OAuth.ClientSecretKey = "apiKey"
	hijackProviderTC.Spec.SecretRef = &aiv1alpha1.LocalObjectReference{Name: "openai-key"}

	longName := strings.Repeat("a", 80)
	longUserTC := userTC.DeepCopy()
	longUserTC.Name = longName
	longUserTC.UID = "uid-long"

	dc := dynamicfake.NewSimpleDynamicClient(scheme, aliceUserSecret, foreignSecret, modelProviderSecret, userTC, hijackUserSecretTC, hijackForeignTC, missingClientSecretTC, hijackProviderTC, longUserTC)
	srv := New(Options{
		Reviewer:              virtualworkspace.NewReviewer(fakeReviews{}),
		Workspaces:            oneWorkspace{client: dc},
		HTTPClient:            oauthSrv.Client(),
		ConsoleURL:            "https://console.example.com",
		AllowPrivateEndpoints: true,
	})

	// Cross-user and cross-addon secrets must be refused for status, exchange, and disconnect,
	// without burning the authorization code at the token endpoint.
	for _, conn := range []string{"hijack-user", "hijack-foreign"} {
		if code, _ := callOAuthVerb(t, srv, conn, "bob", `{"input":{"action":"status"}}`); code != http.StatusForbidden {
			t.Fatalf("%s status: expected 403, got %d", conn, code)
		}
		if code, _ := callOAuthVerb(t, srv, conn, "bob", `{"input":{"action":"exchange","code":"c","codeVerifier":"v"}}`); code != http.StatusForbidden {
			t.Fatalf("%s exchange: expected 403, got %d", conn, code)
		}
		if code, _ := callOAuthVerb(t, srv, conn, "bob", `{"input":{"action":"disconnect"}}`); code != http.StatusForbidden {
			t.Fatalf("%s disconnect: expected 403, got %d", conn, code)
		}
	}
	// ModelProvider Secret exfiltration via clientSecretKey must also be blocked without dialing token endpoint.
	if code, _ := callOAuthVerb(t, srv, "hijack-provider", "bob", `{"input":{"action":"exchange","code":"c","codeVerifier":"v"}}`); code != http.StatusForbidden {
		t.Fatalf("hijack-provider exchange: expected 403, got %d", code)
	}
	if tokenHits != 0 {
		t.Fatalf("failed secret ownership checks must not burn auth codes, got %d token hits", tokenHits)
	}

	// Missing clientSecret must fail cleanly instead of silently dropping client_secret.
	if code, env := callOAuthVerb(t, srv, "missing-csec", "alice", `{"input":{"action":"exchange","code":"c","codeVerifier":"v"}}`); code == http.StatusOK || env.Error == nil || env.Error.Code != "secret_unresolved" {
		t.Fatalf("missing clientSecret: expected secret_unresolved, got %d %+v", code, env)
	}

	// >63-char ToolConnection names store valid <=63-char LabelToolConnection + full AnnotationToolConnection.
	if code, env := callOAuthVerb(t, srv, longName, "alice", `{"input":{"action":"exchange","code":"long","codeVerifier":"v-long"}}`); code != http.StatusOK {
		t.Fatalf("long name exchange failed: %d %+v", code, env)
	}
	longSec, err := getSecret(context.Background(), dc, aiv1alpha1.UserOAuthSecretName(longName, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if len(longSec.Labels[aiv1alpha1.LabelToolConnection]) > 63 || aiv1alpha1.SecretToolConnectionName(longSec) != longName {
		t.Fatalf("long secret labels/annotations invalid: labels=%v ann=%v", longSec.Labels, longSec.Annotations)
	}

	// oauthStatus includes server callbackURL and treats expired token with refresh_token as Authorized:false, NeedsReconnect:true.
	expiredSec := aliceUserSecret.DeepCopy()
	expiredSec.Name = aiv1alpha1.UserOAuthSecretName("gcal", "expired-user")
	expiredSec.Annotations[aiv1alpha1.AnnotationOAuthActor] = "expired-user"
	expiredSec.Data[aiv1alpha1.SecretKeyRefreshToken] = []byte("still-here")
	expiredSec.Data[aiv1alpha1.SecretKeyExpiry] = []byte(time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339))
	uObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(expiredSec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dc.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).Create(context.Background(), &unstructured.Unstructured{Object: uObj}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if code, env := callOAuthVerb(t, srv, "gcal", "expired-user", `{"input":{"action":"status"}}`); code != http.StatusOK {
		t.Fatalf("expired status failed: %d %+v", code, env)
	} else {
		var res OAuthResult
		_ = json.Unmarshal(env.Result, &res)
		if res.Authorized || !res.NeedsReconnect || res.CallbackURL != "https://console.example.com/addons/ai/oauth-callback" {
			t.Fatalf("unexpected expired status: %+v", res)
		}
	}

	// Re-authorizing without a new refresh_token must clear the prior refresh_token.
	omitRefresh = true
	if code, env := callOAuthVerb(t, srv, "gcal", "alice", `{"input":{"action":"exchange","code":"second","codeVerifier":"v2"}}`); code != http.StatusOK {
		t.Fatalf("re-auth failed: %d %+v", code, env)
	}
	aliceSec, err := getSecret(context.Background(), dc, aliceUserSecret.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, hasRT := aliceSec.Data[aiv1alpha1.SecretKeyRefreshToken]; hasRT {
		t.Fatalf("stale refresh_token was retained on re-auth without refresh_token")
	}
}

func TestToolConnectionOAuthUnlabeledSecretRBAC(t *testing.T) {
	var tokenHits int
	var capturedClientSecret string
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tokenHits++
		capturedClientSecret = r.Form.Get("client_secret")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-" + r.Form.Get("code"),
			"refresh_token": "ref-" + r.Form.Get("code"),
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = aiv1alpha1.AddToScheme(scheme)
	_ = aischeme.NewScheme()

	unlabeledProviderSecret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "kubectl-openai-key",
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel: aiv1alpha1.Owner,
			},
		},
		Data: map[string][]byte{"apiKey": []byte("sk-kubectl-top-secret")},
	}
	unlabeledBearerSecret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "kubectl-bearer-sec",
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel: aiv1alpha1.Owner,
			},
		},
		Data: map[string][]byte{aiv1alpha1.SecretKeyToken: []byte("bearer-keep-me")},
	}

	wsTC := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-hijack", UID: "uid-ws-hijack"},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  oauthSrv.URL + "/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeWorkspace,
					AuthorizationEndpoint: oauthSrv.URL + "/authorize",
					TokenEndpoint:         oauthSrv.URL + "/token",
					ClientID:              "cid",
				},
			},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: unlabeledProviderSecret.Name},
		},
	}
	wsDisconnectTC := wsTC.DeepCopy()
	wsDisconnectTC.Name = "ws-wipe"
	wsDisconnectTC.UID = "uid-ws-wipe"
	wsDisconnectTC.Spec.SecretRef = &aiv1alpha1.LocalObjectReference{Name: unlabeledBearerSecret.Name}

	dc := dynamicfake.NewSimpleDynamicClient(scheme, unlabeledProviderSecret, unlabeledBearerSecret, wsTC, wsDisconnectTC)
	// alice has toolconnections/update but NO secrets RBAC; admin has both.
	reviewer := virtualworkspace.NewReviewer(fakeReviews{
		allow: func(caller, verb, name string) bool {
			if caller == "admin" {
				return true
			}
			// Deny secrets access while allowing toolconnections/update.
			return name == "ws-hijack" || name == "ws-wipe"
		},
	})
	srv := New(Options{
		Reviewer:              reviewer,
		Workspaces:            oneWorkspace{client: dc},
		HTTPClient:            oauthSrv.Client(),
		ConsoleURL:            "https://console.example.com",
		AllowPrivateEndpoints: true,
	})

	// 1. Alice cannot hijack an unlabeled Secret via workspace OAuth exchange.
	if code, env := callOAuthVerb(t, srv, "ws-hijack", "alice", `{"input":{"action":"exchange","code":"c1","codeVerifier":"v1"}}`); code != http.StatusForbidden {
		t.Fatalf("alice unlabeled exchange: expected 403, got %d %+v", code, env)
	}
	if tokenHits != 0 {
		t.Fatalf("expected 0 token endpoint hits on forbidden unlabeled exchange, got %d", tokenHits)
	}
	secAfterReject, err := getSecret(context.Background(), dc, unlabeledProviderSecret.Name)
	if err != nil {
		t.Fatal(err)
	}
	if aiv1alpha1.SecretToolConnectionName(secAfterReject) != "" || len(secAfterReject.Data[aiv1alpha1.SecretKeyToken]) != 0 {
		t.Fatalf("unlabeled Secret was mutated on rejected exchange: labels=%v ann=%v keys=%v", secAfterReject.Labels, secAfterReject.Annotations, secAfterReject.Data)
	}

	// 2. Alice cannot wipe an unlabeled Secret via workspace OAuth disconnect.
	if code, env := callOAuthVerb(t, srv, "ws-wipe", "alice", `{"input":{"action":"disconnect"}}`); code != http.StatusForbidden {
		t.Fatalf("alice unlabeled disconnect: expected 403, got %d %+v", code, env)
	}
	bearerAfterReject, err := getSecret(context.Background(), dc, unlabeledBearerSecret.Name)
	if err != nil {
		t.Fatal(err)
	}
	if string(bearerAfterReject.Data[aiv1alpha1.SecretKeyToken]) != "bearer-keep-me" {
		t.Fatalf("unlabeled Secret token was wiped on rejected disconnect: %q", bearerAfterReject.Data[aiv1alpha1.SecretKeyToken])
	}

	// 3. Admin with secrets get+update RBAC can exchange against an unlabeled Secret,
	// without stamping LabelToolConnection/AnnotationToolConnection (so Alice still cannot exfiltrate apiKey later).
	if code, env := callOAuthVerb(t, srv, "ws-hijack", "admin", `{"input":{"action":"exchange","code":"ok","codeVerifier":"v2"}}`); code != http.StatusOK {
		t.Fatalf("admin unlabeled exchange failed: %d %+v", code, env)
	}
	secAfterAdmin, err := getSecret(context.Background(), dc, unlabeledProviderSecret.Name)
	if err != nil {
		t.Fatal(err)
	}
	if string(secAfterAdmin.Data[aiv1alpha1.SecretKeyToken]) != "tok-ok" || aiv1alpha1.SecretToolConnectionName(secAfterAdmin) != "" {
		t.Fatalf("admin exchange should store token without claiming unlabeled Secret: labels=%v ann=%v", secAfterAdmin.Labels, secAfterAdmin.Annotations)
	}

	// Re-point ws-hijack to read apiKey as clientSecretKey; Alice must still get 403.
	rawTC, err := dc.Resource(aiv1alpha1.SchemeGroupVersion.WithResource(ToolConnectionsResource)).Get(context.Background(), "ws-hijack", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wsTCUpdated := wsTC.DeepCopy()
	wsTCUpdated.ResourceVersion = rawTC.GetResourceVersion()
	wsTCUpdated.Spec.Auth.OAuth.ClientSecretKey = "apiKey"
	uTC, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(wsTCUpdated)
	_, err = dc.Resource(aiv1alpha1.SchemeGroupVersion.WithResource(ToolConnectionsResource)).Update(context.Background(), &unstructured.Unstructured{Object: uTC}, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if code, env := callOAuthVerb(t, srv, "ws-hijack", "alice", `{"input":{"action":"exchange","code":"steal","codeVerifier":"v3"}}`); code != http.StatusForbidden {
		t.Fatalf("alice should still be forbidden from reading apiKey on unlabeled Secret: got %d %+v", code, env)
	}
	if capturedClientSecret != "" {
		t.Fatalf("attacker received client_secret %q from unlabeled Secret", capturedClientSecret)
	}
}
