/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package kro

import (
	"context"
	"maps"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

func TestOpenAPIToSimpleSchema(t *testing.T) {
	raw := []byte(`{
		"type": "object",
		"properties": {
			"name":       {"type": "string", "description": "logical name"},
			"size":       {"type": "string", "enum": ["small","medium","large"], "default": "small"},
			"replicas":   {"type": "integer", "default": 1, "minimum": 1, "maximum": 10},
			"persistent": {"type": "boolean", "default": false}
		},
		"required": ["name"]
	}`)

	got, err := openAPIToSimpleSchema(raw)
	if err != nil {
		t.Fatalf("openAPIToSimpleSchema: %v", err)
	}

	want := map[string]string{
		"name":       `string | required=true description="logical name"`,
		"size":       `string | enum="small,medium,large" default="small"`,
		"replicas":   `integer | default=1 minimum=1 maximum=10`,
		"persistent": `boolean | default=false`,
	}
	for field, exp := range want {
		gotStr, ok := got[field].(string)
		if !ok {
			t.Errorf("field %q: not a string leaf: %#v", field, got[field])
			continue
		}
		if gotStr != exp {
			t.Errorf("field %q:\n  got:  %s\n  want: %s", field, gotStr, exp)
		}
	}
}

func TestOpenAPIToSimpleSchemaNested(t *testing.T) {
	raw := []byte(`{
		"type": "object",
		"properties": {
			"tls": {"type": "object", "properties": {"enabled": {"type": "boolean", "default": true}}}
		}
	}`)
	got, err := openAPIToSimpleSchema(raw)
	if err != nil {
		t.Fatalf("openAPIToSimpleSchema: %v", err)
	}
	nested, ok := got["tls"].(map[string]any)
	if !ok {
		t.Fatalf("tls: expected nested map, got %#v", got["tls"])
	}
	if nested["enabled"] != `boolean | default=true` {
		t.Errorf("tls.enabled: got %v", nested["enabled"])
	}
}

func TestOpenAPIToSimpleSchemaMap(t *testing.T) {
	raw := []byte(`{
		"type": "object",
		"properties": {
			"env":    {"type": "object", "additionalProperties": {"type": "string"}, "default": {}, "description": "env vars"},
			"limits": {"type": "object", "additionalProperties": {"type": "integer"}},
			"full":   {"type": "object", "additionalProperties": {"type": "string"}, "default": {"A": "b"}}
		}
	}`)
	got, err := openAPIToSimpleSchema(raw)
	if err != nil {
		t.Fatalf("openAPIToSimpleSchema: %v", err)
	}
	if got["env"] != `map[string]string | default={} description="env vars"` {
		t.Errorf("env: got %v", got["env"])
	}
	if got["limits"] != `map[string]integer` {
		t.Errorf("limits: got %v", got["limits"])
	}
	// Non-empty map defaults are inexpressible in kro's marker syntax (no
	// quote escaping) — the default must be dropped, never emitted corrupt.
	if got["full"] != `map[string]string` {
		t.Errorf("full: non-empty map default must be dropped, got %v", got["full"])
	}
}

func TestBuildRGD(t *testing.T) {
	tmpl := &infrav1alpha1.Template{}
	tmpl.Name = "redis-cache"
	tmpl.Spec.Version = "0.1.0"
	tmpl.Spec.InstanceCRD = infrav1alpha1.TemplateInstanceCRD{
		Group:    "infrastructure.railgrid.ai",
		Version:  "v1alpha1",
		Resource: "rediscaches",
		Kind:     "RedisCache",
	}
	tmpl.Spec.Schema = &runtime.RawExtension{Raw: []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)}
	tmpl.Spec.BackendConfig = &runtime.RawExtension{Raw: []byte(`{"resources":[{"id":"statefulset","template":{"apiVersion":"apps/v1","kind":"StatefulSet"}}]}`)}

	rgd, err := buildRGD(tmpl, testTokens())
	if err != nil {
		t.Fatalf("buildRGD: %v", err)
	}

	if rgd.GetAPIVersion() != rgdAPIVersion || rgd.GetKind() != rgdKind {
		t.Errorf("GVK = %s/%s", rgd.GetAPIVersion(), rgd.GetKind())
	}
	if rgd.GetName() != "redis-cache" {
		t.Errorf("name = %q", rgd.GetName())
	}
	if lbl := rgd.GetLabels()["railgrid.ai/template"]; lbl != "redis-cache" {
		t.Errorf("template label = %q", lbl)
	}

	assertNested := func(want string, fields ...string) {
		got, found, err := unstructured.NestedString(rgd.Object, fields...)
		if err != nil || !found {
			t.Errorf("%v: not found (err=%v)", fields, err)
			return
		}
		if got != want {
			t.Errorf("%v = %q, want %q", fields, got, want)
		}
	}
	assertNested("v1alpha1", "spec", "schema", "apiVersion")
	assertNested("infrastructure.railgrid.ai", "spec", "schema", "group")
	assertNested("RedisCache", "spec", "schema", "kind")
	assertNested("Namespaced", "spec", "schema", "scope")

	resources, found, err := unstructured.NestedSlice(rgd.Object, "spec", "resources")
	if err != nil || !found || len(resources) != 1 {
		t.Fatalf("spec.resources: found=%v len=%d err=%v", found, len(resources), err)
	}
}

func TestBuildRGDSubstitutesGatewayRef(t *testing.T) {
	tmpl := &infrav1alpha1.Template{}
	tmpl.Name = "application"
	tmpl.Spec.InstanceCRD = infrav1alpha1.TemplateInstanceCRD{
		Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "applications", Kind: "Application",
	}
	tmpl.Spec.Schema = &runtime.RawExtension{Raw: []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)}
	// A graph with an unconditional HTTPRoute is exposure "public"; anything
	// else is rejected as a marker that contradicts the graph.
	tmpl.Spec.Exposure = infrav1alpha1.ExposurePublic
	tmpl.Spec.BackendConfig = &runtime.RawExtension{Raw: []byte(`{"resources":[{"id":"httpRoute","template":{"apiVersion":"gateway.networking.k8s.io/v1","kind":"HTTPRoute","spec":{"parentRefs":[{"name":"${railgrid.gatewayName}","namespace":"${railgrid.gatewayNamespace}"}]}}}]}`)}

	rgd, err := buildRGD(tmpl, testTokens())
	if err != nil {
		t.Fatalf("buildRGD: %v", err)
	}
	resources, _, err := unstructured.NestedSlice(rgd.Object, "spec", "resources")
	if err != nil || len(resources) != 1 {
		t.Fatalf("spec.resources: len=%d err=%v", len(resources), err)
	}
	parentRefs, found, err := unstructured.NestedSlice(resources[0].(map[string]any), "template", "spec", "parentRefs")
	if err != nil || !found || len(parentRefs) != 1 {
		t.Fatalf("parentRefs not found: found=%v len=%d err=%v", found, len(parentRefs), err)
	}
	ref := parentRefs[0].(map[string]any)
	if ref["name"] != "cloudflare-tunnel" {
		t.Errorf("parentRefs[0].name = %q, want %q (token not substituted)", ref["name"], "cloudflare-tunnel")
	}
	if ref["namespace"] != "cfgate-system" {
		t.Errorf("parentRefs[0].namespace = %q, want %q (token not substituted)", ref["namespace"], "cfgate-system")
	}
}

func TestSubstituteTokensLeavesKroRefs(t *testing.T) {
	// kro's own ${...} references must survive substitution untouched.
	in := []byte(`{"a":"${schema.spec.name}","b":"${railgrid.gatewayName}","c":"${railgrid.gatewayNamespace}","d":"${svc.metadata.name}"}`)
	out := string(substituteTokens(in, map[string]string{gatewayNameToken: "my-gw", gatewayNamespaceToken: "my-ns"}))
	if want := `{"a":"${schema.spec.name}","b":"my-gw","c":"my-ns","d":"${svc.metadata.name}"}`; out != want {
		t.Errorf("substituteTokens = %s, want %s", out, want)
	}
}

func TestSubstituteTokensAppPublicPort(t *testing.T) {
	// The status.url CEL embeds the token inside a quoted CEL string; both
	// values must yield a valid expression.
	in := []byte(`{"url":"${\"https://\" + httpRoute.spec.hostnames[0] + \"${railgrid.appPublicPort}\"}"}`)

	// Local kind: RAILGRID_APP_PUBLIC_PORT=10443 → ":10443" suffix.
	out := string(substituteTokens(in, map[string]string{appPublicPortToken: ":10443"}))
	if want := `{"url":"${\"https://\" + httpRoute.spec.hostnames[0] + \":10443\"}"}`; out != want {
		t.Errorf("with port: substituteTokens = %s, want %s", out, want)
	}

	// Production (token unset in the caller's map): the placeholder must not
	// leak — it resolves to the empty string.
	out = string(substituteTokens(in, map[string]string{}))
	if want := `{"url":"${\"https://\" + httpRoute.spec.hostnames[0] + \"\"}"}`; out != want {
		t.Errorf("without port: substituteTokens = %s, want %s", out, want)
	}
}

func TestSubstituteTokensAddonGateway(t *testing.T) {
	in := []byte(`{"parent":"${railgrid.addonGatewayNamespace}/${railgrid.addonGatewayName}","url":"${railgrid.addonPublicPort}"}`)

	// No Gateway of their own: add-ons share the exposure Gateway and its port.
	out := string(substituteTokens(in, map[string]string{
		gatewayNameToken: "tunnel", gatewayNamespaceToken: "cfgate", appPublicPortToken: ":10443",
	}))
	if want := `{"parent":"cfgate/tunnel","url":":10443"}`; out != want {
		t.Errorf("shared Gateway: substituteTokens = %s, want %s", out, want)
	}

	// A Gateway of their own, on 443: its port, not the apps'.
	out = string(substituteTokens(in, map[string]string{
		gatewayNameToken: "tunnel", gatewayNamespaceToken: "cfgate", appPublicPortToken: ":10443",
		addonGatewayNameToken: "addons", addonGatewayNamespaceToken: "envoy", addonPublicPortToken: "",
	}))
	if want := `{"parent":"envoy/addons","url":""}`; out != want {
		t.Errorf("own Gateway: substituteTokens = %s, want %s", out, want)
	}

	// Half a Gateway is none.
	out = string(substituteTokens(in, map[string]string{addonGatewayNameToken: "addons"}))
	if want := `{"parent":"` + DefaultGatewayNamespace + `/` + DefaultGatewayName + `","url":""}`; out != want {
		t.Errorf("half a Gateway: substituteTokens = %s, want %s", out, want)
	}
}

// testTokens is the platform-config token map the backend builds from env (the
// exposure-layer Gateway parent + the dev-overlay images), for buildRGD tests.
func testTokens() map[string]string {
	tokens := map[string]string{
		gatewayNameToken:      DefaultGatewayName,
		gatewayNamespaceToken: DefaultGatewayNamespace,
	}
	maps.Copy(tokens, accessGateTokens())
	maps.Copy(tokens, devImageTokens())
	// Graph-build fixtures model the operator's secure universal-sandbox
	// configuration. The default token map remains mutable for ordinary
	// development and is validated separately when the universal template is
	// admitted.
	tokens[devImageTokenPrefix+"universal}"] = "ghcr.io/example/universal-dev@sha256:" + strings.Repeat("a", 64)
	tokens[devAgentImageToken] = "ghcr.io/example/dev-agent@sha256:" + strings.Repeat("b", 64)
	// A test binary is no release, so railgrid's own images have no default;
	// the fixtures name them as an operator would.
	tokens[devImageTokenPrefix+"addon}"] = testAddonDevImage
	tokens[accessProxyImageToken] = testAccessProxyImage
	return tokens
}

const (
	testAddonDevImage    = AddonDevImageRepository + ":v0.0.0-test"
	testAccessProxyImage = AccessProxyImageRepository + ":v0.0.0-test"
)

func TestAccessProxyImageTokenDefaultsAndOverrides(t *testing.T) {
	for _, image := range []string{"", "ghcr.io/example/access-proxy:v1.2.3", "ghcr.io/example/access-proxy@sha256:" + strings.Repeat("a", 64)} {
		t.Run(image, func(t *testing.T) {
			t.Setenv("RAILGRID_ACCESS_PROXY_IMAGE", image)
			// A build that is not a release has no default.
			want := image
			if got := accessGateTokens()[accessProxyImageToken]; got != want {
				t.Fatalf("access-proxy image = %q, want %q", got, want)
			}
		})
	}
}

func TestDevImageTokensUniversalDigestOverrideAndReleaseDefault(t *testing.T) {
	original := releaseVersion
	t.Cleanup(func() { releaseVersion = original })
	SetVersion("")
	t.Setenv("RAILGRID_DEV_IMAGE_UNIVERSAL", "ghcr.io/example/universal-dev@sha256:"+strings.Repeat("a", 64))
	tokens := devImageTokens()
	if got, want := tokens[devImageTokenPrefix+"universal}"], "ghcr.io/example/universal-dev@sha256:"+strings.Repeat("a", 64); got != want {
		t.Fatalf("universal dev image token = %q, want digest override %q", got, want)
	}

	t.Setenv("RAILGRID_DEV_IMAGE_UNIVERSAL", "")
	tokens = devImageTokens()
	if got, ok := tokens[devImageTokenPrefix+"universal}"]; ok {
		t.Fatalf("universal dev image of a build that is not a release = %q, want none", got)
	}
	SetVersion("v0.1.20")
	if got, want := devImageTokens()[devImageTokenPrefix+"universal}"], UniversalDevImageRepository+":v0.1.20"; got != want {
		t.Fatalf("universal dev image default = %q, want %q", got, want)
	}
}

func TestDevAgentImageDefaultFollowsReleaseVersion(t *testing.T) {
	original := releaseVersion
	t.Cleanup(func() { releaseVersion = original })
	t.Setenv("RAILGRID_DEV_AGENT_IMAGE", "")

	for _, tc := range []struct {
		version string
		want    string
	}{
		// Release builds pin the dev agent shipped in the same release.
		{"v0.1.20", DevAgentImageRepository + ":v0.1.20"},
		{" v0.1.20 ", DevAgentImageRepository + ":v0.1.20"},
		{"v0.0.1-rc1", DevAgentImageRepository + ":v0.0.1-rc1"},
		{"v1.2.3-rc.1", DevAgentImageRepository + ":v1.2.3-rc.1"},
		// Local / unreleased builds have no default: no tag but a release's
		// is published (the dev loop side-loads its own).
		{"", ""},
		{"dev", ""},
		{"0.1.20", ""},
		{"v0.1.20-4-gabcdef1", ""},
		{"v0.1.20-dirty", ""},
		{"v0.1.20-4-gabcdef1-dirty", ""},
		{"main", ""},
	} {
		t.Run(tc.version, func(t *testing.T) {
			SetVersion(tc.version)
			if got := devImageTokens()[devAgentImageToken]; got != tc.want {
				t.Fatalf("dev agent default for version %q = %q, want %q", tc.version, got, tc.want)
			}
			if got := New(nil).tokens[devAgentImageToken]; got != tc.want {
				t.Fatalf("backend dev agent token for version %q = %q, want %q", tc.version, got, tc.want)
			}
			wantGate := ""
			if tc.want != "" {
				wantGate = AccessProxyImageRepository + strings.TrimPrefix(tc.want, DevAgentImageRepository)
			}
			if got := accessGateTokens()[accessProxyImageToken]; got != wantGate {
				t.Fatalf("access gate default for version %q = %q, want %q", tc.version, got, wantGate)
			}
		})
	}

	// An explicit RAILGRID_DEV_AGENT_IMAGE always wins over the versioned default.
	SetVersion("v0.1.20")
	pinned := DevAgentImageRepository + "@sha256:" + strings.Repeat("c", 64)
	t.Setenv("RAILGRID_DEV_AGENT_IMAGE", pinned)
	if got := devImageTokens()[devAgentImageToken]; got != pinned {
		t.Fatalf("dev agent with explicit override = %q, want %q", got, pinned)
	}
}

// The add-on sandbox's image follows the release like the dev agent's, and
// RAILGRID_DEV_IMAGE_ADDON (the dev loop's locally built image) wins.
func TestAddonDevImageDefaultFollowsReleaseVersion(t *testing.T) {
	original := releaseVersion
	t.Cleanup(func() { releaseVersion = original })
	t.Setenv("RAILGRID_DEV_IMAGE_ADDON", "")
	token := devImageTokenPrefix + "addon}"
	for version, want := range map[string]string{
		"v0.1.20":            AddonDevImageRepository + ":v0.1.20",
		"v1.2.3-rc.1":        AddonDevImageRepository + ":v1.2.3-rc.1",
		"":                   "",
		"v0.1.20-4-gabcdef1": "",
	} {
		SetVersion(version)
		if got := devImageTokens()[token]; got != want {
			t.Errorf("add-on dev image for version %q = %q, want %q", version, got, want)
		}
	}
	SetVersion("v0.1.20")
	local := AddonDevImageRepository + ":dev-0123456789ab"
	t.Setenv("RAILGRID_DEV_IMAGE_ADDON", local)
	if got := devImageTokens()[token]; got != local {
		t.Errorf("add-on dev image with RAILGRID_DEV_IMAGE_ADDON = %q, want %q", got, local)
	}
}

func TestBackendRejectsMutableUniversalImageRegardlessOfGate(t *testing.T) {
	for _, gate := range []string{"", "false", "true"} {
		t.Run("gate="+gate, func(t *testing.T) {
			t.Setenv("RAILGRID_CODING_SANDBOX_ENABLED", gate)
			b := New(nil)
			status, err := b.SetupTemplate(context.Background(), &infrav1alpha1.Template{
				ObjectMeta: metav1.ObjectMeta{Name: infrav1alpha1.UniversalCodingSandboxTemplateName},
			})
			if err == nil {
				t.Fatal("expected mutable universal image to be rejected")
			}
			if status.Ready {
				t.Fatal("mutable universal image unexpectedly reported ready")
			}
			if !strings.Contains(err.Error(), "immutable sha256 digest") {
				t.Fatalf("error = %q, want immutable digest explanation", err)
			}
		})
	}
}

func TestBackendRejectsMutableUniversalDevAgentImage(t *testing.T) {
	t.Setenv("RAILGRID_DEV_IMAGE_UNIVERSAL", "ghcr.io/example/universal-dev@sha256:"+strings.Repeat("a", 64))
	t.Setenv("RAILGRID_DEV_AGENT_IMAGE", "ghcr.io/example/dev-agent:latest")
	b := New(nil)
	status, err := b.SetupTemplate(context.Background(), &infrav1alpha1.Template{
		ObjectMeta: metav1.ObjectMeta{Name: infrav1alpha1.UniversalCodingSandboxTemplateName},
	})
	if err == nil || !strings.Contains(err.Error(), "dev agent image") {
		t.Fatalf("error = %v, want mutable dev-agent rejection", err)
	}
	if status.Ready {
		t.Fatal("mutable dev-agent image unexpectedly reported ready")
	}
}

func TestBuildRGDRequiresBackendConfig(t *testing.T) {
	tmpl := &infrav1alpha1.Template{}
	tmpl.Name = "no-config"
	tmpl.Spec.InstanceCRD = infrav1alpha1.TemplateInstanceCRD{Group: "g", Version: "v1alpha1", Resource: "rs", Kind: "R"}
	tmpl.Spec.Schema = &runtime.RawExtension{Raw: []byte(`{"type":"object","properties":{"name":{"type":"string"}}}`)}
	// no BackendConfig
	if _, err := buildRGD(tmpl, testTokens()); err == nil {
		t.Fatal("expected error when backendConfig is missing")
	}
}

func TestAppPublicPortSuffix(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"unset", "", ""},
		{"bare port", "10443", ":10443"},
		{"leading colon tolerated", ":10443", ":10443"},
		{"whitespace trimmed", "  8080  ", ":8080"},
		{"lower bound", "1", ":1"},
		{"upper bound", "65535", ":65535"},
		{"zero rejected", "0", ""},
		{"out of range rejected", "70000", ""},
		{"non-numeric rejected", "abc", ""},
		{"double colon rejected", "::10443", ""},
		{"path injection rejected", "10443/foo", ""},
		{"quote injection rejected", `10443"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := appPublicPortSuffix(tt.raw); got != tt.want {
				t.Errorf("appPublicPortSuffix(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestResolvePreviewBridgePortalOrigins(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, override, publicEnv, hubPublicURL, want, source string
	}{
		{name: "defaults to the hub public origin", publicEnv: "https://console.example.test/some/path", hubPublicURL: "https://console.example.test/some/path", want: "https://console.example.test", source: "RAILGRID_ACCESS_HUB_PUBLIC_URL"},
		{name: "keeps an explicit port", publicEnv: "https://console.127.0.0.1.sslip.io:9443", hubPublicURL: "https://console.127.0.0.1.sslip.io:9443", want: "https://console.127.0.0.1.sslip.io:9443", source: "RAILGRID_ACCESS_HUB_PUBLIC_URL"},
		{name: "reports the hub URL fallback", hubPublicURL: "https://hub.railgrid.svc:9443", want: "https://hub.railgrid.svc:9443", source: "hub URL fallback"},
		{name: "explicit list wins", override: " https://a.example.test,https://b.example.test ", hubPublicURL: "https://console.example.test", want: "https://a.example.test,https://b.example.test", source: "RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS"},
		{name: "kill switch", enabled: "false", override: "https://a.example.test", hubPublicURL: "https://console.example.test", want: "", source: "disabled"},
		{name: "no usable hub URL", hubPublicURL: "", want: "", source: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RAILGRID_PREVIEW_BRIDGE_ENABLED", tc.enabled)
			t.Setenv("RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS", tc.override)
			t.Setenv("RAILGRID_ACCESS_HUB_PUBLIC_URL", tc.publicEnv)
			got, source := resolvePreviewBridgePortalOrigins(tc.hubPublicURL)
			if got != tc.want {
				t.Errorf("resolvePreviewBridgePortalOrigins(%q) = %q, want %q", tc.hubPublicURL, got, tc.want)
			}
			if !strings.HasPrefix(source, tc.source) {
				t.Errorf("source = %q, want prefix %q", source, tc.source)
			}
		})
	}
}

// A build that is not a release has no default for railgrid's own images, so
// a Template naming one without a configured value is refused with the env
// var to set, instead of rendering a workload that cannot pull its image.
func TestRequireImageTokensNamesTheMissingEnvVar(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"image":"${railgrid.accessProxyImage}"}`, "RAILGRID_ACCESS_PROXY_IMAGE"},
		{`{"image":"${railgrid.devAgentImage}"}`, "RAILGRID_DEV_AGENT_IMAGE"},
		{`{"image":"${railgrid.devImage.addon}"}`, "RAILGRID_DEV_IMAGE_ADDON"},
	} {
		err := requireImageTokens([]byte(tc.raw), map[string]string{accessProxyImageToken: ""})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %s", tc.raw, err, tc.want)
		}
	}
	configured := map[string]string{
		accessProxyImageToken:          testAccessProxyImage,
		devAgentImageToken:             "ghcr.io/example/dev-agent:v1",
		devImageTokenPrefix + "addon}": testAddonDevImage,
	}
	raw := `{"a":"${railgrid.accessProxyImage}","b":"${railgrid.devAgentImage}","c":"${railgrid.devImage.addon}"}`
	if err := requireImageTokens([]byte(raw), configured); err != nil {
		t.Errorf("configured images: %v", err)
	}
}
