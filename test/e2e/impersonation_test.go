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
	"io"
	"net/http"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	tenancyclientset "github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// Nobody acts as somebody else on the hub's virtual workspaces: kcp passes
// Impersonate-* headers through to them, and the hub refuses every one, from
// any caller, signed in or not.
func TestNoImpersonationOnTheHub(t *testing.T) {
	bob, dave := as(t, "e2e-bob"), as(t, "e2e-dave")
	daveUser, err := dave.tenancy(t, "").Users().Get(t.Context(), "me", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("dave reading his own account: %v", err)
	}
	davesOrg := personalOrganization(t, dave)
	davesWorkspace, davesCluster := firstWorkspace(t, dave, davesOrg)

	// Bob asking for "me" as dave is refused, not shown dave's account.
	config := bob.config(tenancyPath(""))
	config.Impersonate = rest.ImpersonationConfig{UserName: daveUser.Spec.RBACIdentity}
	client, err := tenancyclientset.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := client.TenantsV1alpha1().Users().Get(t.Context(), "me", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		name := ""
		if got != nil {
			name = got.Name
		}
		t.Errorf("bob reading \"me\" impersonating dave (%s): got user %q, err %v, want Forbidden", dave.name, name, err)
	}

	// Everything the hub serves refuses it, whatever it does with its
	// callers afterwards: the virtual workspaces behind kcp, and what the
	// hub serves on its own address.
	paths := []string{
		hub.url + "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users/me",
		hub.url + "/services/tenancy/clusters/" + davesOrg + "/apis/tenants.railgrid.ai/v1alpha1/workspaces",
		hub.url + "/services/extensions/clusters/" + davesOrg + ":" + davesWorkspace + "/apis/extensions.railgrid.ai/v1alpha1/addons",
		hub.url + "/services/management/access",
		hub.console + "/services/mcp/clusters/" + davesCluster + "/mcp",
		hub.console + "/services/authentication/config",
		hub.console + "/",
	}
	impersonations := map[string]http.Header{
		"dave":            {"Impersonate-User": {daveUser.Spec.RBACIdentity}},
		"the manager":     {"Impersonate-User": {identity.NewStaticToken(managerToken).RBACIdentity}},
		"system:masters":  {"Impersonate-User": {daveUser.Spec.RBACIdentity}, "Impersonate-Group": {"system:masters"}},
		"a uid":           {"Impersonate-User": {daveUser.Spec.RBACIdentity}, "Impersonate-Uid": {"dave"}},
		"with extras too": {"Impersonate-User": {daveUser.Spec.RBACIdentity}, "Impersonate-Extra-Scopes": {"x"}},
	}
	for _, token := range []string{bob.token, ""} {
		for target, headers := range impersonations {
			for _, path := range paths {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
				if err != nil {
					t.Fatal(err)
				}
				for k, v := range headers {
					req.Header[k] = v
				}
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				resp, err := insecureHTTP.Do(req)
				if err != nil {
					t.Fatalf("GET %s: %v", path, err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				who := "bob"
				if token == "" {
					who = "an anonymous caller"
				}
				// kcp itself answers 401 to an anonymous request it does not
				// let through; anything that reaches the hub is refused there.
				if resp.StatusCode == http.StatusUnauthorized && token == "" {
					continue
				}
				if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "impersonate") {
					t.Errorf("%s impersonating %s on GET %s: %d %.200s, want 403 refusing impersonation", who, target, path, resp.StatusCode, body)
				}
			}
		}
	}
}
