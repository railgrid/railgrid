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

package githubapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

const pem = "-----BEGIN RSA PRIVATE KEY-----\nabc</script>\n-----END RSA PRIVATE KEY-----\n"

func fakeGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		switch r.URL.Path {
		case "/app-manifests/the-code/conversions":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 4242, "slug": "railgrid-acme", "name": "Railgrid <Acme>", "pem": pem,
				"owner": map[string]any{"login": "acme"}, "client_secret": "not-passed-on", "webhook_secret": "not-passed-on",
			})
		case "/app-manifests/incomplete/conversions":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":4242,"slug":"railgrid-acme"}`))
		case "/app-manifests/moved/conversions":
			http.Redirect(w, r, "/app-manifests/the-code/conversions", http.StatusTemporaryRedirect)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	return gh
}

var resultElement = regexp.MustCompile(`(?s)<script type="application/json" id="` + ResultElementID + `">(.*?)</script>`)

// get is a page of the flow, and the result it holds for the opener.
func get(t *testing.T, name, query string) (string, Result) {
	t.Helper()
	rec := httptest.NewRecorder()
	New(fakeGitHub(t).URL).Handlers()[name].ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x?"+query, nil))
	// The hub passes on nothing but a 200.
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s?%s = %d, %v", name, query, rec.Code, rec.Header())
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>") || strings.Contains(body, "postMessage") {
		t.Fatalf("the page runs script:\n%s", body)
	}
	m := resultElement.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no result element in:\n%s", body)
	}
	var out Result
	if err := json.Unmarshal([]byte(m[1]), &out); err != nil {
		t.Fatalf("result %q: %v", m[1], err)
	}
	return body, out
}

func TestCreatedHandsTheAppOver(t *testing.T) {
	body, got := get(t, CreatedName, "code=the-code&state=s1")
	want := Result{Type: ResultElementID, State: "s1", AppID: "4242", Slug: "railgrid-acme", Name: "Railgrid <Acme>", Owner: "acme", PrivateKey: pem}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if strings.Contains(body, "not-passed-on") {
		t.Error("the page holds a secret of the App nobody asked for")
	}
}

func TestCreatedReportsFailures(t *testing.T) {
	for _, query := range []string{
		"state=s1",
		"code=the-code",
		"code=used&state=s1",
		"code=incomplete&state=s1",
		"code=moved&state=s1",
		"code=..%2Fuser&state=s1",
	} {
		body, got := get(t, CreatedName, query)
		if got.Error == "" || got.PrivateKey != "" || !strings.Contains(body, "GitHub App setup failed") {
			t.Errorf("%s: result = %+v", query, got)
		}
	}
}

func TestInstalled(t *testing.T) {
	if _, got := get(t, InstalledName, "installation_id=987&setup_action=install&state=s1"); got != (Result{Type: ResultElementID, State: "s1", InstallationID: "987"}) {
		t.Errorf("result = %+v", got)
	}
	if _, got := get(t, InstalledName, "setup_action=request&state=s1"); !got.Requested || got.Error != "" || got.InstallationID != "" {
		t.Errorf("a requested installation = %+v", got)
	}
	for _, query := range []string{"state=s1", "installation_id=x&state=s1", "installation_id=0&state=s1"} {
		if _, got := get(t, InstalledName, query); got.Error == "" || got.InstallationID != "" {
			t.Errorf("%s: result = %+v", query, got)
		}
	}
}
