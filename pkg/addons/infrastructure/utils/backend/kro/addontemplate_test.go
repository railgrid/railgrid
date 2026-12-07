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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/instancespec"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// The addon Template runs an SDK add-on that kcp forwards to: the add-on's
// environment names the kubeconfig, the URL kcp dials, the serving
// certificate and kcp's client CA, as the files the Instance controller
// writes; the route to it is TLS passthrough, never a terminating HTTPRoute;
// and development mode keeps all of it around the Go toolchain.
func TestAddonTemplateWiresTheKCPEndpoint(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tokens := testTokens()
	tokens[appPublicPortToken] = ":10443"
	rgd, err := buildRGD(decodeTemplate(t, raw), tokens)
	if err != nil {
		t.Fatalf("buildRGD: %v", err)
	}

	wantEnv := map[string]string{
		"RAILGRID_ADDON_URL":                `${"https://" + schema.spec.expose.fqdn + ":10443"}`,
		"RAILGRID_ADDON_KUBECONFIG":         "/var/run/secrets/railgrid/addon-kubeconfig/kubeconfig",
		"RAILGRID_ADDON_TLS_CERT_FILE":      "/var/run/secrets/railgrid/addon-serving/" + kro.AddonServingCertKey,
		"RAILGRID_ADDON_TLS_KEY_FILE":       "/var/run/secrets/railgrid/addon-serving/" + kro.AddonServingKeyKey,
		"RAILGRID_ADDON_KCP_CLIENT_CA_FILE": "/var/run/secrets/railgrid/addon-serving/" + kro.AddonServingKCPClientCA,
	}
	wantVolumes := map[string]string{
		"addon-kubeconfig": "${schema.metadata.name}" + kro.SecretFileInfix + "kubeconfig",
		"addon-serving":    "${schema.spec.railgridAddonServingSecret}",
	}
	for _, id := range []string{"addonDeployment", "addonDevDeployment"} {
		res := findResource(t, rgd, id)
		if res == nil {
			t.Fatalf("the graph has no %s", id)
		}
		pod, _, _ := unstructured.NestedMap(res, "template", "spec", "template", "spec")
		containers, _ := pod["containers"].([]any)
		var addon map[string]any
		for _, c := range containers {
			if m, _ := c.(map[string]any); m["name"] == "addon" {
				addon = m
			}
		}
		if addon == nil {
			t.Fatalf("%s has no addon container", id)
		}
		env := map[string]string{}
		for _, e := range addon["env"].([]any) {
			m := e.(map[string]any)
			if v, ok := m["value"].(string); ok {
				env[m["name"].(string)] = v
			}
		}
		for name, want := range wantEnv {
			if env[name] != want {
				t.Errorf("%s: %s = %q, want %q", id, name, env[name], want)
			}
		}
		mounts := map[string]bool{}
		for _, m := range addon["volumeMounts"].([]any) {
			mm := m.(map[string]any)
			mounts[mm["name"].(string)] = mm["subPath"] == nil
		}
		volumes := map[string]string{}
		for _, v := range pod["volumes"].([]any) {
			vm := v.(map[string]any)
			if s, ok := vm["secret"].(map[string]any); ok {
				volumes[vm["name"].(string)], _ = s["secretName"].(string)
			}
		}
		for name, secret := range wantVolumes {
			if !mounts[name] {
				t.Errorf("%s: volume %s is not mounted whole in the addon container", id, name)
			}
			if volumes[name] != secret {
				t.Errorf("%s: volume %s is Secret %q, want %q", id, name, volumes[name], secret)
			}
		}
		if id == "addonDevDeployment" && addon["image"] != DefaultGoDevImage {
			t.Errorf("development runs %v, want the Go toolchain %s", addon["image"], DefaultGoDevImage)
		}
	}

	route := findResource(t, rgd, "tlsRoute")
	if route == nil {
		t.Fatal("the graph has no TLSRoute")
	}
	if kind, _, _ := unstructured.NestedString(route, "template", "kind"); kind != "TLSRoute" {
		t.Fatalf("route kind = %q, want TLSRoute", kind)
	}
	hosts, _, _ := unstructured.NestedStringSlice(route, "template", "spec", "hostnames")
	if len(hosts) != 1 || hosts[0] != "${schema.spec.expose.fqdn}" {
		t.Fatalf("TLSRoute hostnames = %v, want the Instance's host", hosts)
	}
	parents, _, _ := unstructured.NestedSlice(route, "template", "spec", "parentRefs")
	if len(parents) != 1 || parents[0].(map[string]any)["name"] != DefaultGatewayName {
		t.Fatalf("TLSRoute parents = %v, want the platform Gateway", parents)
	}
	for _, item := range rgd.Object["spec"].(map[string]any)["resources"].([]any) {
		if kind, _, _ := unstructured.NestedString(item.(map[string]any), "template", "kind"); kind == "HTTPRoute" {
			t.Fatal("the addon graph has an HTTPRoute: a Gateway that terminates TLS hides kcp's client certificate")
		}
	}
}

// The addon Template passes the checks the Template controller runs, its
// sample provisions, and an Instance naming no kubeconfig is refused rather
// than left waiting on a Secret that will never come.
func TestAddonTemplateValues(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := decodeTemplate(t, raw)
	if err := tmpl.Spec.ValidateDevelopment(); err != nil {
		t.Fatalf("ValidateDevelopment: %v", err)
	}
	contract, err := instancespec.NewContract(tmpl)
	if err != nil {
		t.Fatalf("NewContract: %v", err)
	}
	var sample map[string]any
	if err := json.Unmarshal(tmpl.Spec.SampleValues.Raw, &sample); err != nil {
		t.Fatal(err)
	}
	defaulted, errs := contract.ValidateAndDefault(context.Background(), sample)
	if len(errs) != 0 {
		t.Fatalf("the sample values: %v", errs)
	}
	if defaulted["image"] != "ghcr.io/railgrid/scaffold-addon/addon:latest" || defaulted["port"] != int64(8080) {
		t.Fatalf("defaults: image %v, port %v (%T)", defaulted["image"], defaulted["port"], defaulted["port"])
	}
	if _, errs := contract.ValidateAndDefault(context.Background(), map[string]any{"name": "greetings"}); len(errs) == 0 {
		t.Fatal("an Instance naming no kubeconfig Secret was admitted")
	}
	// A project's development sandbox exists before its add-on does, and
	// App Studio hands it the access input every development binding gets.
	dev := map[string]any{"name": "greetings-dev", "railgridMode": "development", "access": "private"}
	if _, errs := contract.ValidateAndDefault(context.Background(), dev); len(errs) != 0 {
		t.Fatalf("a development Instance without a kubeconfig was refused: %v", errs)
	}
}

// Development mode of the addon Template is a Go sandbox that can build the
// SDK: the module and build caches on a volume both the app and the
// executor mount (the image's GOPATH is on a read-only root), compile-sized
// resources, the exec ceiling a cold build needs, and no generation behind
// the dev agent's manifest. Without a kubeconfig nothing waits on a Secret.
func TestAddonTemplateDevelopmentSandbox(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := decodeTemplate(t, raw)
	if got := tmpl.Spec.Verbs.Components["addon"].Exec.MaxTimeoutSeconds; got != 600 {
		t.Errorf("exec maxTimeoutSeconds = %d, want 600", got)
	}
	start := tmpl.Spec.Development.Components["addon"].StartCommand
	if strings.Contains(start, "generate") {
		t.Errorf("the start command generates code behind the dev agent's manifest: %s", start)
	}
	rgd, err := buildRGD(tmpl, testTokens())
	if err != nil {
		t.Fatalf("buildRGD: %v", err)
	}
	res := findResource(t, rgd, "addonDevDeployment")
	pod, _, _ := unstructured.NestedMap(res, "template", "spec", "template", "spec")
	for _, v := range pod["volumes"].([]any) {
		vm := v.(map[string]any)
		if vm["name"] == "addon-kubeconfig" || vm["name"] == "addon-serving" {
			if opt := vm["secret"].(map[string]any)["optional"]; opt != `${schema.spec.secretFiles.kubeconfig == ""}` {
				t.Errorf("volume %s optional = %v, want optional exactly when no kubeconfig is named", vm["name"], opt)
			}
		}
	}
	cache := false
	for _, v := range pod["volumes"].([]any) {
		if v.(map[string]any)["name"] == devToolchainCacheVolume {
			cache = true
		}
	}
	if !cache {
		t.Fatal("the Go sandbox has no toolchain cache volume")
	}
	for _, c := range pod["containers"].([]any) {
		cm := c.(map[string]any)
		if cm["name"] != "addon" && cm["name"] != "railgrid-exec-runner" {
			continue
		}
		env := map[string]string{}
		for _, e := range cm["env"].([]any) {
			em := e.(map[string]any)
			if v, ok := em["value"].(string); ok {
				env[em["name"].(string)] = v
			}
		}
		for _, name := range []string{"GOPATH", "GOMODCACHE", "GOCACHE"} {
			if !strings.HasPrefix(env[name], "/railgrid/cache/") {
				t.Errorf("%s: %s = %q, want it on the shared cache", cm["name"], name, env[name])
			}
		}
		mounted := false
		for _, m := range cm["volumeMounts"].([]any) {
			if m.(map[string]any)["name"] == devToolchainCacheVolume {
				mounted = true
			}
		}
		if !mounted {
			t.Errorf("%s does not mount the toolchain cache", cm["name"])
		}
		limits, _, _ := unstructured.NestedStringMap(cm, "resources", "limits")
		if limits["memory"] != "3Gi" || limits["cpu"] != "2" {
			t.Errorf("%s limits = %v, want what a Go build of the SDK needs", cm["name"], limits)
		}
	}
}
