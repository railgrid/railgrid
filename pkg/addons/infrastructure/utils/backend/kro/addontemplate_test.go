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
	"fmt"
	"os"
	"os/exec"
	"path"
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
		if id == "addonDevDeployment" && pinnedImage(t, rgd, addon["image"]) != testAddonDevImage {
			t.Errorf("development runs %v, want the add-on toolchain (Go and Node) %s", addon["image"], testAddonDevImage)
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

// With a Gateway for add-ons, every add-on Template routes through it, on its
// port, and the exposure Gateway is not named at all.
func TestAddonTemplatesUseTheAddonGateway(t *testing.T) {
	for _, file := range []string{"addon.yaml", "addon-database.yaml", "addon-backend.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", file))
		if err != nil {
			t.Fatal(err)
		}
		tokens := testTokens()
		tokens[appPublicPortToken] = ":10443"
		tokens[addonGatewayNameToken] = "railgrid-addons"
		tokens[addonGatewayNamespaceToken] = "envoy-gateway-system"
		tokens[addonPublicPortToken] = ""
		rgd, err := buildRGD(decodeTemplate(t, raw), tokens)
		if err != nil {
			t.Fatalf("%s: buildRGD: %v", file, err)
		}
		route := findResource(t, rgd, "tlsRoute")
		if route == nil {
			t.Fatalf("%s: the graph has no TLSRoute", file)
		}
		parents, _, _ := unstructured.NestedSlice(route, "template", "spec", "parentRefs")
		if len(parents) != 1 || parents[0].(map[string]any)["name"] != "railgrid-addons" || parents[0].(map[string]any)["namespace"] != "envoy-gateway-system" {
			t.Errorf("%s: TLSRoute parents = %v, want envoy-gateway-system/railgrid-addons", file, parents)
		}
		encoded, err := json.Marshal(rgd.Object)
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{DefaultGatewayName, ":10443", "${railgrid."} {
			if strings.Contains(string(encoded), leak) {
				t.Errorf("%s: the graph names %q with a Gateway for add-ons", file, leak)
			}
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
	// the Apps add-on hands it the access input every development binding gets.
	dev := map[string]any{"name": "greetings-dev", "railgridMode": "development", "access": "private"}
	if _, errs := contract.ValidateAndDefault(context.Background(), dev); len(errs) != 0 {
		t.Fatalf("a development Instance without a kubeconfig was refused: %v", errs)
	}
}

// Development mode of the addon Template is a Go and Node sandbox that can
// build the SDK and the add-on's pages: the module, build and npm caches on
// a volume both the app and the executor mount (the image's GOPATH is on a
// read-only root), compile-sized resources, the exec ceiling a cold build
// needs, and no generation behind the dev agent's manifest. Without a
// kubeconfig nothing waits on a Secret.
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
		for _, name := range []string{"GOPATH", "GOMODCACHE", "GOCACHE", "NPM_CONFIG_CACHE"} {
			if !strings.HasPrefix(env[name], "/railgrid/cache/") {
				t.Errorf("%s: %s = %q, want it on the shared cache", cm["name"], name, env[name])
			}
		}
		// The add-on's sandbox database is disposable; the executor has no
		// database to dispose of.
		if want := map[any]string{"addon": "true", "railgrid-exec-runner": ""}[cm["name"]]; env["RAILGRID_ADDON_DATABASE_DISPOSABLE"] != want {
			t.Errorf("%s: RAILGRID_ADDON_DATABASE_DISPOSABLE = %q, want %q", cm["name"], env["RAILGRID_ADDON_DATABASE_DISPOSABLE"], want)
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

// The add-on's pages rebuild without a Go build: the start command serves
// them from portal/dist on disk and keeps a watcher rebuilding them, and a
// change under portal/ fires no reload rule, so it restarts nothing. A Go or
// CRD change restarts the process, and new page dependencies reinstall.
func TestAddonTemplateRebuildsThePagesWithoutGo(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	comp := decodeTemplate(t, raw).Spec.Development.Components["addon"]
	if comp.DevImage != "${railgrid.devImage.addon}" {
		t.Errorf("devImage = %q, want the add-on toolchain", comp.DevImage)
	}
	for _, want := range []string{`RAILGRID_ADDON_UI_DIR="$PWD/portal/dist"`, "vite build --watch", "npm ci"} {
		if !strings.Contains(comp.StartCommand, want) {
			t.Errorf("the start command lacks %q:\n%s", want, comp.StartCommand)
		}
	}
	rules := map[string]string{}
	for _, rule := range comp.Reload.Rules {
		for _, p := range rule.Paths {
			rules[p] = rule.Command
		}
	}
	fires := func(changed string) bool {
		for pattern := range rules {
			if ok, _ := path.Match(pattern, changed); ok {
				return true
			}
			if !strings.Contains(pattern, "/") {
				if ok, _ := path.Match(pattern, path.Base(changed)); ok {
					return true
				}
			}
		}
		return false
	}
	for _, changed := range []string{"portal/src/App.vue", "portal/src/views/GreetingList.vue", "portal/src/api.ts", "portal/src/style.css", "portal/vite.config.ts"} {
		if fires(changed) {
			t.Errorf("a change of %s fires a reload rule: it would restart the add-on", changed)
		}
	}
	for _, changed := range []string{"main.go", "controllers/greeting.go", "crds/example.dev_widgets.yaml", "portal/package.json", "portal/package-lock.json"} {
		if !fires(changed) {
			t.Errorf("a change of %s fires no reload rule", changed)
		}
	}
	if cmd := rules["portal/package-lock.json"]; !strings.Contains(cmd, "npm ci") {
		t.Errorf("new page dependencies run %q, want npm ci", cmd)
	}
}

// The add-on sandbox is seeded with the caches its image was warmed with:
// an init container on the dev image copies what the image holds at the
// cache's path into the cache volume, mounted elsewhere so the image's copy
// stays visible, and only into an empty volume. An image with nothing there
// leaves the volume empty. Plain Go sandboxes are not seeded.
func TestAddonTemplateSeedsTheToolchainCache(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rgd, err := buildRGD(decodeTemplate(t, raw), testTokens())
	if err != nil {
		t.Fatalf("buildRGD: %v", err)
	}
	pod, _, _ := unstructured.NestedMap(findResource(t, rgd, "addonDevDeployment"), "template", "spec", "template", "spec")
	inits, _ := pod["initContainers"].([]any)
	var seed map[string]any
	for i, c := range inits {
		if m := c.(map[string]any); m["name"] == "railgrid-dev-cache-seed" {
			seed = m
			if i != len(inits)-1 {
				t.Errorf("the cache seed is init container %d of %d", i, len(inits))
			}
		}
	}
	if seed == nil {
		t.Fatal("the add-on sandbox has no cache seed")
	}
	if pinnedImage(t, rgd, seed["image"]) != testAddonDevImage {
		t.Errorf("the seed runs %v, want the dev image that holds the caches (%s)", seed["image"], testAddonDevImage)
	}
	var target string
	for _, m := range seed["volumeMounts"].([]any) {
		mm := m.(map[string]any)
		if mm["name"] == devToolchainCacheVolume {
			target, _ = mm["mountPath"].(string)
		}
	}
	tc := devToolchains["${railgrid.devImage.addon}"]
	if target == "" || target == tc.cacheMount {
		t.Fatalf("the seed mounts the cache volume at %q, want a path that leaves the image's %s visible", target, tc.cacheMount)
	}
	env := map[string]string{}
	for _, e := range seed["env"].([]any) {
		em := e.(map[string]any)
		env[em["name"].(string)], _ = em["value"].(string)
	}
	if env["SEED"] != tc.cacheMount || env["VOLUME"] != target {
		t.Errorf("the seed copies %q into %q, want %s into the volume at %s", env["SEED"], env["VOLUME"], tc.cacheMount, target)
	}
	if sc := seed["securityContext"].(map[string]any); sc["readOnlyRootFilesystem"] != true || sc["runAsNonRoot"] != true {
		t.Errorf("the seed's securityContext = %v, want the sandbox's restricted one", sc)
	}

	// The script, run against a directory standing in for the image's caches:
	// copied into an empty volume, left alone in one that has content, and a
	// no-op without caches in the image.
	script := seed["command"].([]any)[2].(string)
	run := func(seedDir, volume string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "SEED="+seedDir, "VOLUME="+volume)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed script: %v: %s", err, out)
		}
	}
	dir := t.TempDir()
	image := filepath.Join(dir, "image")
	mod := filepath.Join(image, "go", "pkg", "mod", "example.com", "m@v1.0.0")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/m\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(mod, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mod, 0o755) })
	empty := filepath.Join(dir, "empty")
	used := filepath.Join(dir, "used")
	plain := filepath.Join(dir, "plain")
	for _, d := range []string{empty, used, plain} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(used, "kept"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	run(image, empty)
	copied := filepath.Join(empty, "go", "pkg", "mod", "example.com", "m@v1.0.0")
	t.Cleanup(func() { _ = os.Chmod(copied, 0o755) })
	if info, err := os.Stat(copied); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("the module cache was not copied with its read-only modes: %v %v", info, err)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 1 || entries[0].Name() != "go" {
		t.Errorf("the seeded volume holds %v, want the image's caches and no staging directory", entries)
	}
	run(image, used)
	if entries, _ := os.ReadDir(used); len(entries) != 1 {
		t.Errorf("a volume with content was seeded over: %v", entries)
	}
	run(filepath.Join(dir, "no-caches-in-this-image"), plain)
	if entries, _ := os.ReadDir(plain); len(entries) != 0 {
		t.Errorf("an image without caches seeded %v", entries)
	}

	for token, tc := range devToolchains {
		if token != "${railgrid.devImage.addon}" && tc.seedCache {
			t.Errorf("%s is seeded: only the add-on image carries warmed caches", token)
		}
	}
}

// The add-on image warms its caches where, and as whom, the sandbox builds:
// a Go build cache entry is keyed by the absolute directories compiled, so
// the Dockerfile's warming stage must have the toolchain profile's GOPATH,
// GOMODCACHE, GOCACHE and npm cache, the Template's working directory and
// the sandbox's user. A drift between them is a cache the sandbox misses.
func TestAddonDevImageWarmsWithTheToolchainEnv(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", "deploy", "Dockerfile.addon-dev"))
	if err != nil {
		t.Fatal(err)
	}
	// The warming stage: from its FROM up to the next one, continuation
	// lines joined.
	text := strings.ReplaceAll(string(raw), "\\\n", " ")
	start := strings.Index(text, " AS warm\n")
	if start < 0 {
		t.Fatal("the Dockerfile has no warm stage")
	}
	stage := text[start:]
	if next := strings.Index(stage, "\nFROM "); next >= 0 {
		stage = stage[:next]
	}
	env := map[string]string{}
	var workdir, user string
	for _, line := range strings.Split(stage, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "ENV":
			for _, kv := range fields[1:] {
				if k, v, ok := strings.Cut(kv, "="); ok {
					env[k] = v
				}
			}
		case "WORKDIR":
			workdir = fields[1]
		case "USER":
			user = fields[1]
		}
	}
	tc := devToolchains["${railgrid.devImage.addon}"]
	for _, e := range tc.env {
		name, value := e["name"].(string), e["value"].(string)
		if env[name] != value {
			t.Errorf("the image warms with %s=%q, the sandbox builds with %q", name, env[name], value)
		}
	}
	tmpl, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", "addon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := decodeTemplate(t, tmpl).Spec.Development.Components["addon"].WorkingDir; workdir != want {
		t.Errorf("the image warms in %q, the sandbox's working copy is %q", workdir, want)
	}
	sc := devContainerSecurityContext(true)
	if want := fmt.Sprintf("%d:%d", sc["runAsUser"], sc["runAsGroup"]); user != want {
		t.Errorf("the image warms as %q, the sandbox runs as %q", user, want)
	}
	carried := false
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "COPY --from=warm --chown=1000:1000 "+tc.cacheMount+" "+tc.cacheMount {
			carried = true
		}
	}
	if !carried {
		t.Errorf("the image does not carry the warmed caches at %s, where the seed looks for them", tc.cacheMount)
	}
}
