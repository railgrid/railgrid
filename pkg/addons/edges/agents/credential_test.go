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

package agents

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"

	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
)

// The enrolment bundle is the agent's only source of addressing: where kcp
// is, the CA it trusts, and where it posts SSH credentials. The round trip is
// pinned here against the JSON the agent decodes.
func TestAgentCredentialRoundTrip(t *testing.T) {
	want := agentapi.Credential{
		Token:              "tok-1",
		HubURL:             "https://hub.example.com",
		CACertData:         []byte("-----BEGIN CERTIFICATE-----"),
		ClusterID:          "2hx82dl9ncmepp5l",
		Resource:           "linuxservers",
		Name:               "edge-1",
		SSHCredentialsPath: "/clusters/2hx82dl9ncmepp5l/apis/edges.railgrid.ai/v1alpha1/linuxservers/edge-1/ssh-credentials",
	}

	encoded, err := want.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := agentapi.DecodeCredential(encoded)
	if err != nil {
		t.Fatalf("agentapi.DecodeCredential: %v", err)
	}
	if got.Token != want.Token || got.HubURL != want.HubURL || got.ClusterID != want.ClusterID ||
		got.Resource != want.Resource || got.Name != want.Name ||
		got.SSHCredentialsPath != want.SSHCredentialsPath ||
		string(got.CACertData) != string(want.CACertData) {
		t.Fatalf("round-trip lost addressing:\n got  %+v\n want %+v", got, want)
	}

	if _, err := agentapi.DecodeCredential("not base64 !!"); err == nil {
		t.Error("a malformed bundle must be an error")
	}
	tokenless, _ := json.Marshal(agentapi.Credential{HubURL: "https://hub.example.com"})
	if _, err := agentapi.DecodeCredential(base64.StdEncoding.EncodeToString(tokenless)); err == nil {
		t.Error("a tokenless bundle must be an error, not an enrolment")
	}
}

// An agent that joins is handed the token of the identity the reconciler
// keeps for its edge, and nothing is created for it on the way: until that
// identity has a token there is nothing to hand out.
func TestAgentCredentialIsTheIdentitysToken(t *testing.T) {
	const uid = types.UID("uid-1")
	gvr := edgesv1alpha1.LinuxServerGVR
	workspace := reviewingWorkspace(nil)
	s := testServer(workspace)
	credential := func(uid types.UID) (agentapi.Credential, error) {
		return s.agentCredential(t.Context(), gvr, testCluster, "edge-1", uid)
	}

	if _, err := credential(uid); !errors.Is(err, identity.ErrNotReady) {
		t.Fatalf("before the identity exists: %v, want ErrNotReady", err)
	}
	secrets := &corev1.SecretList{}
	if err := workspace.Client.List(t.Context(), secrets); err != nil || len(secrets.Items) != 0 {
		t.Fatalf("joining wrote to the workspace: %v, %v", secrets.Items, err)
	}

	if err := identity.Ensure(t.Context(), workspace.Client, workspace.Client, gvr, "LinuxServer", "edge-1", uid); err != nil {
		t.Fatal(err)
	}
	if _, err := credential(uid); !errors.Is(err, identity.ErrNotReady) {
		t.Fatalf("before kcp issued the token: %v, want ErrNotReady", err)
	}

	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: identity.Namespace, Name: identity.Name(gvr, "edge-1", uid)}
	if err := workspace.Client.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	secret.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("the-token")}
	if err := workspace.Client.Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	got, err := credential(uid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Token != "the-token" || got.HubURL != "https://kcp.example.com" || got.Name != "edge-1" || got.SSHCredentialsPath == "" {
		t.Fatalf("the bundle is %+v", got)
	}
	// Another incarnation of the edge has another identity.
	if _, err := credential("uid-2"); !errors.Is(err, identity.ErrNotReady) {
		t.Fatalf("a recreated edge got its predecessor's token: %v", err)
	}
}

// The agent-tunnel route is parsed exactly as sent: a traversal segment, a
// workspace path or a wrong verb is refused rather than cleaned.
func TestParseAgentPath(t *testing.T) {
	cases := []struct {
		path                    string
		ok                      bool
		cluster, resource, name string
	}{
		{path: "/agent/clusters/11tcw27t4rdtnacy/linuxservers/edge-1/proxy", ok: true, cluster: "11tcw27t4rdtnacy", resource: "linuxservers", name: "edge-1"},
		{path: "/agent/clusters/11tcw27t4rdtnacy/linuxservers/edge-1/ssh"},
		{path: "/agent/clusters/11tcw27t4rdtnacy/linuxservers/edge-1/proxy/extra"},
		{path: "/agent/clusters/11tcw27t4rdtnacy/linuxservers/../proxy"},
		{path: "/agent/clusters/11tcw27t4rdtnacy/linuxservers//proxy"},
		{path: "/agent/clusters/root:railgrid:tenants:a/linuxservers/edge-1/proxy"},
		{path: "/agent/proxy"},
		{path: "/clusters/11tcw27t4rdtnacy/apis/edges.railgrid.ai/v1alpha1/linuxservers/edge-1/proxy"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			cluster, resource, name, ok := parseAgentPath(tc.path)
			if ok != tc.ok {
				t.Fatalf("parseAgentPath(%q) ok=%v, want %v", tc.path, ok, tc.ok)
			}
			if ok && (cluster != tc.cluster || resource != tc.resource || name != tc.name) {
				t.Fatalf("parseAgentPath(%q) = %q %q %q", tc.path, cluster, resource, name)
			}
		})
	}
}

// What an agent is granted and what the server answers are one fact seen from
// two sides. A verb granted but not served is dead grant surface; a verb
// served but not granted is a 403 on the agent's first call to it. So the two
// are equal: every verb the server answers on some kind, plus the tunnel's own
// verb, which kcp does not forward.
func TestGrantedVerbsAreServed(t *testing.T) {
	served := map[string]bool{Verb: true}
	for _, verbs := range edgesvw.Verbs() {
		for _, verb := range verbs {
			served[verb] = true
		}
	}
	var want []string
	for verb := range served {
		want = append(want, verb)
	}
	sort.Strings(want)
	granted := append([]string(nil), identity.Verbs...)
	sort.Strings(granted)
	if strings.Join(granted, ",") != strings.Join(want, ",") {
		t.Fatalf("agents are granted %v, the server answers %v", granted, want)
	}
}
