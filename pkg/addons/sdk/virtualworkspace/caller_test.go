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
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"
)

// A request made for a caller is the add-on's, asking kcp to take it for
// them, in their workspace: the add-on's credential, the caller's name and
// groups, and none of what kcp would not let anyone assert.
func TestCallerConfigAsksToBeTakenForTheCaller(t *testing.T) {
	var got *http.Request
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Clone(r.Context()) }))
	defer kcp.Close()

	base := &rest.Config{Host: kcp.URL + "/clusters/root:railgrid:system:addons:things", BearerToken: "the-addon"}
	caller := &user.DefaultInfo{
		Name:   "alice",
		Groups: []string{"system:authenticated", "team"},
		Extra:  map[string][]string{"authentication.kcp.io/scopes": {"cluster:other"}},
	}
	config, err := CallerConfig(base, testCluster, caller)
	if err != nil {
		t.Fatal(err)
	}
	if want := kcp.URL + "/clusters/" + testCluster; config.Host != want {
		t.Fatalf("host %q, want the caller's workspace %q", config.Host, want)
	}
	if base.Impersonate.UserName != "" {
		t.Fatal("the add-on's own configuration was changed")
	}
	transport, err := rest.TransportFor(config)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, config.Host+"/api/v1/namespaces", nil)
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got.Header.Get("Authorization") != "Bearer the-addon" || got.Header.Get("Impersonate-User") != "alice" {
		t.Fatalf("asked as %q for %q, want the add-on for alice", got.Header.Get("Authorization"), got.Header.Get("Impersonate-User"))
	}
	if groups := got.Header.Values("Impersonate-Group"); len(groups) != 2 {
		t.Fatalf("groups %v, want the caller's two", groups)
	}
	for name := range got.Header {
		if len(name) > len("Impersonate-Extra-") && name[:len("Impersonate-Extra-")] == "Impersonate-Extra-" {
			t.Fatalf("the caller's extra attribute went along: %s", name)
		}
	}
}

func TestCallerConfigNeedsACallerAndAWorkspace(t *testing.T) {
	base := &rest.Config{Host: "https://kcp.example.com/clusters/root:addon"}
	alice := &user.DefaultInfo{Name: "alice"}
	for name, tc := range map[string]struct {
		cluster string
		caller  user.Info
	}{
		"no caller":             {testCluster, nil},
		"nobody":                {testCluster, &user.DefaultInfo{Name: user.Anonymous}},
		"an unnamed caller":     {testCluster, &user.DefaultInfo{}},
		"a workspace path":      {"root:railgrid:tenants:acme", alice},
		"no workspace":          {"", alice},
		"a path in the cluster": {testCluster + "/../other", alice},
	} {
		if _, err := CallerConfig(base, tc.cluster, tc.caller); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
