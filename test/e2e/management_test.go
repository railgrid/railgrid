//go:build e2e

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

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// managerToken is the one platform manager the hub is started with.
const managerToken = "e2e-manager"

const managementPrefix = "/services/management"

// management makes one request to the management virtual workspace and
// returns the status code and body. token "" is an anonymous request. A POST
// or PUT sends an Organization named name.
func management(t *testing.T, token, method, path string, name ...string) (int, []byte) {
	t.Helper()
	var body io.Reader
	if method == http.MethodPost || method == http.MethodPut {
		body = bytes.NewBufferString(`{"apiVersion":"tenants.railgrid.ai/v1alpha1","kind":"Organization","metadata":{"name":"` + strings.Join(name, "") + `"},"spec":{"displayName":"x"}}`)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, hub.url+managementPrefix+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := insecureHTTP.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func managementList(t *testing.T, path string, into any) {
	t.Helper()
	code, data := management(t, managerToken, http.MethodGet, path)
	if code != http.StatusOK {
		t.Fatalf("the manager listing %s: %d %s", path, code, data)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
}

// A platform manager sees the whole platform, read-only, without belonging to
// any of it; anybody else is refused all of it with 403.
func TestManagement(t *testing.T) {
	manager := as(t, managerToken)
	bob := as(t, "e2e-bob")
	bobsOrg := personalOrganization(t, bob)

	const (
		organizationsPath = "/apis/tenants.railgrid.ai/v1alpha1/organizations"
		usersPath         = "/apis/tenants.railgrid.ai/v1alpha1/users"
		addonsPath        = "/apis/extensions.railgrid.ai/v1alpha1/addons"
	)
	workspacesPath := "/clusters/" + bobsOrg + "/apis/tenants.railgrid.ai/v1alpha1/workspaces"

	code, data := management(t, managerToken, http.MethodGet, "/access")
	var access struct{ User string }
	if code != http.StatusOK || json.Unmarshal(data, &access) != nil || access.User != manager.name {
		t.Fatalf("the manager's access: %d %s, want 200 {\"user\":%q}", code, data, manager.name)
	}

	for _, path := range []string{"/access", organizationsPath, organizationsPath + "/" + bobsOrg, usersPath, workspacesPath, addonsPath, "/apis", ""} {
		if code, data := management(t, bob.token, http.MethodGet, path); code != http.StatusForbidden {
			t.Errorf("a signed-in non-manager GET %s: %d %s, want 403", path, code, data)
		}
		if code, data := management(t, "", http.MethodGet, path); code != http.StatusForbidden && code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s: %d %s, want 401 or 403", path, code, data)
		} else {
			t.Logf("anonymous GET %s: %d", path, code)
		}
	}

	var orgs tenancyv1alpha1.OrganizationList
	managementList(t, organizationsPath, &orgs)
	if !slices.ContainsFunc(orgs.Items, func(o tenancyv1alpha1.Organization) bool { return o.Name == bobsOrg && o.Spec.Personal }) {
		t.Errorf("bob's personal organization %s is not among the manager's %d organizations", bobsOrg, len(orgs.Items))
	}

	var users tenancyv1alpha1.UserList
	managementList(t, usersPath, &users)
	if !slices.ContainsFunc(users.Items, func(u tenancyv1alpha1.User) bool { return u.Name == bob.name && u.Status.PersonalOrg == bobsOrg }) {
		t.Errorf("bob is not among the manager's %d users", len(users.Items))
	}
	if _, raw := management(t, managerToken, http.MethodGet, usersPath); strings.Contains(string(raw), "oidcProviders") {
		t.Errorf("the user list serves oidcProviders: %s", raw)
	}

	var workspaces tenancyv1alpha1.WorkspaceList
	managementList(t, workspacesPath, &workspaces)
	if len(workspaces.Items) == 0 || workspaces.Items[0].Spec.Type != tenancyv1alpha1.WorkspaceTypeTeam {
		t.Errorf("bob's personal organization's workspaces as the manager sees them: %+v", workspaces.Items)
	}

	var addons extensionsv1alpha1.AddonList
	managementList(t, addonsPath, &addons)
	if !slices.ContainsFunc(addons.Items, func(a extensionsv1alpha1.Addon) bool {
		_, owned := a.Annotations["management.railgrid.ai/organization"]
		return a.Name == edgesAddon && !owned
	}) {
		t.Errorf("the core add-on %s is not among the manager's %d add-ons", edgesAddon, len(addons.Items))
	}

	for _, path := range []string{organizationsPath, organizationsPath + "/" + bobsOrg} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			if code, data := management(t, managerToken, method, path, bobsOrg); code != http.StatusMethodNotAllowed {
				t.Errorf("the manager %s %s: %d %s, want 405", method, path, code, data)
			}
		}
	}
	code, data = management(t, managerToken, http.MethodGet, organizationsPath+"/"+bobsOrg)
	var stillThere tenancyv1alpha1.Organization
	if code != http.StatusOK || json.Unmarshal(data, &stillThere) != nil || stillThere.Spec.DisplayName == "x" {
		t.Errorf("bob's organization after the refused writes: %d %s", code, data)
	}
}
