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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// endpointsAddon is an add-on of group with one kind, Widget, one backend
// endpoint, widget-stats, and one declared verb on that endpoint, summary.
func endpointsAddon(group string) sdkaddon.Addon {
	echo := func(w http.ResponseWriter, r *http.Request, call sdkaddon.Call) {
		var in map[string]any
		if err := sdkaddon.Input(r, &in); err != nil {
			sdkaddon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
			return
		}
		sdkaddon.Result(w, map[string]any{
			"method": r.Method, "name": call.Name, "verb": call.Verb, "tail": call.Tail,
			"kubeVerb": call.KubeVerb, "query": r.URL.Query().Get("q"),
			"input": in, "to": call.Caller.GetName(), "cluster": call.Cluster,
		})
	}
	return sdkaddon.Addon{
		Name:      "endpoints",
		Group:     group,
		Version:   "v1alpha1",
		CRDs:      widgetsCRD(group),
		Spec:      extensionsv1alpha1.AddonSpec{Description: "An add-on with a backend endpoint."},
		Endpoints: []sdkaddon.Endpoint{{Name: "widget-stats", Handle: echo}},
		Verbs:     []sdkaddon.Verb{{Resource: "widget-stats", Name: "summary", ReadOnly: true, Handle: echo}},
	}
}

// TestAddonEndpoints is an organization's add-on with a backend endpoint, a
// workspace resource of its API, reached through kcp in a workspace that
// bound it: what kcp forwards of it, with which Kubernetes verb, and what it
// does not.
func TestAddonEndpoints(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()

	org := createOrganization(t, alice, "Endpoints")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Endpoints"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)
	author := alice.config("/clusters/" + addonCluster)

	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	group := "endpoints.e2e.railgrid.ai"
	a := endpointsAddon(group)
	if err := a.Init(ctx, author, addonURL(ports[0])); err != nil {
		t.Fatalf("init: %v", err)
	}
	kubeconfig, err := install.ServerKubeconfig(ctx, author, a.Name)
	if err != nil {
		t.Fatalf("the server's identity: %v", err)
	}
	serverConfig, err := clientcmd.NewDefaultClientConfig(*kubeconfig, nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sdkaddon.EnvPort, strconv.Itoa(ports[0]))
	t.Setenv(metrics.ListenEnv, "")
	t.Setenv(sdkaddon.EnvTLSCertFile, hub.addons.ServingCertFile)
	t.Setenv(sdkaddon.EnvTLSKeyFile, hub.addons.ServingKeyFile)
	t.Setenv(sdkaddon.EnvKCPClientCAFile, hub.addons.CAFile)
	serving, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- a.Serve(serving, serverConfig) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil && serving.Err() == nil {
			t.Errorf("the add-on's server: %v", err)
		}
	})
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}

	base := "/clusters/" + teamCluster + "/apis/" + group + "/v1alpha1/widget-stats"
	aliceName := identity.NewStaticToken(alice.token).RBACIdentity
	wait(t, "a member reaching the add-on's endpoint", func(ctx context.Context) (bool, error) {
		code, body, err := endpointRequest(ctx, alice, http.MethodGet, base+"?q=first", "")
		if err != nil {
			return false, err
		}
		return code == http.StatusOK, fmt.Errorf("GET %s: %d %s", base, code, body)
	})

	// Every method kcp forwards, on the collection and on one object, with
	// the Kubernetes verb it authorized the caller for, the query and the
	// body as sent.
	for _, c := range []struct {
		method, path, body, name, verb, tail, kubeVerb, query string
	}{
		{http.MethodGet, base + "?q=find+me", "", "", "", "", "list", "find me"},
		{http.MethodGet, base + "/w1?q=x", "", "w1", "", "", "get", "x"},
		{http.MethodGet, base + "/w1/summary/extra", "", "w1", "summary", "extra", "get", ""},
		{http.MethodPost, base, `{"input":{"size":3}}`, "", "", "", "create", ""},
		{http.MethodPut, base + "/w1", `{"input":{"size":4}}`, "w1", "", "", "update", ""},
		{http.MethodPatch, base + "/w1", `{"input":{"size":5}}`, "w1", "", "", "patch", ""},
		{http.MethodDelete, base + "/w1", "", "w1", "", "", "delete", ""},
		{http.MethodDelete, base, "", "", "", "", "deletecollection", ""},
	} {
		code, body, err := endpointRequest(ctx, alice, c.method, c.path, c.body)
		if err != nil {
			t.Fatalf("%s %s: %v", c.method, c.path, err)
		}
		var out struct {
			Result struct {
				Method, Name, Verb, Tail, KubeVerb, Query, To, Cluster string
				Input                                                  map[string]any
			}
		}
		if code != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, body)
		}
		got := out.Result
		if got.Method != c.method || got.Name != c.name || got.Verb != c.verb || got.Tail != c.tail || got.KubeVerb != c.kubeVerb || got.Query != c.query || got.To != aliceName || got.Cluster != teamCluster {
			t.Errorf("%s %s was handed %+v, want name %q, verb %q, tail %q, kubeVerb %s, query %q, from %s in %s", c.method, c.path, got, c.name, c.verb, c.tail, c.kubeVerb, c.query, aliceName, teamCluster)
		}
		if c.body != "" && fmt.Sprint(got.Input["size"]) == "" {
			t.Errorf("%s %s: the input did not arrive: %+v", c.method, c.path, got)
		}
	}

	// What does not reach the add-on: a stranger; a watch, which the add-on
	// refuses; undeclared subresources below one object, which kcp refuses
	// before routing; and status, which the add-on's authorizer refuses.
	for _, c := range []struct {
		who          *caller
		method, path string
		want         int
	}{
		{bob, http.MethodGet, base, http.StatusForbidden},
		{bob, http.MethodGet, base + "/w1/summary", http.StatusForbidden},
		{alice, http.MethodGet, base + "?watch=true", http.StatusForbidden},
		{alice, http.MethodGet, base + "/w1/more", http.StatusForbidden},
		{alice, http.MethodGet, base + "/w1/status", http.StatusForbidden},
	} {
		code, body, err := endpointRequest(ctx, c.who, c.method, c.path, "")
		if err != nil {
			t.Fatalf("%s %s: %v", c.method, c.path, err)
		}
		if code != c.want {
			t.Errorf("%s %s: %d %.200s, want %d", c.method, c.path, code, body, c.want)
		}
	}
}

// endpointRequest makes one request of who's at path on the hub, and
// returns the status and body. A body is JSON, a PATCH's a merge patch.
func endpointRequest(ctx context.Context, who *caller, method, path, body string) (int, string, error) {
	client, err := rest.HTTPClientFor(who.config(""))
	if err != nil {
		return 0, "", err
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, hub.url+path, reader)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Accept", "application/json")
	if body != "" {
		contentType := "application/json"
		if method == http.MethodPatch {
			contentType = "application/merge-patch+json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), err
}
