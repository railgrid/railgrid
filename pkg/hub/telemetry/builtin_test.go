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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestIsRelease(t *testing.T) {
	for version, want := range map[string]bool{
		"v0.4.6":           true,
		"v1.2.3-rc.1":      true,
		"v1.2.3-alpha.0":   true,
		"v1.2.3-beta.2":    true,
		"dev":              false,
		"":                 false,
		"v0.4.6-4-gabc123": false,
		"v0.4.6-dirty":     false,
		"0.4.6":            false,
	} {
		if got := IsRelease(version); got != want {
			t.Errorf("IsRelease(%q) = %v, want %v", version, got, want)
		}
	}
}

func TestAnonymousRelayStripsAddressReferrerAndCustomAddonNames(t *testing.T) {
	sink := recordingSink{got: make(chan queued, 8)}
	relay := NewRelay(sink, func(*http.Request) string { return "203.0.113.7" }).Anonymous("instance-1")
	go relay.Run(t.Context())

	req := httptest.NewRequest(http.MethodPost, PathEvents, strings.NewReader(`{"events":[
		{"type":"page","name":"addon","route":"/:orgID/:workspaceID/addons/acme-internal","referrer":"https://intranet.acme.corp","screen":"1440x900"},
		{"type":"event","name":"bind_addon","route":"/:orgID/:workspaceID/addons","props":{"addon":"acme-internal","flow":"bind"}},
		{"type":"page","name":"addon","route":"/:orgID/:workspaceID/addons/data-warehouse"}
	]}`))
	req.Header.Set("User-Agent", "Mozilla/5.0 test")
	rec := httptest.NewRecorder()
	relay.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	ctx := context.WithValue(context.Background(), clientContextKey{}, Client{IP: "203.0.113.7", UserAgent: "Mozilla/5.0 test"})
	relay.Record(ctx, "addon_bound", map[string]string{"addon": "edges"})

	client := Client{ID: sessionID("instance-1", "Mozilla/5.0 test"), UserAgent: "Mozilla/5.0 test"}
	for i, want := range []Event{
		{Type: "page", Name: "addon", Route: "/:orgID/:workspaceID/addons/other", Screen: "1440x900"},
		{Type: "event", Name: "bind_addon", Route: "/:orgID/:workspaceID/addons", Props: map[string]string{"addon": "other", "flow": "bind"}},
		{Type: "page", Name: "addon", Route: "/:orgID/:workspaceID/addons/data-warehouse"},
		{Type: "event", Name: "addon_bound", Route: "/hub", Props: map[string]string{"addon": "edges"}},
	} {
		select {
		case q := <-sink.got:
			if !reflect.DeepEqual(q, queued{client: client, event: want}) {
				t.Errorf("event %d\n got %+v\nwant %+v", i, q, queued{client: client, event: want})
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("event %d was not delivered", i)
		}
	}
	if client.ID == sessionID("instance-2", "Mozilla/5.0 test") || client.ID == sessionID("instance-1", "Mozilla/5.0 other") {
		t.Error("the session must differ per installation and per browser")
	}
}

func TestAnonymizePreservesTrailingSlashAndPlaceholder(t *testing.T) {
	for _, route := range []string{
		"/:orgID/:workspaceID/addons/",
		"/:orgID/:workspaceID/addons/:addon",
		"/:orgID/:workspaceID/addons/apps",
	} {
		got := anonymize(Event{Type: "page", Name: "addons", Route: route})
		if got.Route != route {
			t.Errorf("anonymize(%q).Route = %q, want %q", route, got.Route, route)
		}
	}
	if got := anonymize(Event{Type: "event", Name: "project_created", Route: "/:orgID/:workspaceID/addons/apps", Props: map[string]string{"addon": "apps"}}); got.Props["addon"] != "apps" {
		t.Errorf("anonymize apps prop = %q, want apps", got.Props["addon"])
	}
}

func TestBucket(t *testing.T) {
	for n, want := range map[int]string{-1: "0", 0: "0", 1: "1", 2: "2-5", 5: "2-5", 6: "6-20", 20: "6-20", 21: "21-100", 100: "21-100", 101: "101-500", 500: "101-500", 501: "500+"} {
		if got := Bucket(n); got != want {
			t.Errorf("Bucket(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestUmamiSinkSendsADistinctIDInPlaceOfTheAddress(t *testing.T) {
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		got <- body
	}))
	defer srv.Close()
	sink := NewUmamiSink(Destination{URL: srv.URL, WebsiteID: "site-1", Hostname: "instance-1"})
	if err := sink.Send(context.Background(), Client{ID: "session-1", UserAgent: "Mozilla/5.0 test"}, Event{Type: "page", Name: "dashboard", Route: "/:orgID/:workspaceID"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "event", "payload": map[string]any{
		"website": "site-1", "hostname": "instance-1", "url": "/:orgID/:workspaceID", "title": "dashboard",
		"userAgent": "Mozilla/5.0 test", "id": "session-1",
	}}
	if body := <-got; !reflect.DeepEqual(body, want) {
		t.Errorf("payload\n got %v\nwant %v", body, want)
	}
}

func TestUmamiSinkReportsAnEventDiscardedAsABot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"beep":"boop"}`))
	}))
	defer srv.Close()
	err := NewUmamiSink(Destination{URL: srv.URL, WebsiteID: "w"}).Send(context.Background(), Client{UserAgent: "Go-http-client/2.0"}, Event{Type: "page", Name: "a", Route: "/"})
	if err == nil {
		t.Fatal("a 200 that recorded nothing must be an error")
	}
}

func TestUmamiSinkDoesNotFollowRedirects(t *testing.T) {
	followed := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	err := NewUmamiSink(Destination{URL: redirector.URL, WebsiteID: "w"}).Send(context.Background(), Client{UserAgent: "Mozilla/5.0 test"}, Event{Type: "page", Name: "a", Route: "/"})
	if err == nil {
		t.Fatal("expected redirect response to return an error")
	}
	if followed {
		t.Fatal("umamiSink must not follow HTTP redirects")
	}
}
