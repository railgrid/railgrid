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

package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// isolate gives a test its own kubeconfig and state directory.
func isolate(t *testing.T) *Session {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("RAILGRID_HOME", filepath.Join(dir, "home"))
	t.Setenv("RAILGRID_NO_BROWSER", "1")
	t.Setenv(serverEnv, "")
	return &Session{Kubeconfig: filepath.Join(dir, "kubeconfig")}
}

func contexts(t *testing.T, s *Session) *clientcmdapi.Config {
	t.Helper()
	raw, err := clientcmd.LoadFromFile(s.Kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Pointing kubectl into an edge adds a context next to the workspace's; it
// never replaces it. Moving to another workspace drops the edge context,
// which belonged to the one left.
func TestKubectlIntoAnEdgeKeepsTheWorkspace(t *testing.T) {
	s := isolate(t)
	// Someone else's entries are not railgrid's to touch.
	other := clientcmdapi.NewConfig()
	other.Clusters["prod"] = &clientcmdapi.Cluster{Server: "https://prod.example"}
	other.AuthInfos["prod"] = &clientcmdapi.AuthInfo{Token: "prod-token"}
	other.Contexts["prod"] = &clientcmdapi.Context{Cluster: "prod", AuthInfo: "prod"}
	other.CurrentContext = "prod"
	if err := clientcmd.WriteToFile(*other, s.Kubeconfig); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Workspace(); err != ErrNotLoggedIn {
		t.Fatalf("before signing in: %v, want ErrNotLoggedIn", err)
	}

	if err := s.signIn(&clientcmdapi.Cluster{Server: "https://railgrid.example/clusters/aaa"}, &clientcmdapi.AuthInfo{Token: "t"}); err != nil {
		t.Fatal(err)
	}
	ws, err := s.Workspace()
	if err != nil || ws.Server != "https://railgrid.example" || ws.Cluster != "aaa" || ws.Target != "" {
		t.Fatalf("after signing in: %+v, %v", ws, err)
	}
	if got := ws.At("/services/tenancy").Host; got != "https://railgrid.example/services/tenancy" {
		t.Fatalf("a service is reached at %s", got)
	}

	const edge = "apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/prod-eu-1/k8s"
	if err := s.UseTarget(edge); err != nil {
		t.Fatal(err)
	}
	raw := contexts(t, s)
	if raw.CurrentContext != TargetContext || raw.Clusters[TargetContext].Server != "https://railgrid.example/clusters/aaa/"+edge {
		t.Fatalf("kubectl is at %s -> %s", raw.CurrentContext, raw.Clusters[TargetContext].Server)
	}
	if raw.Clusters[WorkspaceContext].Server != "https://railgrid.example/clusters/aaa" || raw.Contexts[TargetContext].AuthInfo != WorkspaceContext {
		t.Fatalf("the workspace context changed: %+v", raw.Clusters[WorkspaceContext])
	}
	// The commands still talk to the workspace, and know where kubectl is.
	ws, _ = s.Workspace()
	config, _ := ws.Config()
	if ws.Target != "prod-eu-1" || config.Host != "https://railgrid.example/clusters/aaa" {
		t.Fatalf("inside an edge the session is %+v at %s", ws, config.Host)
	}

	if err := s.UseWorkspaceContext(); err != nil {
		t.Fatal(err)
	}
	if raw = contexts(t, s); raw.CurrentContext != WorkspaceContext || raw.Contexts[TargetContext] == nil {
		t.Fatalf("back at the workspace: current %s, edge context kept %t", raw.CurrentContext, raw.Contexts[TargetContext] != nil)
	}

	_ = s.UseTarget(edge)
	if err := s.UseWorkspace("bbb"); err != nil {
		t.Fatal(err)
	}
	raw = contexts(t, s)
	if raw.CurrentContext != WorkspaceContext || raw.Clusters[WorkspaceContext].Server != "https://railgrid.example/clusters/bbb" || raw.Contexts[TargetContext] != nil {
		t.Fatalf("after switching workspace: current %s, server %s, edge context kept %t", raw.CurrentContext, raw.Clusters[WorkspaceContext].Server, raw.Contexts[TargetContext] != nil)
	}
	if raw.Contexts["prod"] == nil || raw.AuthInfos["prod"].Token != "prod-token" {
		t.Fatal("someone else's kubeconfig entries were touched")
	}
}

// fakeIssuer is an identity provider that refreshes tokens, each refresh
// token good for one use.
func fakeIssuer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var refreshes atomic.Int32
	current := "r0"
	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"token_endpoint": issuer.URL + "/token"})
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("client_id") != "railgrid" || r.Form.Get("refresh_token") != current {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			n := refreshes.Add(1)
			current = fmt.Sprintf("r%d", n)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "token_type": "bearer", "expires_in": 3600, "refresh_token": current, "id_token": fmt.Sprintf("id%d", n)})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.Close)
	return issuer, &refreshes
}

// A token that is still good is handed out as it is. One about to expire is
// refreshed once, however many commands ask at the same moment, and when the
// provider says no the user is told to sign in again.
func TestTokenIsRefreshedOnce(t *testing.T) {
	isolate(t)
	issuer, refreshes := fakeIssuer(t)
	const server = "https://railgrid.example"
	ctx := context.Background()

	if _, err := currentToken(ctx, server); err != errSignInAgain {
		t.Fatalf("without a session: %v", err)
	}
	save := func(expiresIn time.Duration, refreshToken string) {
		t.Helper()
		if err := saveTokens(server, &tokens{IDToken: "id0", RefreshToken: refreshToken, ExpiresAt: time.Now().Add(expiresIn).Unix(), IssuerURL: issuer.URL, ClientID: "railgrid"}); err != nil {
			t.Fatal(err)
		}
	}
	save(time.Hour, "r0")
	if got, err := currentToken(ctx, server); err != nil || got.IDToken != "id0" || refreshes.Load() != 0 {
		t.Fatalf("a fresh token: %+v, %v, %d refreshes", got, err, refreshes.Load())
	}
	file, _ := tokensFile(server)
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the session file is %v (%v), want 0600", info.Mode().Perm(), err)
	}

	save(10*time.Second, "r0")
	results := make(chan string, 8)
	for range 8 {
		go func() {
			got, err := currentToken(ctx, server)
			if err != nil {
				results <- err.Error()
				return
			}
			results <- got.IDToken
		}()
	}
	for range 8 {
		if got := <-results; got != "id1" {
			t.Fatalf("a command got %q, want the one refreshed token", got)
		}
	}
	if refreshes.Load() != 1 {
		t.Fatalf("%d refreshes for one expiring token", refreshes.Load())
	}

	save(10*time.Second, "used-up")
	if _, err := currentToken(ctx, server); err != errSignInAgain {
		t.Fatalf("a refused refresh: %v, want errSignInAgain", err)
	}
}

// fakeHub is railgrid's sign-in routes: a static token, and a browser flow
// that comes straight back with the answer.
func fakeHub(t *testing.T, oidc bool) *httptest.Server {
	t.Helper()
	var hub *httptest.Server
	answer := func(token string) tenancyv1alpha1.LoginResponse {
		kubeconfig := clientcmdapi.NewConfig()
		kubeconfig.Clusters["ws"] = &clientcmdapi.Cluster{Server: hub.URL + "/clusters/abc123"}
		kubeconfig.AuthInfos["ws"] = &clientcmdapi.AuthInfo{Token: "placeholder"}
		kubeconfig.Contexts["ws"] = &clientcmdapi.Context{Cluster: "ws", AuthInfo: "ws"}
		kubeconfig.CurrentContext = "ws"
		raw, _ := clientcmd.Write(*kubeconfig)
		response := tenancyv1alpha1.LoginResponse{Kubeconfig: raw, Email: "ada@example.com", UserID: "user-1"}
		if token == "" {
			response.IDToken, response.RefreshToken, response.ExpiresAt = "id0", "r0", time.Now().Add(time.Hour).Unix()
			response.IssuerURL, response.ClientID = "https://issuer.example", "railgrid"
		}
		return response
	}
	hub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathAuthConfig:
			_ = json.NewEncoder(w).Encode(map[string]bool{"oidc": oidc})
		case pathTokenLogin:
			var body struct{ Token string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Token != "good" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(answer(body.Token))
		case pathAuthorize:
			query := r.URL.Query()
			if query.Get("s") == "" || len(query.Get("v")) < 43 {
				http.Error(w, "missing session or verifier", http.StatusBadRequest)
				return
			}
			raw, _ := json.Marshal(answer(""))
			http.Redirect(w, r, fmt.Sprintf("http://127.0.0.1:%s/callback?response=%s", query.Get("p"), base64.URLEncoding.EncodeToString(raw)), http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	return hub
}

func TestLoginWithAToken(t *testing.T) {
	s := isolate(t)
	hub := fakeHub(t, false)
	var out bytes.Buffer
	if err := login(context.Background(), &out, s, loginOptions{server: hub.URL, token: "bad"}); err == nil || !strings.Contains(err.Error(), "does not know that token") {
		t.Fatalf("a wrong token: %v", err)
	}
	if err := login(context.Background(), &out, s, loginOptions{server: hub.URL, token: "good"}); err != nil {
		t.Fatal(err)
	}
	raw := contexts(t, s)
	if raw.CurrentContext != WorkspaceContext || raw.Clusters[WorkspaceContext].Server != hub.URL+"/clusters/abc123" || raw.AuthInfos[WorkspaceContext].Token != "good" {
		t.Fatalf("the session is %s at %s", raw.CurrentContext, raw.Clusters[WorkspaceContext].Server)
	}
	if !strings.Contains(out.String(), "Signed in as ada@example.com") {
		t.Fatalf("it said: %s", out.String())
	}
	// Without an identity provider there is no browser to go through.
	if err := login(context.Background(), &out, s, loginOptions{server: hub.URL}); err == nil || !strings.Contains(err.Error(), "--token") {
		t.Fatalf("a browser sign-in where there is none: %v", err)
	}
}

// A browser sign-in leaves the tokens in the session file and a kubeconfig
// that asks this binary for them; the kubeconfig itself holds no token.
func TestLoginThroughTheBrowser(t *testing.T) {
	s := isolate(t)
	hub := fakeHub(t, true)
	out := &addressWatcher{found: make(chan string, 1)}
	done := make(chan error, 1)
	go func() { done <- login(context.Background(), out, s, loginOptions{server: hub.URL}) }()

	// The test is the browser: it opens the address the command printed.
	var address string
	select {
	case address = <-out.found:
	case err := <-done:
		t.Fatalf("the sign-in ended before asking for a browser: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no address to open was printed")
	}
	resp, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(page), "Signed in") {
		t.Fatalf("the browser was shown: %s", page)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	user := contexts(t, s).AuthInfos[WorkspaceContext]
	if user.Token != "" || user.Exec == nil || strings.Join(user.Exec.Args, " ") != "get-token --server="+hub.URL {
		t.Fatalf("the kubeconfig signs in with %+v", user)
	}
	saved, err := loadTokens(hub.URL)
	if err != nil || saved.IDToken != "id0" || saved.RefreshToken != "r0" || saved.IssuerURL != "https://issuer.example" {
		t.Fatalf("the session file holds %+v, %v", saved, err)
	}

	// What kubectl gets from the helper is that token.
	var printed bytes.Buffer
	helper := newGetTokenCommand()
	helper.SetOut(&printed)
	helper.SetArgs([]string{"--server", hub.URL})
	if err := helper.Execute(); err != nil {
		t.Fatal(err)
	}
	var credential struct {
		Kind   string
		Status struct{ Token string }
	}
	if err := json.Unmarshal(printed.Bytes(), &credential); err != nil || credential.Kind != "ExecCredential" || credential.Status.Token != "id0" {
		t.Fatalf("the helper printed %s (%v)", printed.String(), err)
	}
}

// addressWatcher is the command's output, watched for the address to open.
type addressWatcher struct {
	buffer bytes.Buffer
	found  chan string
}

var authorizeAddress = regexp.MustCompile(`http://\S+`)

func (w *addressWatcher) Write(p []byte) (int, error) {
	w.buffer.Write(p)
	if address := authorizeAddress.FindString(w.buffer.String()); address != "" && strings.Contains(w.buffer.String(), address+"\n") {
		select {
		case w.found <- address:
		default:
		}
	}
	return len(p), nil
}

// The picker starts where things are now, moves and filters, and never
// leaves its list.
func TestPicker(t *testing.T) {
	p := newPicker("Point kubectl at", []choice{
		{title: "Acme / build", detail: "workspace"},
		{title: "Personal / default", detail: "workspace"},
		{title: "prod-eu-1", indent: true, detail: "Kubernetes edge · Connected", current: true},
		{title: "prod-us-1", indent: true, detail: "Kubernetes edge · Disconnected"},
	})
	if p.cursor != 2 {
		t.Fatalf("it starts at %d, want the current choice", p.cursor)
	}
	press := func(input string) (int, bool) { return p.press(readKey([]byte(input))) }
	for range 5 {
		press("\x1b[B")
	}
	if p.cursor != 3 {
		t.Fatalf("down past the end left the cursor at %d", p.cursor)
	}
	for range 9 {
		press("\x1b[A")
	}
	if chosen, done := press("\r"); !done || chosen != 0 {
		t.Fatalf("enter at the top chose %d (done %t)", chosen, done)
	}

	// Typing filters on what a line says, and what it is.
	for _, r := range "disconn" {
		press(string(r))
	}
	if len(p.shown) != 1 || p.choices[p.shown[0]].title != "prod-us-1" {
		t.Fatalf("filtered to %v", p.shown)
	}
	if chosen, done := press("\r"); !done || chosen != 3 {
		t.Fatalf("enter on the one match chose %d", chosen)
	}
	press("zzz")
	if chosen, done := press("\r"); done || chosen != -1 {
		t.Fatalf("enter with nothing matching chose %d (done %t)", chosen, done)
	}
	if !strings.Contains(strings.Join(p.lines(), "\n"), "nothing matches") {
		t.Fatal("an empty list does not say so")
	}
	for range 10 {
		press("\x7f")
	}
	if p.filter != "" || len(p.shown) != 4 {
		t.Fatalf("backspace left filter %q and %d choices", p.filter, len(p.shown))
	}
	if chosen, done := press("\x1b"); !done || chosen != -1 {
		t.Fatalf("esc: chose %d, done %t", chosen, done)
	}
	// Keys the picker has no use for change nothing.
	if k, _ := readKey([]byte("\x1b[C")); k != keyNone {
		t.Fatalf("right arrow was read as %d", k)
	}
	drawn := strings.Join(p.lines(), "\n")
	if !strings.Contains(drawn, "prod-eu-1") || !strings.Contains(drawn, "Connected · current") {
		t.Fatalf("drawn as:\n%s", drawn)
	}
}
