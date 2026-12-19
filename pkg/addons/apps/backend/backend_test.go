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

package backend

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/rest"
)

func TestProvided(t *testing.T) {
	for _, bad := range []string{"browser:8931", "ftp://browser/mcp", "http://user:pass@browser/mcp", "http://"} {
		if _, err := Provided(EnvBrowserURL, EnvBrowserToken, bad, ""); err == nil {
			t.Errorf("Provided(%q) was accepted", bad)
		}
	}
	if _, err := Provided(EnvBrowserURL, EnvBrowserToken, "", "token"); err == nil {
		t.Error("a token without an endpoint was accepted")
	}
	none, err := Provided(EnvBrowserURL, EnvBrowserToken, " ", "")
	if err != nil || none.IsProvided() {
		t.Fatalf("Provided of nothing = %+v, %v", none, err)
	}
	config := &rest.Config{Host: "https://hub.example/clusters/abc/"}
	if got, want := none.Endpoint(config, "apps-browser"), "https://hub.example/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy"; got != want {
		t.Errorf("Instance endpoint = %q, want %q", got, want)
	}
	b, err := Provided(EnvBrowserURL, EnvBrowserToken, "http://browser.example:8931/mcp/", "")
	if err != nil || !b.IsProvided() {
		t.Fatalf("Provided = %+v, %v", b, err)
	}
	if got := b.Endpoint(config, "apps-browser"); got != "http://browser.example:8931/mcp" {
		t.Errorf("provided endpoint = %q", got)
	}
}

// The workspace's Instance is called with the add-on's credential. A
// provided browser never is: it gets its own token, or none.
func TestHTTPClientCredentials(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
	}))
	defer srv.Close()
	config := &rest.Config{Host: srv.URL, BearerToken: "addon-token"}

	for _, tc := range []struct {
		name, endpoint, token, want string
	}{
		{name: "instance", want: "Bearer addon-token"},
		{name: "provided", endpoint: srv.URL},
		{name: "provided with a token", endpoint: srv.URL, token: "browser-token", want: "Bearer browser-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := Provided(EnvSearchURL, EnvSearchToken, tc.endpoint, tc.token)
			if err != nil {
				t.Fatal(err)
			}
			client, err := b.HTTPClient(config)
			if err != nil {
				t.Fatal(err)
			}
			auth = "unset"
			resp, err := client.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if auth != tc.want {
				t.Errorf("Authorization = %q, want %q", auth, tc.want)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{EnvSearchURL: "http://search.example:8080", EnvBrowserURL: "http://browser.example:8931/mcp"}
	got, err := FromEnv(func(name string) string { return env[name] })
	if err != nil || !got.Search.IsProvided() || !got.Browser.IsProvided() {
		t.Fatalf("FromEnv = %+v, %v", got, err)
	}
	got, err = FromEnv(func(string) string { return "" })
	if err != nil || got != (Backends{}) {
		t.Fatalf("FromEnv of nothing = %+v, %v", got, err)
	}
	if _, err := FromEnv(func(name string) string { return map[string]string{EnvSearchToken: "t"}[name] }); err == nil {
		t.Error("a search token without an endpoint was accepted")
	}
}
