// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// lines is env as text, one variable a line: NAME=value, or where the value
// comes from.
func lines(env []corev1.EnvVar) []string {
	var out []string
	for _, v := range env {
		switch {
		case v.ValueFrom == nil:
			out = append(out, v.Name+"="+v.Value)
		case v.ValueFrom.SecretKeyRef != nil:
			out = append(out, v.Name+"=<secret "+v.ValueFrom.SecretKeyRef.Name+"/"+v.ValueFrom.SecretKeyRef.Key+">")
		case v.ValueFrom.FieldRef != nil:
			out = append(out, v.Name+"=<field "+v.ValueFrom.FieldRef.FieldPath+">")
		default:
			out = append(out, v.Name+"=<?>")
		}
	}
	return out
}

func diff(t *testing.T, got []corev1.EnvVar, want []string) {
	t.Helper()
	if rendered := lines(got); !slices.Equal(rendered, want) {
		t.Fatalf("env:\n  %s\nwant:\n  %s", strings.Join(rendered, "\n  "), strings.Join(want, "\n  "))
	}
}

func databaseSecret(name string) *corev1.SecretKeySelector {
	return &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: "url"}
}

// TestServeEnv is the whole environment of each add-on's server, for an
// installation with everything the operator can give it.
func TestServeEnv(t *testing.T) {
	const kubeconfig = "/etc/railgrid/kubeconfig/kubeconfig"
	const external = "https://api.example.com"
	const console = "https://console.example.com"
	for _, tc := range []struct {
		name string
		in   ServeInput
		want []string
	}{
		{
			name: "edges",
			in: ServeInput{
				KubeconfigPath: kubeconfig, ExternalURL: external, ExternalCAFile: "/etc/railgrid/ca/ca.crt",
				Config: []byte(`{"allowUnverifiedSSHHostKey": true}`),
			},
			want: []string{
				"RAILGRID_PROVIDER_KUBECONFIG=" + kubeconfig,
				"PORT=8088",
				"RAILGRID_HUB_EXTERNAL_URL=" + external,
				"RAILGRID_HUB_CA_FILE=/etc/railgrid/ca/ca.crt",
				"POD_NAME=<field metadata.name>",
				"POD_IP=<field status.podIP>",
				"EDGES_INTERNAL_PORT=8090",
				"RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY=true",
			},
		},
		{
			name: "code",
			in: ServeInput{
				KubeconfigPath: kubeconfig, ExternalURL: external, ConsoleURL: console, DataDir: "/var/lib/railgrid",
				Config: []byte(`{"bundleStore": "s3", "s3Endpoint": "s3.example.com", "s3Bucket": "code", "s3UseSSL": false}`),
				ExtraEnv: []corev1.EnvVar{{Name: "GITHUB_OAUTH_CLIENT_SECRET", ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "github"}, Key: "secret"},
				}}},
			},
			want: []string{
				"RAILGRID_PROVIDER_KUBECONFIG=" + kubeconfig,
				"PORT=8083",
				"RAILGRID_CONSOLE_URL=" + console,
				"CODE_COMMIT_BUNDLE_DIR=/var/lib/railgrid/bundles",
				"CODE_BUNDLE_STORE=s3",
				"CODE_S3_ENDPOINT=s3.example.com",
				"CODE_S3_BUCKET=code",
				"CODE_S3_USE_SSL=false",
				"GITHUB_OAUTH_CLIENT_SECRET=<secret github/secret>",
			},
		},
		{
			name: "infrastructure",
			in: ServeInput{
				KubeconfigPath: kubeconfig, ExternalURL: external,
				TLSCertFile: "/etc/railgrid/tls/tls.crt", TLSKeyFile: "/etc/railgrid/tls/tls.key",
				Runtime: &RuntimeInput{
					KubeconfigPath: "/etc/railgrid/runtime/kubeconfig",
					GatewayName:    "apps", GatewayNamespace: "gateway-system",
					AppBaseDomain: "apps.example.com", AppPublicPort: 8443,
					AddonGatewayName: "addons", AddonGatewayNamespace: "envoy-gateway-system",
					AddonBaseDomain: "addons.example.com", AddonPort: 9443,
					AddonEndpointCACertFile: "/etc/railgrid/addon-endpoint-ca/tls.crt",
					AddonEndpointCAKeyFile:  "/etc/railgrid/addon-endpoint-ca/tls.key",
				},
				// seedTemplates is init's; the sandbox images are both's.
				Config: []byte(`{
					"seedTemplates": false,
					"codingSandboxEnabled": true,
					"devImageUniversal": "ghcr.io/railgrid/dev@sha256:1",
					"tenantNetworkPolicyEnabled": true,
					"tenantNetworkPolicyAllowedNamespaces": ["kube-system", "monitoring"]
				}`),
			},
			want: []string{
				"RAILGRID_PROVIDER_KUBECONFIG=" + kubeconfig,
				"PORT=8084",
				"RAILGRID_INFRASTRUCTURE_TLS_CERT_FILE=/etc/railgrid/tls/tls.crt",
				"RAILGRID_INFRASTRUCTURE_TLS_KEY_FILE=/etc/railgrid/tls/tls.key",
				"KRO_KUBECONFIG=/etc/railgrid/runtime/kubeconfig",
				"RAILGRID_APP_BASE_DOMAIN=apps.example.com",
				"RAILGRID_GATEWAY_NAME=apps",
				"RAILGRID_GATEWAY_NAMESPACE=gateway-system",
				"RAILGRID_APP_PUBLIC_PORT=8443",
				"RAILGRID_ADDON_GATEWAY_NAME=addons",
				"RAILGRID_ADDON_GATEWAY_NAMESPACE=envoy-gateway-system",
				"RAILGRID_ADDON_PUBLIC_PORT=9443",
				"RAILGRID_ADDON_BASE_DOMAIN=addons.example.com",
				"RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE=/etc/railgrid/addon-endpoint-ca/tls.crt",
				"RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE=/etc/railgrid/addon-endpoint-ca/tls.key",
				"RAILGRID_CODING_SANDBOX_ENABLED=true",
				"RAILGRID_DEV_IMAGE_UNIVERSAL=ghcr.io/railgrid/dev@sha256:1",
				"RAILGRID_TENANT_NETWORK_POLICY_ENABLED=true",
				"RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_NAMESPACES=kube-system,monitoring",
			},
		},
		{
			name: "ai",
			in: ServeInput{
				KubeconfigPath: kubeconfig, ExternalURL: external, DataDir: "/var/lib/railgrid",
				Config: []byte(`{"allowPrivateEndpoints": false}`),
			},
			want: []string{
				"RAILGRID_PROVIDER_KUBECONFIG=" + kubeconfig,
				"PORT=8085",
				"RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=false",
			},
		},
		{
			name: "agents",
			in: ServeInput{
				KubeconfigPath: kubeconfig, ExternalURL: external, DataDir: "/var/lib/railgrid",
				Database:  databaseSecret("agents-database"),
				PublicURL: "https://agents.example.com",
				Config:    []byte(`{"blobStore": "s3", "s3Endpoint": "s3.example.com", "s3Bucket": "agents", "s3CreateBucket": true}`),
				ExtraEnv:  []corev1.EnvVar{{Name: "AGENTS_INBOUND_KEY", Value: "k"}},
			},
			want: []string{
				"RAILGRID_PROVIDER_KUBECONFIG=" + kubeconfig,
				"PORT=8089",
				"RAILGRID_HUB_EXTERNAL_URL=" + external,
				"RAILGRID_ACTIONS_EXTERNAL_URL=" + external,
				"AGENTS_PUBLIC_ADDR=:8093",
				"AGENTS_DATABASE_URL=<secret agents-database/url>",
				"AGENTS_BLOB_DIR=/var/lib/railgrid/blobs",
				"AGENTS_WORKSPACE_ROOT=/var/lib/railgrid/workspaces",
				"AGENTS_BLOB_STORE=s3",
				"AGENTS_S3_ENDPOINT=s3.example.com",
				"AGENTS_S3_BUCKET=agents",
				"AGENTS_S3_CREATE_BUCKET=true",
				"AGENTS_PUBLIC_URL=https://agents.example.com",
				"AGENTS_INBOUND_KEY=k",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, ok := Get(tc.name)
			if !ok {
				t.Fatal("not in the catalog")
			}
			got, err := entry.ServeEnv(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			diff(t, got, tc.want)
			seen := map[string]bool{}
			for _, v := range got {
				if seen[v.Name] {
					t.Errorf("%s is set twice", v.Name)
				}
				seen[v.Name] = true
			}
			if args := entry.ServeArgs(); !slices.Equal(args, []string{"serve"}) {
				t.Errorf("args = %v", args)
			}
		})
	}
	if len(Names()) != 5 {
		t.Fatalf("the catalog has %d add-ons and this test five", len(Names()))
	}
}

func TestServeEnvMinimal(t *testing.T) {
	// The least each add-on's server is given: its kubeconfig and, where it
	// is required, kcp's public address.
	for _, name := range Names() {
		entry, _ := Get(name)
		in := ServeInput{KubeconfigPath: "/k"}
		if name == "edges" {
			if _, err := entry.ServeEnv(in); err == nil || !strings.Contains(err.Error(), ExternalURLEnv) {
				t.Errorf("edges without kcp's public address: %v", err)
			}
			in.ExternalURL = "https://console.example.com"
		}
		got, err := entry.ServeEnv(in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, v := range got {
			if s, ok := entry.Setting(v.Name); !ok || s.Source != FromOperator || !s.Serve {
				t.Errorf("%s: %s is set with no input asking for it", name, v.Name)
			}
		}
	}
}

func TestServeEnvRefusals(t *testing.T) {
	for _, tc := range []struct {
		what, addon string
		in          ServeInput
		want        string
	}{
		{"no kubeconfig", "ai", ServeInput{}, "kubeconfig"},
		{"a certificate without its key", "ai", ServeInput{KubeconfigPath: "/k", TLSCertFile: "/c"}, "only one"},
		{"a database for an add-on without one", "ai", ServeInput{KubeconfigPath: "/k", Database: databaseSecret("d")}, "no database"},
		{"a runtime cluster for an add-on without one", "code", ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{KubeconfigPath: "/r"}}, "no runtime cluster"},
		{"a runtime cluster without a kubeconfig", "infrastructure", ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{}}, "no kubeconfig"},
		{"half a Gateway", "infrastructure", ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{KubeconfigPath: "/r", GatewayName: "g"}}, "name and a namespace"},
		{"half an add-on Gateway", "infrastructure", ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{KubeconfigPath: "/r", AddonGatewayNamespace: "n"}}, "name and a namespace"},
		{"half an endpoint CA", "infrastructure", ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{KubeconfigPath: "/r", AddonEndpointCACertFile: "/c"}}, "certificate and a key"},
		{"an unknown config key", "ai", ServeInput{KubeconfigPath: "/k", Config: []byte(`{"allowPrivate": true}`)}, "unknown key"},
		{"env setting the port", "ai", ServeInput{KubeconfigPath: "/k", ExtraEnv: []corev1.EnvVar{{Name: "PORT", Value: "1"}}}, "operator sets PORT"},
		{"env setting the database", "agents", ServeInput{KubeconfigPath: "/k", ExtraEnv: []corev1.EnvVar{{Name: "AGENTS_DATABASE_URL", Value: "x"}}}, "operator sets AGENTS_DATABASE_URL"},
		{"env setting the runtime cluster", "infrastructure", ServeInput{KubeconfigPath: "/k", ExtraEnv: []corev1.EnvVar{{Name: "KRO_KUBECONFIG", Value: "x"}}}, "operator sets KRO_KUBECONFIG"},
	} {
		entry, _ := Get(tc.addon)
		if _, err := entry.ServeEnv(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one saying %q", tc.what, err, tc.want)
		}
	}
}

func TestServeEnvPrecedence(t *testing.T) {
	entry, _ := Get("agents")
	// The config's public URL wins over the one the operator worked out, and
	// env wins over the config.
	got, err := entry.ServeEnv(ServeInput{
		KubeconfigPath: "/k", PublicURL: "https://derived.example.com",
		Config: []byte(`{"publicURL": "https://config.example.com"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if last := lines(got)[len(got)-1]; last != "AGENTS_PUBLIC_URL=https://config.example.com" {
		t.Fatalf("config over derived: %s", last)
	}
	got, err = entry.ServeEnv(ServeInput{
		KubeconfigPath: "/k",
		Config:         []byte(`{"publicURL": "https://config.example.com"}`),
		ExtraEnv:       []corev1.EnvVar{{Name: "AGENTS_PUBLIC_URL", Value: "https://env.example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	diff(t, got, []string{"RAILGRID_PROVIDER_KUBECONFIG=/k", "PORT=8089", "AGENTS_PUBLIC_ADDR=:8093", "AGENTS_PUBLIC_URL=https://env.example.com"})

	// 443 is what an app's URL implies; it is not appended.
	infrastructure, _ := Get("infrastructure")
	got, err = infrastructure.ServeEnv(ServeInput{KubeconfigPath: "/k", Runtime: &RuntimeInput{KubeconfigPath: "/r", AppPublicPort: 443}})
	if err != nil {
		t.Fatal(err)
	}
	diff(t, got, []string{"RAILGRID_PROVIDER_KUBECONFIG=/k", "PORT=8084", "KRO_KUBECONFIG=/r"})
}

func TestInit(t *testing.T) {
	for _, name := range Names() {
		entry, _ := Get(name)
		in := InitInput{
			AdminKubeconfigPath:   "/etc/railgrid/admin/kubeconfig",
			URL:                   "http://" + name + ".railgrid.svc",
			WriteKubeconfigSecret: name + "-kubeconfig",
		}
		args, err := entry.InitArgs(in)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"init", "--url=" + in.URL, "--write-kubeconfig-secret=" + name + "-kubeconfig"}; !slices.Equal(args, want) {
			t.Errorf("%s: args = %v, want %v", name, args, want)
		}
		env, err := entry.InitEnv(in)
		if err != nil {
			t.Fatal(err)
		}
		diff(t, env, []string{"KUBECONFIG=/etc/railgrid/admin/kubeconfig"})
	}

	entry, _ := Get("infrastructure")
	in := InitInput{
		AdminKubeconfigPath: "/admin", URL: "https://infrastructure.railgrid.svc:8084",
		WriteKubeconfigSecret: "railgrid/infrastructure-kubeconfig", WriteKubeconfigFile: "/out/kubeconfig",
		// Of these init reads the seeding and the sandbox; the network
		// policy is the server's.
		Config:   []byte(`{"seedTemplates": false, "codingSandboxEnabled": true, "devAgentImage": "ghcr.io/railgrid/agent@sha256:2", "tenantNetworkPolicyEnabled": true}`),
		ExtraEnv: []corev1.EnvVar{{Name: "RAILGRID_DEV_IMAGE_UNIVERSAL", Value: "ghcr.io/railgrid/dev@sha256:1"}},
	}
	args, err := entry.InitArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"init", "--url=https://infrastructure.railgrid.svc:8084", "--write-kubeconfig-secret=railgrid/infrastructure-kubeconfig", "--write-kubeconfig=/out/kubeconfig"}; !slices.Equal(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
	env, err := entry.InitEnv(in)
	if err != nil {
		t.Fatal(err)
	}
	diff(t, env, []string{
		"KUBECONFIG=/admin",
		"INFRASTRUCTURE_SKIP_SEED_TEMPLATES=true",
		"RAILGRID_CODING_SANDBOX_ENABLED=true",
		"RAILGRID_DEV_AGENT_IMAGE=ghcr.io/railgrid/agent@sha256:2",
		"RAILGRID_DEV_IMAGE_UNIVERSAL=ghcr.io/railgrid/dev@sha256:1",
	})

	if _, err := entry.InitArgs(InitInput{}); err == nil {
		t.Error("init without a URL: want an error")
	}
	if _, err := entry.InitEnv(InitInput{URL: "http://x"}); err == nil {
		t.Error("init without a kubeconfig: want an error")
	}
	if _, err := entry.InitEnv(InitInput{AdminKubeconfigPath: "/admin", ExtraEnv: []corev1.EnvVar{{Name: "KUBECONFIG", Value: "/other"}}}); err == nil {
		t.Error("init with env setting its kubeconfig: want an error")
	}
	if _, err := entry.InitEnv(InitInput{AdminKubeconfigPath: "/admin", Config: []byte(`{"seed": false}`)}); err == nil {
		t.Error("init with an unknown config key: want an error")
	}
}

func TestConfigEnv(t *testing.T) {
	for _, name := range Names() {
		entry, _ := Get(name)
		for _, raw := range []string{"", "null", "{}", "  "} {
			if env, err := entry.ConfigEnv([]byte(raw)); err != nil || len(env) != 0 {
				t.Errorf("%s: config %q: %v, %v", name, raw, env, err)
			}
		}
		_, err := entry.ConfigEnv([]byte(`{"noSuchKey": 1, "another": 2}`))
		if err == nil || !strings.Contains(err.Error(), "unknown key(s) another, noSuchKey") {
			t.Errorf("%s: unknown keys: %v", name, err)
		}
		// The error says what the add-on does take.
		for _, key := range entry.ConfigKeys() {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("%s: the error does not offer %s: %v", name, key, err)
			}
		}
		// A variable's name is not a key.
		for _, key := range entry.Config {
			if _, err := entry.ConfigEnv([]byte(`{"` + key.Env + `": "x"}`)); err == nil {
				t.Errorf("%s: %s taken as a config key", name, key.Env)
			}
		}
	}

	infrastructure, _ := Get("infrastructure")
	code, _ := Get("code")
	for _, tc := range []struct {
		what  string
		entry Entry
		raw   string
		want  []string
		err   string
	}{
		{what: "a key that says what to do, for a variable that says what to skip", entry: infrastructure,
			raw: `{"seedTemplates": true}`, want: []string{"INFRASTRUCTURE_SKIP_SEED_TEMPLATES=false"}},
		{what: "a list", entry: infrastructure,
			raw: `{"tenantNetworkPolicyAllowedCIDRs": ["10.0.0.0/8", "192.168.0.0/16"]}`, want: []string{"RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_CIDRS=10.0.0.0/8,192.168.0.0/16"}},
		{what: "an empty list", entry: infrastructure,
			raw: `{"tenantNetworkPolicyAllowedCIDRs": []}`, want: []string{"RAILGRID_TENANT_NETWORK_POLICY_ALLOWED_CIDRS="}},
		{what: "the entry's order, not the object's", entry: code,
			raw:  `{"s3Bucket": "b", "bundleStore": "s3", "githubOAuthRedirectURL": "https://x/cb"}`,
			want: []string{"GITHUB_OAUTH_REDIRECT_URL=https://x/cb", "CODE_BUNDLE_STORE=s3", "CODE_S3_BUCKET=b"}},
		{what: "a string for a boolean", entry: infrastructure, raw: `{"codingSandboxEnabled": "true"}`, err: "want a boolean"},
		{what: "null for a boolean", entry: infrastructure, raw: `{"codingSandboxEnabled": null}`, err: "want a boolean"},
		{what: "a number for a string", entry: code, raw: `{"s3Bucket": 3}`, err: "want a string"},
		{what: "a string for a list", entry: infrastructure, raw: `{"tenantNetworkPolicyAllowedCIDRs": "10.0.0.0/8"}`, err: "want an array of strings"},
		{what: "a comma in a list item", entry: infrastructure, raw: `{"tenantNetworkPolicyAllowedNamespaces": ["a,b"]}`, err: "comma"},
		{what: "a value outside the enum", entry: code, raw: `{"bundleStore": "gcs"}`, err: "want one of file, s3"},
		{what: "an array", entry: code, raw: `["bundleStore"]`, err: "not a JSON object"},
		{what: "not JSON", entry: code, raw: `bundleStore: s3`, err: "not a JSON object"},
	} {
		env, err := tc.entry.ConfigEnv([]byte(tc.raw))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want one saying %q", tc.what, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.what, err)
			continue
		}
		if got := lines(env); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.what, got, tc.want)
		}
	}
}

func TestOrder(t *testing.T) {
	for _, tc := range []struct {
		what  string
		names []string
		want  []string
		err   string
	}{
		{what: "all five, backwards", names: []string{"agents", "ai", "infrastructure", "code", "edges"},
			want: []string{"ai", "infrastructure", "code", "edges", "agents"}},
		{what: "all five, in the catalog's order", names: Names(), want: Names()},
		{what: "independent add-ons keep their order", names: []string{"code", "edges", "ai"}, want: []string{"code", "edges", "ai"}},
		{what: "agents and what it requires", names: []string{"agents", "edges", "ai"}, want: []string{"edges", "ai", "agents"}},
		{what: "a name twice", names: []string{"ai", "edges", "ai"}, want: []string{"ai", "edges"}},
		{what: "nothing", names: nil, want: nil},
		{what: "a requirement left out", names: []string{"agents", "ai"}, err: `add-on "agents" requires "edges", which is not installed with it`},
		{what: "agents alone", names: []string{"agents"}, err: `add-on "agents" requires "ai"`},
		{what: "an unknown add-on", names: []string{"edges", "quickstart"}, err: `unknown add-on "quickstart"`},
	} {
		got, err := Order(tc.names)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want one saying %q", tc.what, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.what, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.what, got, tc.want)
		}
	}
}

// TestOrderCycle uses add-ons of its own: the five real ones cannot require
// each other in a circle and still install.
func TestOrderCycle(t *testing.T) {
	graph := func(edges map[string][]string) func(string) ([]string, bool) {
		return func(name string) ([]string, bool) {
			required, ok := edges[name]
			return required, ok
		}
	}
	for _, tc := range []struct {
		what  string
		edges map[string][]string
		names []string
		err   string
	}{
		{"two", map[string][]string{"a": {"b"}, "b": {"a"}}, []string{"a", "b"}, "a -> b -> a"},
		{"itself", map[string][]string{"a": {"a"}}, []string{"a"}, "a -> a"},
		{"three, behind one that is fine and one that waits on them",
			map[string][]string{"ok": nil, "waits": {"a"}, "a": {"b"}, "b": {"c"}, "c": {"a"}},
			[]string{"ok", "waits", "a", "b", "c"}, "a -> b -> c -> a"},
	} {
		_, err := order(tc.names, graph(tc.edges))
		if err == nil || !strings.Contains(err.Error(), "in a circle: "+tc.err) {
			t.Errorf("%s: error %v, want the circle %s", tc.what, err, tc.err)
		}
	}
	got, err := order([]string{"c", "b", "a"}, graph(map[string][]string{"a": nil, "b": {"a"}, "c": {"b", "a"}}))
	if err != nil || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("a chain: %v, %v", got, err)
	}
}

func TestCheckReplicas(t *testing.T) {
	env := func(name string, in ServeInput) (Entry, []corev1.EnvVar) {
		t.Helper()
		entry, _ := Get(name)
		in.KubeconfigPath, in.ExternalURL = "/k", "https://console.example.com"
		rendered, err := entry.ServeEnv(in)
		if err != nil {
			t.Fatal(err)
		}
		return entry, rendered
	}
	s3 := func(prefix string) []byte {
		return []byte(`{"` + prefix + `Store": "s3", "s3Endpoint": "s3.example.com", "s3Bucket": "b"}`)
	}
	for _, tc := range []struct {
		what, addon string
		in          ServeInput
		replicas    int32
		err         string
	}{
		{what: "edges as rendered", addon: "edges", replicas: 3},
		{what: "ai", addon: "ai", replicas: 3},
		{what: "infrastructure", addon: "infrastructure", replicas: 2},
		{what: "code on the file store", addon: "code", replicas: 2, err: "CODE_BUNDLE_STORE=s3"},
		{what: "code on the file store, once", addon: "code", replicas: 1},
		{what: "code on s3", addon: "code", in: ServeInput{Config: s3("bundle")}, replicas: 2},
		{what: "agents in memory", addon: "agents", in: ServeInput{Config: s3("blob")}, replicas: 2, err: "AGENTS_DATABASE_URL"},
		{what: "agents on the file blob store", addon: "agents", in: ServeInput{Database: databaseSecret("d")}, replicas: 2, err: "AGENTS_BLOB_STORE=s3"},
		{what: "agents with both", addon: "agents", in: ServeInput{Database: databaseSecret("d"), Config: s3("blob")}, replicas: 4},
	} {
		entry, rendered := env(tc.addon, tc.in)
		err := entry.CheckReplicas(tc.replicas, rendered)
		switch {
		case tc.err == "" && err != nil:
			t.Errorf("%s: %v", tc.what, err)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%s: error %v, want one saying %q", tc.what, err, tc.err)
		}
	}
	// What a container gets is the last of a name.
	code, _ := Get("code")
	if err := code.CheckReplicas(2, []corev1.EnvVar{{Name: "CODE_BUNDLE_STORE", Value: "s3"}, {Name: "CODE_BUNDLE_STORE", Value: "file"}}); err == nil {
		t.Error("the last CODE_BUNDLE_STORE is file: want an error")
	}
	single := Entry{Name: "single", Replicas: Replicas{Max: 1, Description: "one replica"}}
	if err := single.CheckReplicas(1, nil); err != nil {
		t.Errorf("single replica: %v", err)
	}
	if err := single.CheckReplicas(2, nil); err == nil || !strings.Contains(err.Error(), "at most 1") {
		t.Errorf("single with 2 replicas: error %v, want one saying \"at most 1\"", err)
	}
}

func TestPortsAndProbes(t *testing.T) {
	names := func(ports []corev1.ContainerPort) []string {
		var out []string
		for _, p := range ports {
			out = append(out, p.Name)
		}
		return out
	}
	edges, _ := Get("edges")
	if got := names(edges.ContainerPorts()); !slices.Equal(got, []string{"http", "peers", "metrics"}) {
		t.Errorf("edges container ports: %v", got)
	}
	// Replicas reach each other by pod IP: the relay is in no Service.
	if ports := edges.ServicePorts(); len(ports) != 1 || ports[0].Port != 8088 || ports[0].TargetPort.StrVal != "http" {
		t.Errorf("edges Service ports: %v", ports)
	}
	if _, public := edges.PublicListener(); public {
		t.Error("edges has no public listener: agents come through kcp")
	}

	agents, _ := Get("agents")
	if got := names(agents.ContainerPorts()); !slices.Equal(got, []string{"http", "public", "metrics"}) {
		t.Errorf("agents container ports: %v", got)
	}
	if ports := agents.ServicePorts(); len(ports) != 2 || ports[1].Name != "public" || ports[1].Port != 8093 {
		t.Errorf("agents Service ports: %v", ports)
	}
	public, ok := agents.PublicListener()
	if !ok || public.URLEnv != "AGENTS_PUBLIC_URL" || len(public.Paths) == 0 {
		t.Errorf("agents public listener: %+v", public)
	}

	for _, name := range []string{"code", "infrastructure", "ai"} {
		entry, _ := Get(name)
		if len(entry.ContainerPorts()) != 2 || len(entry.ServicePorts()) != 1 {
			t.Errorf("%s: ports %v, %v", name, entry.ContainerPorts(), entry.ServicePorts())
		}
	}

	ready, live := agents.ReadinessProbe(false), agents.LivenessProbe(true)
	if ready.HTTPGet.Path != "/readyz" || ready.HTTPGet.Scheme != corev1.URISchemeHTTP || ready.HTTPGet.Port.StrVal != "http" {
		t.Errorf("readiness probe: %+v", ready.HTTPGet)
	}
	if live.HTTPGet.Path != "/livez" || live.HTTPGet.Scheme != corev1.URISchemeHTTPS {
		t.Errorf("liveness probe: %+v", live.HTTPGet)
	}

	if got := agents.SecretSettings(); !slices.Equal(got, []string{"AGENTS_DATABASE_URL", "AGENTS_INBOUND_KEY", "AGENTS_SLACK_OAUTH_CLIENT_SECRET", "AGENTS_S3_ACCESS_KEY_ID", "AGENTS_S3_SECRET_ACCESS_KEY"}) {
		t.Errorf("agents secrets: %v", got)
	}
	if ai, _ := Get("ai"); ai.Database != nil || len(ai.SecretSettings()) != 0 || ai.RuntimeCluster {
		t.Error("ai has no database, no secret and no runtime cluster")
	}
	if agents.Workspace() != "root:railgrid:system:addons:agents" || agents.URLEnv() != "RAILGRID_AGENTS_URL" {
		t.Errorf("agents workspace %s, URL variable %s", agents.Workspace(), agents.URLEnv())
	}
}

// TestCustom is the entry of an add-on the catalog does not know: the common
// contract, its requirements and its database, and nothing else.
func TestCustom(t *testing.T) {
	const (
		kubeconfig = "/etc/railgrid/kubeconfig/kubeconfig"
		external   = "https://console.example.com"
	)
	bare := Custom("mine", CustomInput{})
	if bare.Port != DefaultCustomPort || bare.Database != nil || len(bare.Requires) != 0 || bare.Name != "mine" {
		t.Errorf("a custom add-on with nothing set: %+v", bare)
	}
	if bare.Workspace() != "root:railgrid:system:addons:mine" {
		t.Errorf("workspace is %q", bare.Workspace())
	}
	if bare.UsesExternalCA() || bare.DurableDataDirs() {
		t.Error("a custom add-on reads no CA bundle and has no data directory")
	}
	env, err := bare.ServeEnv(ServeInput{KubeconfigPath: kubeconfig, ExternalURL: external, ExtraEnv: []corev1.EnvVar{{Name: "MINE", Value: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	diff(t, env, []string{
		addon.EnvKubeconfig + "=" + kubeconfig,
		"PORT=8080",
		"RAILGRID_HUB_EXTERNAL_URL=" + external,
		"MINE=x",
	})
	if _, err := bare.ServeEnv(ServeInput{KubeconfigPath: kubeconfig, Database: databaseSecret("mine-database")}); err == nil {
		t.Error("a database was accepted for a custom add-on that has none")
	}
	if _, err := bare.ServeEnv(ServeInput{KubeconfigPath: kubeconfig, ExtraEnv: []corev1.EnvVar{{Name: PortEnv, Value: "1"}}}); err == nil {
		t.Error("env set PORT, which the operator owns")
	}
	args, err := bare.InitArgs(InitInput{URL: "http://mine.ns.svc:8080", WriteKubeconfigSecret: "ns/mine-kubeconfig"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(args, " "); got != "init --url=http://mine.ns.svc:8080 --write-kubeconfig-secret=ns/mine-kubeconfig" {
		t.Errorf("init args: %s", got)
	}
	if probe := bare.ReadinessProbe(false); probe.HTTPGet.Path != ReadinessPath || probe.HTTPGet.Port.String() != ServingPortName {
		t.Errorf("readiness probe: %+v", probe.HTTPGet)
	}
	if ports := bare.ServicePorts(); len(ports) != 1 || ports[0].Port != 8080 {
		t.Errorf("service ports: %+v", ports)
	}

	full := Custom("my-addon", CustomInput{Port: 9000, Database: true, DatabaseEnv: "MY_DB", Requires: []string{"edges", "ai"}})
	if full.Port != 9000 || full.Database == nil || full.Database.Env != "MY_DB" || strings.Join(full.Requires, ",") != "edges,ai" {
		t.Errorf("a custom add-on with everything set: %+v", full)
	}
	env, err = full.ServeEnv(ServeInput{KubeconfigPath: kubeconfig, Database: databaseSecret("mine-database")})
	if err != nil {
		t.Fatal(err)
	}
	diff(t, env, []string{
		addon.EnvKubeconfig + "=" + kubeconfig,
		"PORT=9000",
		"MY_DB=<secret mine-database/url>",
	})
	if _, err := full.ServeEnv(ServeInput{KubeconfigPath: kubeconfig, ExtraEnv: []corev1.EnvVar{{Name: "MY_DB", Value: "postgres://"}}}); err == nil {
		t.Error("env set the database variable, which the operator owns")
	}
	// The default variable.
	if def := Custom("mine", CustomInput{Database: true}); def.Database.Env != DefaultCustomDatabaseEnv {
		t.Errorf("database variable defaults to %q", def.Database.Env)
	}
	// A name with a dash still gives variables a shell could hold.
	if got := full.URLEnv(); got != "RAILGRID_MY_ADDON_URL" {
		t.Errorf("URLEnv is %q", got)
	}
	// Changing the caller's slice afterwards changes nothing here.
	requires := []string{"edges"}
	entry := Custom("mine", CustomInput{Requires: requires})
	requires[0] = "code"
	if entry.Requires[0] != "edges" {
		t.Error("Custom kept the caller's slice")
	}
}

// TestCustomReadsTheSDKVariables holds a custom add-on's environment to the
// names the add-on SDK reads, and the catalog's own add-ons to theirs.
func TestCustomReadsTheSDKVariables(t *testing.T) {
	for got, want := range map[string]string{
		SDKKubeconfigEnv:  addon.EnvKubeconfig,
		SDKTLSCertEnv:     addon.EnvTLSCertFile,
		SDKTLSKeyEnv:      addon.EnvTLSKeyFile,
		SDKKCPClientCAEnv: addon.EnvKCPClientCAFile,
		SDKDatabaseEnv:    database.EnvURL,
		PortEnv:           addon.EnvPort,
	} {
		if got != want {
			t.Errorf("the operator passes %s where the SDK reads %s", got, want)
		}
	}

	custom := Custom("my-addon", CustomInput{Database: true})
	env, err := custom.ServeEnv(ServeInput{
		KubeconfigPath:  "/etc/railgrid/kubeconfig/kubeconfig",
		TLSCertFile:     "/etc/railgrid/tls/tls.crt",
		TLSKeyFile:      "/etc/railgrid/tls/tls.key",
		KCPClientCAFile: "/etc/railgrid/tls/ca.crt",
		Database:        databaseSecret("my-addon-database"),
	})
	if err != nil {
		t.Fatal(err)
	}
	diff(t, env, []string{
		addon.EnvKubeconfig + "=/etc/railgrid/kubeconfig/kubeconfig",
		"PORT=8080",
		addon.EnvTLSCertFile + "=/etc/railgrid/tls/tls.crt",
		addon.EnvTLSKeyFile + "=/etc/railgrid/tls/tls.key",
		addon.EnvKCPClientCAFile + "=/etc/railgrid/tls/ca.crt",
		database.EnvURL + "=<secret my-addon-database/url>",
	})

	edges, _ := Get("edges")
	if edges.SDK || edges.KubeconfigEnv() != ServeKubeconfigEnv || edges.TLSCertEnv() != "RAILGRID_EDGES_TLS_CERT_FILE" {
		t.Errorf("edges reads %s and %s", edges.KubeconfigEnv(), edges.TLSCertEnv())
	}
}

// TestDurableDataDirs pins which add-ons keep files that must outlive a pod.
func TestDurableDataDirs(t *testing.T) {
	want := map[string]bool{"agents": true}
	for _, name := range Names() {
		entry, _ := Get(name)
		if entry.DurableDataDirs() != want[name] {
			t.Errorf("%s: DurableDataDirs is %v, want %v", name, entry.DurableDataDirs(), want[name])
		}
		if entry.UsesExternalCA() != (name == "edges") {
			t.Errorf("%s: UsesExternalCA is %v", name, entry.UsesExternalCA())
		}
	}
}
