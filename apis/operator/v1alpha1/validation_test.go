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

package v1alpha1_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

// crdValidator applies a generated CRD's defaults and CEL rules to an object,
// as the API server does on admission. It does not check the rest of the
// schema (types, patterns, required fields).
type crdValidator struct {
	schema    *structuralschema.Structural
	validator *cel.Validator
}

func loadCRD(t *testing.T, file string) *crdValidator {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "operator", "crds", file))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	var internal apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &internal, nil); err != nil {
		t.Fatal(err)
	}
	structural, err := structuralschema.NewStructural(&internal)
	if err != nil {
		t.Fatal(err)
	}
	validator := cel.NewValidator(structural, true, celconfig.PerCallLimit)
	if validator == nil {
		t.Fatalf("%s has no CEL rules", file)
	}
	return &crdValidator{schema: structural, validator: validator}
}

// validate returns the CEL errors for the object written as YAML, after
// defaulting. old is the object it replaces, empty for a create.
func (v *crdValidator) validate(t *testing.T, manifest, old string) field.ErrorList {
	t.Helper()
	parse := func(text string) map[string]any {
		if text == "" {
			return nil
		}
		obj := map[string]any{}
		if err := yaml.Unmarshal([]byte(text), &obj); err != nil {
			t.Fatal(err)
		}
		structuraldefaulting.Default(obj, v.schema)
		return obj
	}
	obj, oldObj := parse(manifest), parse(old)
	var oldValue any
	if oldObj != nil {
		oldValue = oldObj
	}
	errs, _ := v.validator.Validate(t.Context(), nil, v.schema, obj, oldValue, celconfig.RuntimeCELCostBudget)
	return errs
}

// expect checks the errors against the message a rule is expected to fail
// with; empty means the object is valid.
func expect(t *testing.T, name string, errs field.ErrorList, wantMessage string) {
	t.Helper()
	switch {
	case wantMessage == "" && len(errs) > 0:
		t.Errorf("%s: unexpected errors: %v", name, errs)
	case wantMessage != "" && !strings.Contains(errs.ToAggregate().Error(), wantMessage):
		t.Errorf("%s: got %v, want an error containing %q", name, errs, wantMessage)
	}
}

func TestPlatformRules(t *testing.T) {
	crd := loadCRD(t, "operator.railgrid.ai_platforms.yaml")

	// platform is a Platform with the given spec fields, indented by two.
	platform := func(spec string) string {
		return "metadata: {name: railgrid}\nspec:\n  version: v2.0.0\n  externalURL: https://console.example.com\n" + spec
	}
	const (
		embedded = "  kcp: {embedded: {}}\n"
		gateway  = "  gateway: {parentRef: {name: public}}\n"
	)

	for name, tc := range map[string]struct{ spec, want string }{
		"minimal":                        {embedded + gateway, ""},
		"no kcp mode":                    {"  kcp: {}\n" + gateway, "exactly one of embedded, operator or external"},
		"two kcp modes":                  {"  kcp: {embedded: {}, external: {kubeconfigSecretRef: {name: a, key: b}}}\n" + gateway, "exactly one of embedded, operator or external"},
		"kcp operator":                   {"  kcp: {operator: {etcd: {endpoints: ['https://etcd:2379']}}}\n" + gateway, ""},
		"identity defaults to dex":       {embedded + gateway, ""},
		"empty identity":                 {embedded + gateway + "  identity: {}\n", "exactly one of dex or oidc"},
		"dex and oidc":                   {embedded + gateway + "  identity: {dex: {}, oidc: {issuerURL: 'https://idp', clientID: railgrid}}\n", "exactly one of dex or oidc"},
		"oidc":                           {embedded + gateway + "  identity: {oidc: {issuerURL: 'https://idp', clientID: railgrid}}\n", ""},
		"empty database":                 {embedded + gateway + "  database: {}\n", "exactly one of managed or external"},
		"managed and external database":  {embedded + gateway + "  database: {managed: {}, external: {adminSecretRef: {name: a, key: b}}}\n", "exactly one of managed or external"},
		"external database":              {embedded + gateway + "  database: {external: {adminSecretRef: {name: a, key: b}}}\n", ""},
		"routes without a parent":        {embedded + "  gateway: {}\n", "parentRef is required unless manageRoutes is false"},
		"explicit routes, no parent":     {embedded + "  gateway: {manageRoutes: true}\n", "parentRef is required unless manageRoutes is false"},
		"no routes, no parent":           {embedded + "  gateway: {manageRoutes: false}\n", ""},
		"two hubs on embedded kcp":       {embedded + gateway + "  hub: {replicas: 2}\n", "hub.replicas must be 1 with kcp.embedded"},
		"one hub on embedded kcp":        {embedded + gateway + "  hub: {replicas: 1}\n", ""},
		"hub defaults on embedded kcp":   {embedded + gateway + "  hub: {disableTokenLogin: true}\n", ""},
		"two hubs on kcp-operator's kcp": {"  kcp: {operator: {etcd: {endpoints: ['https://etcd:2379']}}}\n" + gateway + "  hub: {replicas: 2}\n", ""},
		"kcp-operator with an issuer":    {"  kcp: {operator: {etcd: {endpoints: ['https://etcd:2379']}, certificates: {issuerRef: {name: ca}}}}\n" + gateway, ""},
		"external kcp with a hub URL":    {"  kcp: {external: {kubeconfigSecretRef: {name: a, key: b}, hubURL: 'https://hub.example.com'}}\n" + gateway, ""},
		"gateway CA":                     {embedded + "  gateway: {parentRef: {name: public}, caSecretRef: {name: a, key: ca.crt}}\n", ""},
		"gateway CA without routes":      {embedded + "  gateway: {manageRoutes: false, caSecretRef: {name: a, key: ca.crt}}\n", ""},
		"dex with linked issuers":        {embedded + gateway + "  identity: {dex: {linkVerifiedEmailIssuers: ['https://old-idp']}}\n", ""},
		"managers and frame sources":     {embedded + gateway + "  hub: {managementUsers: [a@example.com], portalFrameSources: ['https://*.preview.example.com']}\n", ""},
		"telemetry disabled":             {embedded + gateway + "  hub: {telemetry: {enabled: false}}\n", ""},
		"telemetry instance report off":  {embedded + gateway + "  hub: {telemetry: {instanceReport: false}}\n", ""},
		"telemetry custom backend":       {embedded + gateway + "  hub: {telemetry: {url: 'https://telemetry.example.com', websiteID: 'site-1'}}\n", ""},
		"telemetry url without id":       {embedded + gateway + "  hub: {telemetry: {url: 'https://telemetry.example.com'}}\n", "url and websiteID must be set together"},
		"telemetry id without url":       {embedded + gateway + "  hub: {telemetry: {websiteID: 'site-1'}}\n", "url and websiteID must be set together"},
		"managed database resources":     {embedded + gateway + "  database: {managed: {resources: {requests: {cpu: 500m}}}}\n", ""},
	} {
		expect(t, name, crd.validate(t, platform(tc.spec), ""), tc.want)
	}
}

// TestPlatformDefaults checks the defaults the reconcilers rely on finding
// filled in.
func TestPlatformDefaults(t *testing.T) {
	crd := loadCRD(t, "operator.railgrid.ai_platforms.yaml")
	obj := map[string]any{}
	manifest := "metadata: {name: railgrid}\nspec:\n  version: v2.0.0\n  externalURL: https://console.example.com\n" +
		"  kcp: {operator: {etcd: {endpoints: ['https://etcd:2379']}, certificates: {issuerRef: {name: ca}}}}\n  gateway: {parentRef: {name: public}}\n"
	if err := yaml.Unmarshal([]byte(manifest), &obj); err != nil {
		t.Fatal(err)
	}
	structuraldefaulting.Default(obj, crd.schema)

	spec := obj["spec"].(map[string]any)
	issuer := spec["kcp"].(map[string]any)["operator"].(map[string]any)["certificates"].(map[string]any)["issuerRef"].(map[string]any)
	if issuer["group"] != "cert-manager.io" || issuer["kind"] != "Issuer" {
		t.Errorf("issuerRef defaults to %v, want group cert-manager.io and kind Issuer", issuer)
	}
	if _, ok := spec["identity"].(map[string]any)["dex"]; !ok {
		t.Errorf("identity defaults to %v, want dex", spec["identity"])
	}
	if managed, ok := spec["database"].(map[string]any)["managed"].(map[string]any); !ok || managed["image"] != "postgres:17" {
		t.Errorf("database defaults to %v, want managed with postgres:17", spec["database"])
	}
}

func TestPlatformTelemetryURLPattern(t *testing.T) {
	crd := loadCRD(t, "operator.railgrid.ai_platforms.yaml")
	pattern := crd.schema.Properties["spec"].Properties["hub"].Properties["telemetry"].Properties["url"].ValueValidation.Pattern
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compile pattern %q: %v", pattern, err)
	}
	for url, want := range map[string]bool{
		"https://telemetry.example.com":           true,
		"http://telemetry.local:3000":             true,
		"https://user:pass@telemetry.example.com": false,
		"https://telemetry.example.com/path":      false,
		"https://telemetry.example.com?a=1":       false,
		"https://telemetry.example.com#frag":      false,
		"https://telemetry.example.com ":          false,
	} {
		if got := re.MatchString(url); got != want {
			t.Errorf("pattern %q match(%q) = %v, want %v", pattern, url, got, want)
		}
	}
}

func TestPlatformAddonRules(t *testing.T) {
	crd := loadCRD(t, "operator.railgrid.ai_platformaddons.yaml")

	const addon = "metadata: {name: infrastructure}\nspec:\n  platformRef: {name: railgrid}\n"
	expect(t, "minimal", crd.validate(t, addon, ""), "")
	expect(t, "custom without an image", crd.validate(t, addon+"  custom: {}\n", ""), "image is required with custom")
	expect(t, "custom with an image", crd.validate(t, addon+"  custom: {}\n  image: example.com/mine:1\n", ""), "")
	expect(t, "same platform", crd.validate(t, addon, addon), "")
	expect(t, "another platform", crd.validate(t, strings.Replace(addon, "railgrid", "other", 1), addon), "platformRef is immutable")

	long := strings.Replace(addon, "infrastructure", strings.Repeat("a", 41), 1)
	expect(t, "long name", crd.validate(t, long, ""), "metadata.name must be at most 40 characters")

	const custom = addon + "  image: example.com/mine:1\n"
	expect(t, "custom that requires others", crd.validate(t, custom+"  custom: {requires: [{name: edges}, {name: ai}]}\n", ""), "")
	expect(t, "custom that requires itself", crd.validate(t, custom+"  custom: {requires: [{name: edges}, {name: infrastructure}]}\n", ""),
		"spec.custom.requires must not name the add-on itself")
	expect(t, "storage and url", crd.validate(t, addon+"  storage: {storageClassName: fast}\n  url: https://edges.example.com\n", ""), "")

	// The defaults the controller relies on.
	obj := map[string]any{}
	if err := yaml.Unmarshal([]byte(custom+"  custom: {database: true}\n  storage: {}\n"), &obj); err != nil {
		t.Fatal(err)
	}
	structuraldefaulting.Default(obj, crd.schema)
	spec := obj["spec"].(map[string]any)
	if got := spec["custom"].(map[string]any)["databaseEnv"]; got != "RAILGRID_ADDON_DATABASE_URL" {
		t.Errorf("custom.databaseEnv defaults to %v, want RAILGRID_ADDON_DATABASE_URL", got)
	}
	if got := spec["storage"].(map[string]any)["size"]; got != "10Gi" {
		t.Errorf("storage.size defaults to %v, want 10Gi", got)
	}
}

func TestRuntimeClusterRules(t *testing.T) {
	crd := loadCRD(t, "operator.railgrid.ai_runtimeclusters.yaml")

	const cluster = "metadata: {name: local}\nspec:\n  kubeconfigSecretRef: {name: a, key: b}\n"
	expect(t, "minimal", crd.validate(t, cluster, ""), "")
	expect(t, "managed with a version", crd.validate(t, cluster+"  kro: {version: v0.9.2}\n", ""), "")
	expect(t, "unmanaged", crd.validate(t, cluster+"  kro: {managed: false}\n", ""), "")
	expect(t, "unmanaged with a version", crd.validate(t, cluster+"  kro: {managed: false, version: v0.9.2}\n", ""), "version is only used when managed is true")
}
