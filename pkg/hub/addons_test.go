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

package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
)

type fakeModule string

func (m fakeModule) Name() string { return string(m) }
func (fakeModule) Start(context.Context, module.Options) (module.Mount, error) {
	return module.Mount{}, nil
}

func TestHostedAddonsAreValidated(t *testing.T) {
	valid := func() *Options {
		return &Options{
			AddonModules:           []module.Module{fakeModule("ai"), fakeModule("mcp")},
			HostedAddons:           []string{"ai"},
			HostedAddonKubeconfigs: map[string]string{"ai": "/ai.kubeconfig", "mcp": "/mcp.kubeconfig"},
			AddonKCPClientCAFile:   "/kcp-client-ca.crt",
		}
	}
	if err := valid().validateHostedAddons(); err != nil {
		t.Fatalf("valid options: %v", err)
	}
	if err := (&Options{}).validateHostedAddons(); err != nil {
		t.Fatalf("no hosted add-ons: %v", err)
	}

	for name, tc := range map[string]struct {
		change func(*Options)
		want   string
	}{
		"no kcp client CA":   {func(o *Options) { o.AddonKCPClientCAFile = "" }, "--addon-kcp-client-ca-file"},
		"not carried":        {func(o *Options) { o.HostedAddons = []string{"edges"} }, `no add-on "edges"`},
		"no kubeconfig":      {func(o *Options) { delete(o.HostedAddonKubeconfigs, "ai") }, "no --hosted-addon-kubeconfig"},
		"one of the hub's":   {func(o *Options) { o.HostedAddons = []string{"mcp"} }, "hub's own virtual workspaces"},
		"not a path segment": {func(o *Options) { o.HostedAddons = []string{"a/b"} }, "cannot be a path segment"},
	} {
		t.Run(name, func(t *testing.T) {
			o := valid()
			tc.change(o)
			err := o.validateHostedAddons()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error saying %q", err, tc.want)
			}
		})
	}
}

// Every hub prefix the front proxy routes is reserved: a hosted add-on can
// never be mounted where anyone reaches the hub through the proxy.
func TestNoHostedAddonPathIsRoutedByTheFrontProxy(t *testing.T) {
	for _, prefix := range virtualWorkspacePrefixes {
		name := strings.TrimPrefix(prefix, "/services/")
		if err := module.ValidateHostedName(name); err == nil {
			t.Errorf("%s is routed by the front proxy, but an add-on may be named %q", prefix, name)
		}
	}
}

func TestHostedAddonPathsAreLongRunning(t *testing.T) {
	hosted := hostedAddons{prefixes: []string{"/services/ai"}}
	for path, want := range map[string]bool{
		"/services/ai/clusters/x/apis/ai.railgrid.ai/v1alpha1/mcp": true,
		"/services/ai":           true,
		"/services/aix/clusters": false,
		"/services/tenancy/x":    false,
	} {
		if got := hosted.servesHostedAddon(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("%s: hosted %v, want %v", path, got, want)
		}
	}
}

// A hosted add-on's request reaches the chain without the browser's Origin,
// so that the chain's CORS filter does not mark a response kcp marks too; the
// hub's own paths keep it.
func TestHostedAddonRequestsLoseTheOrigin(t *testing.T) {
	hosted := hostedAddons{prefixes: []string{"/services/ai"}}
	for path, want := range map[string]string{
		"/services/ai/clusters/x/apis/ai.railgrid.ai/v1alpha1/modelproviders/openai/test": "",
		"/services/authentication/config":                                                 "https://console.example",
	} {
		var got string
		handler := hosted.withoutOrigin(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Origin")
		}))
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Origin", "https://console.example")
		handler.ServeHTTP(httptest.NewRecorder(), r)
		if got != want {
			t.Errorf("%s: Origin %q, want %q", path, got, want)
		}
	}
}

func TestEmbeddedKCPLoopback(t *testing.T) {
	for _, tc := range []struct {
		embedded bool
		bind     string
		want     string
	}{
		{embedded: false, bind: "0.0.0.0", want: ""},
		{embedded: true, bind: "0.0.0.0", want: "127.0.0.1:6443"},
		{embedded: true, bind: "::", want: "127.0.0.1:6443"},
		{embedded: true, bind: "", want: "127.0.0.1:6443"},
		{embedded: true, bind: "127.0.0.1", want: "127.0.0.1:6443"},
		{embedded: true, bind: "10.0.0.5", want: "10.0.0.5:6443"},
	} {
		o := &Options{EmbeddedKCP: tc.embedded, KCPBindAddress: tc.bind, KCPSecurePort: 6443}
		if got := o.embeddedKCPLoopback(); got != tc.want {
			t.Errorf("embedded=%v bind=%q: got %q, want %q", tc.embedded, tc.bind, got, tc.want)
		}
	}
}

func TestLoopbackConfig(t *testing.T) {
	// kcp at loopback: a TLS server; the config names another address.
	var paths []string
	kcp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer kcp.Close()
	loopback := strings.TrimPrefix(kcp.URL, "https://")

	in := &rest.Config{
		Host:            "https://railgrid-hub.railgrid.svc:6443/clusters/root:railgrid:system:addons:edges",
		BearerToken:     "token",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	}
	out, err := loopbackConfig(in, loopback)
	if err != nil {
		t.Fatal(err)
	}
	if out.Host != in.Host || out.BearerToken != "token" {
		t.Errorf("the URL or the credentials changed: %q", out.Host)
	}
	if in.Dial != nil {
		t.Error("the input config was changed")
	}
	client, err := rest.HTTPClientFor(out)
	if err != nil {
		t.Fatal(err)
	}
	// The workspace's address and a virtual workspace URL on the same
	// address both land on loopback.
	for _, u := range []string{
		out.Host + "/version",
		"https://railgrid-hub.railgrid.svc:6443/services/apiexport/abc/edges.providers.railgrid.ai/clusters/*/api",
	} {
		resp, err := client.Get(u)
		if err != nil {
			t.Fatalf("GET %s: %v", u, err)
		}
		_ = resp.Body.Close()
	}
	if len(paths) != 2 || !strings.HasPrefix(paths[1], "/services/apiexport/") {
		t.Errorf("loopback kcp served %v", paths)
	}

	if _, err := loopbackConfig(&rest.Config{Host: "::bad"}, loopback); err == nil {
		t.Error("a server that is not a URL was accepted")
	}
}
