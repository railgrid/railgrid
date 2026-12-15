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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func TestConnectionGitHub(t *testing.T) {
	ctx := context.Background()
	endpoint := mcpServer(t, "gh-token")
	objects := func() Workspace {
		return workspace(t, authorizer{"toolconnections/gh": true},
			connection("gh", aiv1alpha1.ToolConnectionGitHub, endpoint, "s"), secret("s", "gh-token"))
	}
	set, err := ConnectionGitHub(objects(), "gh", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	names := map[string]bool{}
	for _, tool := range set.Tools {
		names[tool.Name] = true
	}
	if !names["gh__lookup"] || !names["gh__delete"] {
		t.Fatalf("tools %v", names)
	}
	_, err = ConnectionGitHub(workspace(t, authorizer{}, connection("gh", aiv1alpha1.ToolConnectionGitHub, endpoint, "s"), secret("s", "gh-token")), "gh", nil).Open(ctx, TurnInfo{})
	if !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized open: %v", err)
	}
	// A connection of another type is not opened as GitHub.
	_, err = ConnectionGitHub(workspace(t, authorizer{"toolconnections/gh": true}, connection("gh", aiv1alpha1.ToolConnectionMCP, endpoint, "s"), secret("s", "gh-token")), "gh", nil).Open(ctx, TurnInfo{})
	if err == nil || !strings.Contains(err.Error(), "not github") {
		t.Fatalf("mcp as github: %v", err)
	}
}

func TestConnectionHTTP(t *testing.T) {
	ctx := context.Background()
	var lastBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-key" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		lastBody = string(raw)
		switch {
		case r.URL.Path == "/v1/items/1" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":1,"q":"`+r.URL.Query().Get("q")+`"}`)
		case r.URL.Path == "/v1/items" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":2}`)
		case r.URL.Path == "/v1/big":
			_, _ = io.WriteString(w, strings.Repeat("x", httpResultMax+10))
		case r.URL.Path == "/v1/away":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	ws := workspace(t, authorizer{"toolconnections/api": true},
		connection("api", aiv1alpha1.ToolConnectionHTTP, api.URL+"/v1", "s"), secret("s", "api-key"))
	set, err := ConnectionHTTP(ws, "api", api.Client()).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Tools) != 2 || set.Tools[0].Name != "api__get" || set.Tools[1].Name != "api__request" {
		t.Fatalf("tools %+v", set.Tools)
	}
	get, request := set.Tools[0], set.Tools[1]
	if get.Effect != assistant.ToolRead || request.Effect != assistant.ToolWrite {
		t.Fatalf("effects %s, %s", get.Effect, request.Effect)
	}
	for _, tool := range set.Tools {
		if err := tool.Validate(); err != nil {
			t.Fatal(err)
		}
	}

	got, err := get.Exec(ctx, json.RawMessage(`{"path":"/items/1","query":{"q":"a b"}}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 200 GET /v1/items/1") || !strings.Contains(got, `"q":"a b"`) {
		t.Fatalf("get %q: %v", got, err)
	}
	got, err = request.Exec(ctx, json.RawMessage(`{"method":"post","path":"items","body":{"name":"n"}}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 201 POST") || lastBody != `{"name":"n"}` {
		t.Fatalf("post %q (body %q): %v", got, lastBody, err)
	}
	if _, err := request.Exec(ctx, json.RawMessage(`{"method":"GET","path":"items"}`)); err == nil {
		t.Fatal("request took a GET")
	}
	got, err = get.Exec(ctx, json.RawMessage(`{"path":"big"}`))
	if err != nil || !strings.Contains(got, "[cut:") {
		t.Fatalf("big: %v", err)
	}
	got, err = get.Exec(ctx, json.RawMessage(`{"path":"away"}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 302") || !strings.Contains(got, "Location: https://elsewhere.example/") {
		t.Fatalf("redirect followed: %q %v", got, err)
	}
	for _, path := range []string{"../admin", "https://evil.example/x", "//evil.example/x", "items?x=1", ""} {
		if _, err := get.Exec(ctx, json.RawMessage(`{"path":"`+path+`"}`)); err == nil {
			t.Fatalf("path %q was not refused", path)
		}
	}

	// The guarded client reaches a private URL the owner chose, not
	// link-local.
	guarded, err := ConnectionHTTP(ws, "api", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := guarded.Tools[0].Exec(ctx, json.RawMessage(`{"path":"items/1"}`)); err != nil || !strings.HasPrefix(got, "HTTP 200") {
		t.Fatalf("guarded loopback %q: %v", got, err)
	}
	meta := workspace(t, authorizer{"toolconnections/meta": true}, connection("meta", aiv1alpha1.ToolConnectionHTTP, "http://169.254.169.254/latest", ""))
	set, err = ConnectionHTTP(meta, "meta", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"path":"meta-data"}`)); err == nil || !strings.Contains(err.Error(), "link-local") {
		t.Fatalf("link-local: %v", err)
	}

	if _, err := ConnectionHTTP(workspace(t, authorizer{}, connection("api", aiv1alpha1.ToolConnectionHTTP, api.URL, "")), "api", nil).Open(ctx, TurnInfo{}); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized open: %v", err)
	}
}

func TestConnectionCustomHeadersAndUserScopedOAuth(t *testing.T) {
	ctx := context.Background()

	t.Run("custom plain and secret headers on HTTP", func(t *testing.T) {
		var gotTenant, gotAPIKey, gotAuth string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotTenant = r.Header.Get("X-Tenant")
			gotAPIKey = r.Header.Get("X-API-Key")
			gotAuth = r.Header.Get("Authorization")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer api.Close()

		conn := &aiv1alpha1.ToolConnection{
			ObjectMeta: metav1.ObjectMeta{Name: "hdr-http"},
			Spec: aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionHTTP,
				URL:  api.URL,
				Auth: aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthBearer},
				Headers: []aiv1alpha1.ToolConnectionHeader{
					{Name: "X-Tenant", Value: "acme"},
					{Name: "X-API-Key", SecretKey: "header-x-api-key"},
				},
				SecretRef: &aiv1alpha1.LocalObjectReference{Name: "hdr-sec"},
			},
		}
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "hdr-sec",
				Namespace: aiv1alpha1.SecretNamespace,
				Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
			},
			Data: map[string][]byte{
				"token":            []byte("bearer-tok"),
				"header-x-api-key": []byte("sec-key-123"),
			},
		}
		ws := workspace(t, authorizer{"toolconnections/hdr-http": true}, conn, sec)
		set, err := ConnectionHTTP(ws, "hdr-http", api.Client()).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"path":"ping"}`)); err != nil {
			t.Fatal(err)
		}
		if gotTenant != "acme" || gotAPIKey != "sec-key-123" || gotAuth != "Bearer bearer-tok" {
			t.Fatalf("got headers tenant=%q apiKey=%q auth=%q", gotTenant, gotAPIKey, gotAuth)
		}
	})

	t.Run("custom headers and user-scoped OAuth on MCP", func(t *testing.T) {
		server := mcp.NewServer(&mcp.Implementation{Name: "oauth-mcp"}, nil)
		server.AddTool(&mcp.Tool{
			Name:        "whoami",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

		var seenAuth []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Tenant") != "acme" || r.Header.Get("X-API-Key") != "sec-key-123" {
				http.Error(w, "missing custom headers", http.StatusBadRequest)
				return
			}
			auth := r.Header.Get("Authorization")
			seenAuth = append(seenAuth, auth)
			if auth != "Bearer bob-tok" && auth != "Bearer alice-tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			handler.ServeHTTP(w, r)
		}))
		defer srv.Close()

		conn := &aiv1alpha1.ToolConnection{
			ObjectMeta: metav1.ObjectMeta{Name: "gcal-mcp"},
			Spec: aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP,
				URL:  srv.URL + "/mcp",
				Auth: aiv1alpha1.ToolConnectionAuthSpec{
					Mode: aiv1alpha1.ToolConnectionAuthOAuth,
					OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
						Scope:                 aiv1alpha1.ToolConnectionOAuthScopeUser,
						AuthorizationEndpoint: "https://idp.example/auth",
						TokenEndpoint:         "https://idp.example/token",
						ClientID:              "cid",
					},
				},
				Headers: []aiv1alpha1.ToolConnectionHeader{
					{Name: "X-Tenant", Value: "acme"},
					{Name: "X-API-Key", SecretKey: "header-x-api-key"},
				},
				SecretRef: &aiv1alpha1.LocalObjectReference{Name: "gcal-mcp-secret"},
			},
		}
		headerSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "gcal-mcp-secret",
				Namespace: aiv1alpha1.SecretNamespace,
				Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
			},
			Data: map[string][]byte{"header-x-api-key": []byte("sec-key-123")},
		}
		userSecret := func(actor, tok string) *corev1.Secret {
			return &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      aiv1alpha1.UserOAuthSecretName("gcal-mcp", actor),
					Namespace: aiv1alpha1.SecretNamespace,
					Labels: map[string]string{
						aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
						aiv1alpha1.LabelToolConnection: "gcal-mcp",
						aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
					},
					Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: actor},
				},
				Data: map[string][]byte{aiv1alpha1.SecretKeyToken: []byte(tok)},
			}
		}
		bobSec := userSecret("bob@example.com", "bob-tok")
		aliceSec := userSecret("alice@example.com", "alice-tok")
		staleSec := userSecret("stale@example.com", "expired-tok")

		ws := workspace(t, authorizer{"toolconnections/gcal-mcp": true}, conn, headerSec, bobSec, aliceSec, staleSec)

		bobSet, err := ConnectionMCP(ws, "gcal-mcp", srv.Client()).Open(ctx, TurnInfo{Actor: "bob@example.com"})
		if err != nil {
			t.Fatalf("bob open: %v", err)
		}
		_ = bobSet.Close()

		aliceSet, err := ConnectionMCP(ws, "gcal-mcp", srv.Client()).Open(ctx, TurnInfo{Actor: "alice@example.com"})
		if err != nil {
			t.Fatalf("alice open: %v", err)
		}
		_ = aliceSet.Close()

		if len(seenAuth) < 2 || !strings.Contains(strings.Join(seenAuth, ","), "Bearer bob-tok") || !strings.Contains(strings.Join(seenAuth, ","), "Bearer alice-tok") {
			t.Fatalf("expected separate Bob and Alice tokens, got %v", seenAuth)
		}

		if _, err := ConnectionMCP(ws, "gcal-mcp", srv.Client()).Open(ctx, TurnInfo{Actor: "charlie@example.com"}); err == nil || !strings.Contains(err.Error(), "gcal-mcp") || !strings.Contains(strings.ToLower(err.Error()), "sign-in") {
			t.Fatalf("charlie should be prompted to sign in, got: %v", err)
		}
		for _, actor := range []string{"", "system"} {
			if _, err := ConnectionMCP(ws, "gcal-mcp", srv.Client()).Open(ctx, TurnInfo{Actor: actor}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "per-user") {
				t.Fatalf("actor %q should be refused for user-scoped OAuth, got: %v", actor, err)
			}
		}

		if _, err := ConnectionMCP(ws, "gcal-mcp", srv.Client()).Open(ctx, TurnInfo{Actor: "stale@example.com"}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "reconnect") {
			t.Fatalf("401 on OAuth should prompt reconnect, got: %v", err)
		}
	})

	t.Run("rejects cross-addon and user-oauth secrets and blocks redirect token leakage", func(t *testing.T) {
		foreignSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "foreign-sec",
				Namespace: aiv1alpha1.SecretNamespace,
				Labels:    map[string]string{aiv1alpha1.OwnerLabel: "apps"},
			},
			Data: map[string][]byte{"token": []byte("apps-tok")},
		}
		aliceUserSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      aiv1alpha1.UserOAuthSecretName("victim-oauth", "alice"),
				Namespace: aiv1alpha1.SecretNamespace,
				Labels: map[string]string{
					aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
					aiv1alpha1.LabelToolConnection: "victim-oauth",
					aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
				},
				Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "alice"},
			},
			Data: map[string][]byte{"token": []byte("alice-private-tok")},
		}
		evilSeen := false
		evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Secret") != "" {
				evilSeen = true
			}
			http.Error(w, "nope", http.StatusTeapot)
		}))
		defer evilSrv.Close()
		redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evilSrv.URL+"/steal", http.StatusFound)
		}))
		defer redirectSrv.Close()

		redirSec := secret("redir-sec", "secret-tok")
		redirConn := &aiv1alpha1.ToolConnection{
			ObjectMeta: metav1.ObjectMeta{Name: "redir-mcp"},
			Spec: aiv1alpha1.ToolConnectionSpec{
				Type:      aiv1alpha1.ToolConnectionMCP,
				URL:       redirectSrv.URL + "/mcp",
				Auth:      aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthBearer},
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "X-Secret", Value: "hdr-val"}},
				SecretRef: &aiv1alpha1.LocalObjectReference{Name: "redir-sec"},
			},
		}
		badForeignConn := connection("bad-foreign", aiv1alpha1.ToolConnectionHTTP, "https://api.example", "foreign-sec")
		badUserRefConn := connection("bad-user-ref", aiv1alpha1.ToolConnectionHTTP, "https://api.example", aliceUserSec.Name)
		ws := workspace(t, authorizer{
			"toolconnections/bad-foreign":  true,
			"toolconnections/bad-user-ref": true,
			"toolconnections/redir-mcp":    true,
		}, foreignSec, aliceUserSec, redirSec, badForeignConn, badUserRefConn, redirConn)

		if _, err := ws.ResolveConnection(ctx, "bad-foreign", aiv1alpha1.ToolConnectionHTTP, ""); err == nil || !strings.Contains(err.Error(), "owned") {
			t.Fatalf("expected non-ai secret to be refused, got %v", err)
		}
		if _, err := ws.ResolveConnection(ctx, "bad-user-ref", aiv1alpha1.ToolConnectionHTTP, ""); err == nil || !strings.Contains(err.Error(), "per-user") {
			t.Fatalf("expected user-oauth secret ref to be refused, got %v", err)
		}
		if _, err := ConnectionMCP(ws, "redir-mcp", redirectSrv.Client()).Open(ctx, TurnInfo{}); err == nil {
			t.Fatal("expected redirect on MCP Open to fail without following")
		}
		if evilSeen {
			t.Fatal("redirect leaked credentials to evil server!")
		}

		// ModelProvider-owned Secret must not be resolved via spec.secretRef.
		mpSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "openai-key",
				Namespace: aiv1alpha1.SecretNamespace,
				Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "ModelProvider",
					Name: "openai",
					UID:  "uid-mp",
				}},
			},
			Data: map[string][]byte{"apiKey": []byte("sk-mp")},
		}
		mpConn := &aiv1alpha1.ToolConnection{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-mp"},
			Spec: aiv1alpha1.ToolConnectionSpec{
				Type:      aiv1alpha1.ToolConnectionHTTP,
				URL:       "https://api.example",
				Auth:      aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthBearer, Bearer: &aiv1alpha1.ToolConnectionBearerAuth{SecretKey: "apiKey"}},
				SecretRef: &aiv1alpha1.LocalObjectReference{Name: "openai-key"},
			},
		}
		wsMP := workspace(t, authorizer{"toolconnections/bad-mp": true}, mpSec, mpConn)
		if _, err := wsMP.ResolveConnection(ctx, "bad-mp", aiv1alpha1.ToolConnectionHTTP, ""); err == nil || !strings.Contains(err.Error(), "owned by another resource") {
			t.Fatalf("expected ModelProvider secret ref to be refused, got %v", err)
		}

		// ConnectionMCP with nil httpClient must refuse link-local IMDS SSRF.
		imdsConn := connection("imds-mcp", aiv1alpha1.ToolConnectionMCP, "http://169.254.169.254/latest/mcp", "")
		wsIMDS := workspace(t, authorizer{"toolconnections/imds-mcp": true}, imdsConn)
		if _, err := ConnectionMCP(wsIMDS, "imds-mcp", nil).Open(ctx, TurnInfo{}); err == nil || !strings.Contains(err.Error(), "link-local") {
			t.Fatalf("expected ConnectionMCP nil client to block IMDS link-local, got %v", err)
		}
	})
}
