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

package oauthgithub

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

// fakeGitHub answers the token exchange and /user. expiring makes it issue
// an expiring token, as a GitHub App would.
func fakeGitHub(t *testing.T, expiring bool) *httptest.Server {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "the-code" {
				http.Error(w, `{"error":"bad_verification_code"}`, http.StatusBadRequest)
				return
			}
			out := map[string]any{"access_token": "gho_<token>&", "token_type": "bearer"}
			if expiring {
				out["refresh_token"] = "ghr_x"
				out["expires_in"] = 28800
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gho_<token>&" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("X-OAuth-Scopes", "repo, workflow")
			_, _ = w.Write([]byte(`{"login":"octo"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	return gh
}

func flowFor(gh *httptest.Server) *Flow {
	return New(Config{
		ClientID: "id", ClientSecret: "secret",
		RedirectURL: CallbackURL("https://console.example", "code"),
		Scopes:      []string{"repo", "workflow"},
		Endpoint:    oauth2.Endpoint{AuthURL: gh.URL + "/login/oauth/authorize", TokenURL: gh.URL + "/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams},
		APIURL:      gh.URL,
	}, true)
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

var resultElement = regexp.MustCompile(`<script type="application/json" id="` + ResultElementID + `">(.*?)</script>`)

// result is what the callback page holds for the opener.
func result(t *testing.T, rec *httptest.ResponseRecorder) Result {
	t.Helper()
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || strings.Contains(body, "postMessage") {
		t.Fatalf("the callback page runs script:\n%s", body)
	}
	m := resultElement.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no result element in:\n%s", body)
	}
	var out Result
	if err := json.Unmarshal([]byte(m[1]), &out); err != nil {
		t.Fatalf("result %q: %v", m[1], err)
	}
	return out
}

func TestTheFlowRoundTrip(t *testing.T) {
	gh := fakeGitHub(t, false)
	handlers := flowFor(gh).Handlers()

	config := get(t, handlers[ConfigName], "/x")
	var ui UIConfig
	if err := json.Unmarshal(config.Body.Bytes(), &ui); err != nil || !ui.Enabled || ui.Scopes != "repo, workflow" {
		t.Fatalf("oauth-config = %s (%v)", config.Body.String(), err)
	}

	start := get(t, handlers[StartName], "/x?state=s1")
	location, err := url.Parse(start.Header().Get("Location"))
	if start.Code != http.StatusFound || err != nil || location.Query().Get("state") != "s1" ||
		location.Query().Get("redirect_uri") != "https://console.example/services/portal/addons/code/oauth-callback" {
		t.Fatalf("oauth-start = %d to %s", start.Code, start.Header().Get("Location"))
	}
	if code := get(t, handlers[StartName], "/x").Code; code != http.StatusBadRequest {
		t.Errorf("oauth-start with no state = %d, want 400", code)
	}

	callback := get(t, handlers[CallbackName], "/x?code=the-code&state=s1")
	if callback.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the callback page may be cached: %v", callback.Header())
	}
	got := result(t, callback)
	if got.State != "s1" || got.Token != "gho_<token>&" || got.Login != "octo" || got.Scopes != "repo, workflow" || got.Error != "" {
		t.Fatalf("result = %+v", got)
	}
	// The token's markup characters are escaped in the page.
	if strings.Contains(callback.Body.String(), "gho_<token>") {
		t.Error("the token is in the page unescaped")
	}

	failed := result(t, get(t, handlers[CallbackName], "/x?code=wrong&state=s1"))
	if failed.Token != "" || failed.Error == "" || failed.State != "s1" {
		t.Fatalf("a failed exchange = %+v", failed)
	}
	denied := result(t, get(t, handlers[CallbackName], "/x?error=access_denied&error_description=no&state=s1"))
	if denied.Error != "access_denied: no" {
		t.Fatalf("a denied sign-in = %+v", denied)
	}
	if !strings.Contains(html.UnescapeString(get(t, handlers[CallbackName], "/x?error=access_denied&state=s1").Body.String()), "GitHub connection failed") {
		t.Error("a failed sign-in does not say so to the person")
	}
}

// An expiring token comes with what renews it.
func TestAnExpiringTokenCarriesItsRefreshToken(t *testing.T) {
	got := result(t, get(t, flowFor(fakeGitHub(t, true)).Handlers()[CallbackName], "/x?code=the-code&state=s1"))
	if got.Token != "gho_<token>&" || got.RefreshToken != "ghr_x" || got.Expiry == "" || got.Error != "" {
		t.Fatalf("result = %+v", got)
	}
	if plain := result(t, get(t, flowFor(fakeGitHub(t, false)).Handlers()[CallbackName], "/x?code=the-code&state=s1")); plain.RefreshToken != "" || plain.Expiry != "" {
		t.Fatalf("a token that does not expire = %+v", plain)
	}
}

func TestOffItSaysSo(t *testing.T) {
	handlers := New(Config{}, false).Handlers()
	if body := get(t, handlers[ConfigName], "/x").Body.String(); strings.TrimSpace(body) != `{"enabled":false}` {
		t.Fatalf("oauth-config = %s", body)
	}
	for _, name := range []string{StartName, CallbackName} {
		if code := get(t, handlers[name], "/x?state=s&code=c").Code; code != http.StatusNotFound {
			t.Errorf("%s while off = %d, want 404", name, code)
		}
	}
}
