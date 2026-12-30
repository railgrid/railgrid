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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/authenticator"
)

const discoveryPath = "/clusters/*/apis/" + testGroup + "/v1alpha1"

func TestDiscoveryForAllWorkspaces(t *testing.T) {
	h, reviews := testServer(t)
	want := map[string][]string{
		"mcp":   {"create", "get"},
		"notes": {"create", "get", "patch", "update"},
		"ui":    {"get"},
	}
	// kcp asks with its certificate or without, and names no caller.
	for _, vouched := range []bool{true, false} {
		r := httptest.NewRequest(http.MethodGet, discoveryPath, nil)
		if vouched {
			kcp().Vouch(r)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("vouched %v: got %d %s, want 200", vouched, rec.Code, rec.Body)
		}
		var list metav1.APIResourceList
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if list.Kind != "APIResourceList" || list.GroupVersion != testGroup+"/v1alpha1" {
			t.Errorf("got a %s of %s", list.Kind, list.GroupVersion)
		}
		got := map[string][]string{}
		for _, resource := range list.APIResources {
			got[resource.Name] = resource.Verbs
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	if len(reviews.asked) != 0 {
		t.Errorf("kcp was asked %v about a request in no workspace", reviews.asked)
	}
}

func TestNothingButDiscoveryIsServedForAllWorkspaces(t *testing.T) {
	h, _ := testServer(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, discoveryPath},
		{http.MethodDelete, discoveryPath},
		{http.MethodPost, discoveryPath + "/mcp"},
		{http.MethodGet, discoveryPath + "/ui/main.js"},
		{http.MethodGet, discoveryPath + "/notes"},
		{http.MethodPost, discoveryPath + "/widgets/w1/poke"},
		{http.MethodGet, "/clusters/*/apis/" + testGroup},
		{http.MethodGet, "/clusters/*/apis/other.railgrid.ai/v1alpha1"},
		{http.MethodGet, "/clusters/*/api/v1"},
	} {
		for _, token := range []string{"alice", kcpToken} {
			if code, _ := do(t, h, tc.method, tc.path, token, map[string]string{"X-Remote-User": "alice"}); code == http.StatusOK {
				t.Errorf("%s %s as %s was served", tc.method, tc.path, token)
			}
		}
	}
}

func TestDiscoveryOfAPrefixedAddon(t *testing.T) {
	h := prefixedServer(t)
	if code, _ := do(t, h, http.MethodGet, testPrefix+discoveryPath, "", nil); code != http.StatusOK {
		t.Errorf("at its prefix: got %d, want 200", code)
	}
	if code, _ := do(t, h, http.MethodGet, discoveryPath, "", nil); code == http.StatusOK {
		t.Error("served without its prefix")
	}
}

// A host's own authentication and authorization would refuse kcp here: the
// hub knows no caller either.
func TestDiscoveryOfAHostedAddonIsTheAddons(t *testing.T) {
	refuse := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return nil, false, nil
	})
	authn, err := HostedAuthentication(refuse, kcp().CAFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &workspaces{group: testGroup, reviewer: NewReviewer(&fakeReviews{})}
	r := httptest.NewRequest(http.MethodGet, discoveryPath, nil)
	ok, _, ctx := w.resolveDiscovery(r.Context(), "apis/"+testGroup+"/v1alpha1")
	if !ok {
		t.Fatal("not resolved")
	}
	if _, ok, err := authn.AuthenticateRequest(r.WithContext(ctx)); !ok || err != nil {
		t.Errorf("refused: %v %v", ok, err)
	}
	if !IsWorkspacesRequest(ctx) {
		t.Error("the host would authorize it itself")
	}
}
