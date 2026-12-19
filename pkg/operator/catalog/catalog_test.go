// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// repoRoot is the repository, from this package's directory.
const repoRoot = "../../.."

func addonDir(name string) string {
	return filepath.Join(repoRoot, "pkg", "addons", name)
}

func readFile(t *testing.T, elem ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// goSource is the Go source under dirs that a server is built from: no
// tests, and nothing of a portal. skip names directories left out.
func goSource(t *testing.T, skip []string, dirs ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "portal" || entry.Name() == "node_modules" || slices.Contains(skip, path) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[path] = string(raw)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatalf("no Go source under %v", dirs)
	}
	return files
}

func quoted(source map[string]string, literal string) bool {
	for _, text := range source {
		if strings.Contains(text, `"`+literal+`"`) {
			return true
		}
	}
	return false
}

// named reports whether source spells the variable: as one string literal,
// or as two it joins (blobs.FromEnv(ctx, "AGENTS") and "BLOB_STORE";
// "AGENTS_SLACK_OAUTH" and "_CLIENT_ID").
func named(source map[string]string, variable string) bool {
	if quoted(source, variable) {
		return true
	}
	for i := 1; i < len(variable)-1; i++ {
		if variable[i] != '_' {
			continue
		}
		if quoted(source, variable[:i]) && (quoted(source, variable[i:]) || quoted(source, variable[i+1:])) {
			return true
		}
	}
	return false
}

// sharedSource is what an add-on's server is built from outside its own
// directory, as far as the variables it reads go.
func sharedSource(name string) []string {
	dirs := []string{addonDir("sdk")}
	if name == "agents" {
		// The blob store it opens, under its own prefix.
		dirs = append(dirs, filepath.Join(addonDir("ai"), "assistant", "blobs"))
		// Where the Studio's services are, of the apps module it embeds.
		dirs = append(dirs, filepath.Join(addonDir("apps"), "backend"))
	}
	return dirs
}

// edgeAgentDirs are the edges add-on's directories that belong to the agent
// and the CLI, which are other binaries with variables of their own.
func edgeAgentDirs() []string {
	var dirs []string
	for _, dir := range []string{"agent", "cmd", "cli", "runner"} {
		dirs = append(dirs, filepath.Join(addonDir("edges"), dir))
	}
	return dirs
}

// companionDirs are the infrastructure add-on's directories that belong to
// the dev agent and the access gate, which are other binaries, run in a
// tenant's pods, with variables of their own that the kro backend sets.
func companionDirs() []string {
	var dirs []string
	for _, dir := range []string{"dev-agent", "access-proxy"} {
		dirs = append(dirs, filepath.Join(addonDir("infrastructure"), dir))
	}
	return dirs
}

func TestNames(t *testing.T) {
	want := []string{"edges", "code", "infrastructure", "ai", "agents"}
	if got := Names(); !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	// Names promises an order each add-on's requirements precede it in.
	ordered, err := Order(Names())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ordered, Names()) {
		t.Fatalf("Names() = %v is not in install order %v", Names(), ordered)
	}
	if _, ok := Get("quickstart"); ok {
		t.Fatal("Get knows an add-on the catalog does not have")
	}
}

func TestGetReturnsACopy(t *testing.T) {
	entry, _ := Get("agents")
	entry.Requires[0] = "changed"
	entry.Settings[0].Name = "changed"
	entry.Database.Env = "changed"
	again, _ := Get("agents")
	if again.Requires[0] == "changed" || again.Settings[0].Name == "changed" || again.Database.Env == "changed" {
		t.Fatal("changing what Get returned changed the catalog")
	}
}

// TestRequiresMatchManifest reads each add-on's addon.yaml from the source
// tree, on its own, and compares: the catalog's Requires is the manifest's.
func TestRequiresMatchManifest(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			var manifest struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Requires []struct {
						Name     string `json:"name"`
						Optional bool   `json:"optional"`
					} `json:"requires"`
				} `json:"spec"`
			}
			if err := yaml.Unmarshal([]byte(readFile(t, addonDir(name), "assets", "addon.yaml")), &manifest); err != nil {
				t.Fatal(err)
			}
			if manifest.Metadata.Name != name {
				t.Fatalf("addon.yaml is the Addon %q", manifest.Metadata.Name)
			}
			var want, wantOptional []string
			for _, r := range manifest.Spec.Requires {
				if r.Optional {
					wantOptional = append(wantOptional, r.Name)
				} else {
					want = append(want, r.Name)
				}
			}
			entry, _ := Get(name)
			if !slices.Equal(entry.Requires, want) {
				t.Fatalf("Requires = %v, addon.yaml declares %v", entry.Requires, want)
			}
			if !slices.Equal(entry.OptionalRequires, wantOptional) {
				t.Fatalf("OptionalRequires = %v, addon.yaml declares %v", entry.OptionalRequires, wantOptional)
			}
			for _, r := range append(slices.Clone(entry.Requires), entry.OptionalRequires...) {
				if _, ok := Get(r); !ok {
					t.Errorf("requires %q, which the catalog does not have", r)
				}
			}
			embedded, err := Manifest(name)
			if err != nil {
				t.Fatal(err)
			}
			if len(embedded.Spec.Requires) != len(want)+len(wantOptional) || embedded.Spec.Export == nil {
				t.Fatalf("embedded manifest: requires %v, export %v", embedded.Spec.Requires, embedded.Spec.Export)
			}
		})
	}
	if _, err := Manifest("quickstart"); err == nil {
		t.Fatal("Manifest of an unknown add-on: want an error")
	}
}

func TestEntriesAreConsistent(t *testing.T) {
	ports := map[int32]string{MetricsPort: "metrics"}
	for _, name := range Names() {
		entry, _ := Get(name)
		for _, port := range append([]int32{entry.Port}, listenerPorts(entry)...) {
			if other, taken := ports[port]; taken {
				t.Errorf("%s: port %d is also %s's", name, port, other)
			}
			ports[port] = name
		}
		seen := map[string]bool{}
		for _, s := range entry.Settings {
			if seen[s.Name] {
				t.Errorf("%s: setting %s is listed twice", name, s.Name)
			}
			seen[s.Name] = true
			if !s.Init && !s.Serve {
				t.Errorf("%s: setting %s is read by neither init nor serve", name, s.Name)
			}
			if s.Level == "" || s.Source == "" || s.Description == "" {
				t.Errorf("%s: setting %s lacks a level, a source or a description", name, s.Name)
			}
			if s.Secret && s.Source == FromConfig {
				t.Errorf("%s: setting %s is a secret and must not come from spec.config", name, s.Name)
			}
		}
		keys := map[string]bool{}
		for _, key := range entry.Config {
			if keys[key.Key] {
				t.Errorf("%s: config key %s is listed twice", name, key.Key)
			}
			keys[key.Key] = true
			setting, ok := entry.Setting(key.Env)
			if !ok || setting.Source != FromConfig {
				t.Errorf("%s: config key %s sets %s, which is not a setting from config", name, key.Key, key.Env)
			}
		}
		for _, s := range entry.Settings {
			if s.Source == FromConfig && !slices.ContainsFunc(entry.Config, func(k ConfigKey) bool { return k.Env == s.Name }) {
				t.Errorf("%s: setting %s is from config and no key sets it", name, s.Name)
			}
		}
		for _, want := range builderSet(entry) {
			if setting, ok := entry.Setting(want); !ok || setting.Source != FromOperator {
				t.Errorf("%s: %s must be a setting the operator owns", name, want)
			}
		}
		for _, need := range entry.Replicas.Needs {
			if _, ok := entry.Setting(need.Name); !ok {
				t.Errorf("%s: replicas need %s, which is not a setting", name, need.Name)
			}
		}
		if entry.Replicas.Description == "" {
			t.Errorf("%s: nothing says whether it may run more than one replica", name)
		}
	}
}

func listenerPorts(e Entry) []int32 {
	var ports []int32
	for _, l := range e.Listeners {
		ports = append(ports, l.Port)
	}
	return ports
}

// builderSet are the variables the builders set for an entry besides the common
// ones: each must be a setting the operator owns, so env cannot set it too.
func builderSet(e Entry) []string {
	names := []string{e.KCPClientCAEnv()}
	for _, l := range e.Listeners {
		names = append(names, l.Env)
	}
	for _, d := range e.DataDirs {
		names = append(names, d.Env)
	}
	if e.Database != nil {
		names = append(names, e.Database.Env)
	}
	if e.RuntimeCluster {
		names = append(names, "KRO_KUBECONFIG", "RAILGRID_APP_BASE_DOMAIN", "RAILGRID_GATEWAY_NAME", "RAILGRID_GATEWAY_NAMESPACE", "RAILGRID_APP_PUBLIC_PORT",
			"RAILGRID_ADDON_GATEWAY_NAME", "RAILGRID_ADDON_GATEWAY_NAMESPACE", "RAILGRID_ADDON_BASE_DOMAIN", "RAILGRID_ADDON_PUBLIC_PORT",
			"RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE", "RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE")
	}
	return names
}

// TestSettingsAreReadByTheAddon is the catalog against the add-ons' source:
// every variable it names is still spelled there.
func TestSettingsAreReadByTheAddon(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			entry, _ := Get(name)
			source := goSource(t, nil, append([]string{addonDir(name)}, sharedSource(name)...)...)
			for _, s := range entry.Settings {
				if !named(source, s.Name) {
					t.Errorf("%s is in the catalog and nowhere in the add-on's source", s.Name)
				}
			}
		})
	}
}

var envRead = regexp.MustCompile(`(?:Getenv|LookupEnv|envOr)\("([A-Z][A-Z0-9_]*)"`)

// TestAddonVariablesAreInTheCatalog is the other way round: a variable an
// add-on reads by name is a setting of its entry. A variable read through a
// constant or put together from parts is not seen here.
func TestAddonVariablesAreInTheCatalog(t *testing.T) {
	// What a process reads of its surroundings, not of its configuration.
	ignored := []string{"PATH"}
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			entry, _ := Get(name)
			var skip []string
			switch name {
			case "edges":
				skip = edgeAgentDirs()
			case "infrastructure":
				skip = companionDirs()
			}
			found := 0
			for path, text := range goSource(t, skip, addonDir(name)) {
				for _, match := range envRead.FindAllStringSubmatch(text, -1) {
					found++
					if slices.Contains(ignored, match[1]) {
						continue
					}
					if _, ok := entry.Setting(match[1]); !ok {
						t.Errorf("%s reads %s, which the catalog does not have", path, match[1])
					}
				}
			}
			if found == 0 {
				t.Fatal("found no variable read at all: the pattern no longer matches the source")
			}
		})
	}
}

// TestPortsAndImagesMatchTheSource checks the numbers and names that are
// written here a second time against where they are written first.
func TestPortsAndImagesMatchTheSource(t *testing.T) {
	makefile := readFile(t, repoRoot, "Makefile")
	tiltfile := readFile(t, repoRoot, "Tiltfile")
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			entry, _ := Get(name)
			serve := readFile(t, addonDir(name), "serve.go")
			dockerfile := readFile(t, repoRoot, "deploy", "Dockerfile."+name)
			for what, has := range map[string]bool{
				"serve.go's default port":         strings.Contains(serve, fmt.Sprintf(`envOr("PORT", "%d")`, entry.Port)),
				"the Dockerfile's PORT":           strings.Contains(dockerfile, fmt.Sprintf("PORT=%d", entry.Port)),
				"the Dockerfile's entrypoint":     strings.Contains(dockerfile, fmt.Sprintf(`ENTRYPOINT ["/%s"]`, entry.Component)),
				"the Makefile's image":            strings.Contains(makefile, fmt.Sprintf("-f deploy/Dockerfile.%s -t ghcr.io/railgrid/%s:", name, entry.Component)),
				"the Makefile's URL":              strings.Contains(makefile, fmt.Sprintf("_URL ?= https://localhost:%d\n", entry.Port)),
				"the Makefile's workspace":        strings.Contains(makefile, ":= "+entry.Workspace()+"\n"),
				"the Tiltfile's readiness probe":  strings.Contains(tiltfile, fmt.Sprintf("'https://localhost:%d%s'", entry.Port, ReadinessPath)),
				"init.go's --url":                 strings.Contains(readFile(t, addonDir(name), "init.go"), `"url"`),
				"serve.go's kubeconfig variables": strings.Contains(serve, `[]string{"`+ServeKubeconfigEnv+`", "`+InitKubeconfigEnv+`"}`),
			} {
				if !has {
					t.Errorf("the entry does not match %s", what)
				}
			}
			// The add-on's other listeners are opened by its module, which
			// the hub runs too, and read through the module's options.
			module := readFile(t, addonDir(name), "module", "module.go")
			for _, listener := range entry.Listeners {
				value := fmt.Sprint(listener.Port)
				if listener.AddrEnv {
					value = ":" + value
				}
				if !strings.Contains(module, fmt.Sprintf(`envOr(opts, "%s", "%s")`, listener.Env, value)) {
					t.Errorf("module/module.go does not default %s to %s", listener.Env, value)
				}
			}
		})
	}

	install := goSource(t, nil, filepath.Join(addonDir("sdk"), "install"))
	for _, literal := range []string{"write-kubeconfig", "write-kubeconfig-secret"} {
		if !quoted(install, literal) {
			t.Errorf("the add-ons' init no longer has --%s", literal)
		}
	}
	if !strings.Contains(strings.Join(mapValues(install), "\n"), `KubeconfigSecretKey = "`+KubeconfigSecretKey+`"`) {
		t.Errorf("init no longer writes the kubeconfig under the key %q", KubeconfigSecretKey)
	}
	if metrics := goSource(t, nil, filepath.Join(addonDir("sdk"), "metrics")); !quoted(metrics, MetricsEnv) || !quoted(metrics, fmt.Sprintf(":%d", MetricsPort)) || !quoted(metrics, MetricsPath) {
		t.Error("the metrics listener's variable, port or path changed")
	}
	if server := goSource(t, nil, filepath.Join(addonDir("sdk"), "virtualworkspace")); len(server) == 0 {
		t.Error("the add-ons' server moved")
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
