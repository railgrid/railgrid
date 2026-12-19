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

package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"
)

func TestConfigValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg     Config
		wantErr bool
	}{
		"default":                 {cfg: Config{}},
		"own backend":             {cfg: Config{URL: "https://telemetry.example.com", WebsiteID: "w"}},
		"trailing slash":          {cfg: Config{URL: "https://telemetry.example.com/", WebsiteID: "w"}},
		"url without website":     {cfg: Config{URL: "https://telemetry.example.com"}, wantErr: true},
		"website without url":     {cfg: Config{WebsiteID: "w"}, wantErr: true},
		"website with whitespace": {cfg: Config{URL: "https://telemetry.example.com", WebsiteID: "w 1"}, wantErr: true},
		"not an http url":         {cfg: Config{URL: "telemetry.example.com", WebsiteID: "w"}, wantErr: true},
		"scheme that is not http": {cfg: Config{URL: "file:///etc/passwd", WebsiteID: "w"}, wantErr: true},
		"url with userinfo":       {cfg: Config{URL: "https://user:pass@telemetry.example.com", WebsiteID: "w"}, wantErr: true},
		"url with subpath":        {cfg: Config{URL: "https://telemetry.example.com/path", WebsiteID: "w"}, wantErr: true},
		"url with query":          {cfg: Config{URL: "https://telemetry.example.com?a=1", WebsiteID: "w"}, wantErr: true},
		"url with fragment":       {cfg: Config{URL: "https://telemetry.example.com#frag", WebsiteID: "w"}, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.cfg.Validate(); (err != nil) != tc.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestConfigResolution(t *testing.T) {
	if _, ok := (Config{Version: "dev"}).Console(); ok {
		t.Error("dev build must not report console events to the built-in destination")
	}
	if _, ok := (Config{Version: "dev"}).Instances(); ok {
		t.Error("dev build must not report instance heartbeat to the built-in destination")
	}
	if _, ok := (Config{Version: "v0.4.6", Disabled: true}).Console(); ok {
		t.Error("disabled telemetry must return no console destination")
	}
	if _, ok := (Config{Version: "v0.4.6", Disabled: true}).Instances(); ok {
		t.Error("disabled telemetry must return no instance destination")
	}
	if d, ok := (Config{Version: "v0.4.6"}).Console(); !ok || !d.Anonymous || d.URL != BuiltinURL || d.WebsiteID != BuiltinConsoleWebsiteID {
		t.Errorf("release console destination = %+v, %v", d, ok)
	}
	if d, ok := (Config{Version: "v0.4.6"}).Instances(); !ok || !d.Anonymous || d.URL != BuiltinURL || d.WebsiteID != BuiltinInstancesWebsiteID {
		t.Errorf("release instance destination = %+v, %v", d, ok)
	}
	if _, ok := (Config{Version: "v0.4.6", InstanceReportDisabled: true}).Instances(); ok {
		t.Error("instanceReportDisabled must disable instances")
	}
	if d, ok := (Config{Version: "v0.4.6", URL: "https://t.example", WebsiteID: "site-1", Hostname: "console.example"}).Console(); !ok || d.Anonymous || d.URL != "https://t.example" || d.WebsiteID != "site-1" || d.Hostname != "console.example" {
		t.Errorf("custom console destination = %+v, %v", d, ok)
	}
	// Custom console backend does not suppress the built-in instance report on a release build.
	if d, ok := (Config{Version: "v0.4.6", URL: "https://t.example", WebsiteID: "site-1"}).Instances(); !ok || !d.Anonymous {
		t.Errorf("release instance destination with custom console = %+v, %v", d, ok)
	}
}

func TestSanitize(t *testing.T) {
	for name, tc := range map[string]struct {
		in   Event
		want Event
		ok   bool
	}{
		"page": {
			in:   Event{Type: "page", Name: "addon", Route: "/:orgID/:workspaceID/addons/agents"},
			want: Event{Type: "page", Name: "addon", Route: "/:orgID/:workspaceID/addons/agents"},
			ok:   true,
		},
		"optional fields that fail are dropped, the event survives": {
			in: Event{
				Type: "event", Name: "bind_addon", Route: "/:orgID/:workspaceID/addons",
				Props:    map[string]string{"placement": "card", "Bad Key": "x", "long": strings.Repeat("a", 101), "multi": "a\nb", "empty": ""},
				Referrer: "javascript:alert(1)", Screen: "wide", Language: "en US",
			},
			want: Event{Type: "event", Name: "bind_addon", Route: "/:orgID/:workspaceID/addons", Props: map[string]string{"placement": "card"}},
			ok:   true,
		},
		"referrer keeps the origin only": {
			in:   Event{Type: "page", Name: "dashboard", Route: "/:orgID/:workspaceID", Referrer: "https://railgrid.ai/pricing/?utm_source=x#plans", Screen: "1440x900", Language: "en-GB"},
			want: Event{Type: "page", Name: "dashboard", Route: "/:orgID/:workspaceID", Referrer: "https://railgrid.ai", Screen: "1440x900", Language: "en-GB"},
			ok:   true,
		},
		"unknown type":             {in: Event{Type: "identify", Name: "x", Route: "/"}},
		"name with spaces":         {in: Event{Type: "event", Name: "Create Workspace", Route: "/"}},
		"route with a query":       {in: Event{Type: "page", Name: "dashboard", Route: "/a?token=secret"}},
		"route that is not a path": {in: Event{Type: "page", Name: "dashboard", Route: "https://evil.example/"}},
		"route too long":           {in: Event{Type: "page", Name: "dashboard", Route: "/" + strings.Repeat("a", maxRouteBytes)}},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := sanitize(tc.in)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

type recordingSink struct{ got chan queued }

func (s recordingSink) Send(_ context.Context, client Client, event Event) error {
	s.got <- queued{client: client, event: event}
	return nil
}

func TestRelayQueuesValidEventsWithTheBrowsersIdentity(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 4)}
	relay := NewRelay(sink, func(*http.Request) string { return "203.0.113.7" })
	go relay.Run(t.Context())

	req := httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(
		`{"events":[{"type":"page","name":"dashboard","route":"/:orgID/:workspaceID"},{"type":"nope","name":"x","route":"/"}]}`))
	req.Header.Set("User-Agent", "Mozilla/5.0 test")
	rec := httptest.NewRecorder()
	relay.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	select {
	case q := <-sink.got:
		want := queued{client: Client{IP: "203.0.113.7", UserAgent: "Mozilla/5.0 test"}, event: Event{Type: "page", Name: "dashboard", Route: "/:orgID/:workspaceID"}}
		if !reflect.DeepEqual(q, want) {
			t.Errorf("got %+v\nwant %+v", q, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event was not delivered")
	}
	select {
	case q := <-sink.got:
		t.Fatalf("invalid event was delivered: %+v", q)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRelayWithRequestAndRecord(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 4)}
	relay := NewRelay(sink, func(*http.Request) string { return "198.51.100.4" })
	go relay.Run(t.Context())

	// WithRequest propagates client IP and UA into context.
	h := WithRequest(func(*http.Request) string { return "198.51.100.4" }, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		relay.Record(r.Context(), "organization_created", nil)
	}))
	req := httptest.NewRequest(http.MethodPost, "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 console")
	h.ServeHTTP(httptest.NewRecorder(), req)

	select {
	case q := <-sink.got:
		want := queued{
			client: Client{IP: "198.51.100.4", UserAgent: "Mozilla/5.0 console"},
			event:  Event{Type: "event", Name: "organization_created", Route: "/hub"},
		}
		if !reflect.DeepEqual(q, want) {
			t.Errorf("got %+v\nwant %+v", q, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server event was not delivered")
	}

	// Non-browser UA from CLI/API callers is normalized so Umami does not discard it as a bot.
	cliCtx := context.WithValue(context.Background(), clientContextKey{}, Client{IP: "198.51.100.5", UserAgent: "Go-http-client/2.0"})
	relay.Record(cliCtx, "addon_bound", map[string]string{"addon": "edges"})
	select {
	case q := <-sink.got:
		want := queued{
			client: Client{IP: "198.51.100.5", UserAgent: defaultHubUserAgent},
			event:  Event{Type: "event", Name: "addon_bound", Route: "/hub", Props: map[string]string{"addon": "edges"}},
		}
		if !reflect.DeepEqual(q, want) {
			t.Errorf("cli got %+v\nwant %+v", q, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cli server event was not delivered")
	}

	// Missing context falls back to browser-shaped hub UA.
	relay.Record(context.Background(), "workspace_created", nil)
	select {
	case q := <-sink.got:
		want := queued{
			client: Client{UserAgent: defaultHubUserAgent},
			event:  Event{Type: "event", Name: "workspace_created", Route: "/hub"},
		}
		if !reflect.DeepEqual(q, want) {
			t.Errorf("fallback got %+v\nwant %+v", q, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fallback server event was not delivered")
	}

	// Nil *Relay is a safe no-op.
	var nilRelay *Relay
	nilRelay.Record(context.Background(), "user_signed_up", map[string]string{"method": "oidc"})
}

func TestPublicEventAllowlistAndRateLimit(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 8)}
	relay := NewRelay(sink, func(*http.Request) string { return "203.0.113.9" })
	go relay.Run(t.Context())

	handler := relay.PublicHandler(func(ip string) bool { return ip == "203.0.113.9" })
	body := `{"events":[
		{"type":"page","name":"login","route":"/login","props":{"x":"y"}},
		{"type":"page","name":"dashboard","route":"/:orgID/:workspaceID"},
		{"type":"event","name":"sign_in","route":"/login","props":{"method":"oidc","evil":"drop"}},
		{"type":"event","name":"create_workspace","route":"/login"}
	]}`
	req := httptest.NewRequest(http.MethodPost, PathPublic, strings.NewReader(body))
	req.Header.Set("User-Agent", "Mozilla/5.0 test")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	wants := []Event{
		{Type: "page", Name: "login", Route: "/login"},
		{Type: "event", Name: "sign_in", Route: "/login", Props: map[string]string{"method": "oidc"}},
	}
	for i, want := range wants {
		select {
		case q := <-sink.got:
			if !reflect.DeepEqual(q.event, want) {
				t.Errorf("event %d got %+v, want %+v", i, q.event, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("event %d not delivered", i)
		}
	}
	select {
	case q := <-sink.got:
		t.Fatalf("disallowed public event was delivered: %+v", q)
	case <-time.After(50 * time.Millisecond):
	}

	// Rate-limited caller still receives 204 and nothing is delivered.
	denied := relay.PublicHandler(func(string) bool { return false })
	rec = httptest.NewRecorder()
	denied.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathPublic, strings.NewReader(`{"events":[{"type":"page","name":"login","route":"/login"}]}`)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("rate-limited status = %d, want 204", rec.Code)
	}
	select {
	case q := <-sink.got:
		t.Fatalf("rate-limited event was delivered: %+v", q)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOversizedBodyReturns413(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 4)}
	relay := NewRelay(sink, func(*http.Request) string { return "203.0.113.1" })

	pubBody := `{"events":[{"type":"page","name":"login","route":"/login","referrer":"https://` + strings.Repeat("a", maxPublicBodyBytes) + `"}]}`
	rec := httptest.NewRecorder()
	relay.PublicHandler(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathPublic, strings.NewReader(pubBody)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("public oversized status = %d, want 413", rec.Code)
	}

	evBody := `{"events":[{"type":"page","name":"dashboard","route":"/` + strings.Repeat("a", maxBodyBytes) + `"}]}`
	rec = httptest.NewRecorder()
	relay.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(evBody)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("events oversized status = %d, want 413", rec.Code)
	}
}

func TestNamedVirtualWorkspaceAuth(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 4)}
	relay := NewRelay(sink, func(*http.Request) string { return "203.0.113.5" })
	go relay.Run(t.Context())

	vw := relay.NamedVirtualWorkspace(func(string) bool { return true })
	// Build a handler directly through the same mux rules via the HandlerFactory.
	if vw.Name != Name {
		t.Fatalf("name = %q, want %q", vw.Name, Name)
	}

	// Verify the virtual workspace's path-aware Authorizer directly.
	anonUser := &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}
	authedUser := &user.DefaultInfo{Name: "alice", Groups: []string{user.AllAuthenticated}}
	for name, tc := range map[string]struct {
		u    user.Info
		path string
		want authorizer.Decision
	}{
		"anon public":     {u: anonUser, path: PathPublic, want: authorizer.DecisionAllow},
		"anon events":     {u: anonUser, path: PathEvents, want: authorizer.DecisionDeny},
		"anon other path": {u: anonUser, path: PathPrefix + "/other", want: authorizer.DecisionDeny},
		"authed events":   {u: authedUser, path: PathEvents, want: authorizer.DecisionAllow},
		"authed public":   {u: authedUser, path: PathPublic, want: authorizer.DecisionAllow},
	} {
		t.Run("authz/"+name, func(t *testing.T) {
			decision, _, err := vw.Authorize(t.Context(), authorizer.AttributesRecord{
				User: tc.u,
				Path: tc.path,
			})
			if err != nil {
				t.Fatalf("Authorize error: %v", err)
			}
			if decision != tc.want {
				t.Errorf("decision = %v, want %v", decision, tc.want)
			}
		})
	}

	// Exercise the actual handler built by the virtual workspace's HandlerFactory.
	vh, ok := vw.VirtualWorkspace.(*handler.VirtualWorkspace)
	if !ok {
		t.Fatalf("unexpected VirtualWorkspace type %T", vw.VirtualWorkspace)
	}
	actualHandler, err := vh.HandlerFactory(genericapiserver.CompletedConfig{})
	if err != nil {
		t.Fatalf("HandlerFactory error: %v", err)
	}

	// Unauthenticated POST /services/telemetry/events -> 401.
	rec := httptest.NewRecorder()
	actualHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(`{"events":[]}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated events status = %d, want 401", rec.Code)
	}

	// Anonymous user info -> still 401.
	anonReq := httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(`{"events":[]}`))
	anonReq = anonReq.WithContext(genericapirequest.WithUser(anonReq.Context(), &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}))
	rec = httptest.NewRecorder()
	actualHandler.ServeHTTP(rec, anonReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous user events status = %d, want 401", rec.Code)
	}

	// Authenticated user -> 204.
	authReq := httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(`{"events":[{"type":"page","name":"dashboard","route":"/:orgID/:workspaceID"}]}`))
	authReq.Header.Set("User-Agent", "Mozilla/5.0 test")
	authReq = authReq.WithContext(genericapirequest.WithUser(authReq.Context(), &user.DefaultInfo{Name: "alice", Groups: []string{user.AllAuthenticated}}))
	rec = httptest.NewRecorder()
	actualHandler.ServeHTTP(rec, authReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("authenticated events status = %d, want 204", rec.Code)
	}

	// Public route without user -> 204, preserving empty User-Agent verbatim.
	pubReq := httptest.NewRequest(http.MethodPost, PathPublic, strings.NewReader(`{"events":[{"type":"page","name":"login","route":"/login"}]}`))
	rec = httptest.NewRecorder()
	actualHandler.ServeHTTP(rec, pubReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("public status = %d, want 204", rec.Code)
	}
	// Drain the authenticated event first, then inspect the public event's client.
	select {
	case <-sink.got:
	case <-time.After(2 * time.Second):
		t.Fatal("authenticated event not delivered")
	}
	select {
	case q := <-sink.got:
		if q.client.UserAgent != "" {
			t.Errorf("public empty UA was rewritten to %q, want empty", q.client.UserAgent)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("public event not delivered")
	}
}
