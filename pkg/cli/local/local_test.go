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

package local

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

func TestReleaseVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.4.0":                 true,
		"v0.4.0-rc.10":           true,
		"dev":                    false,
		"local":                  false,
		"v0.4.0-rc.10-3-gabc123": false,
		"v0.4.0-dirty":           false,
		"v0.4":                   false,
	} {
		if got := releaseVersion(v); got != want {
			t.Errorf("releaseVersion(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestGatewayCertificate(t *testing.T) {
	caDir, dir := t.TempDir(), t.TempDir()
	names := []string{consoleHost, apiHost, "*." + appsDomain}
	if _, err := gatewayCertificate(caDir, dir, names); err != nil {
		t.Fatal(err)
	}
	if !certificateCovers(caDir, dir, names) {
		t.Fatal("the certificate made does not cover its names")
	}
	ca, _ := os.ReadFile(filepath.Join(caDir, caCertFile))
	cert, _ := os.ReadFile(filepath.Join(dir, tlsCertFile))

	// Again: both kept.
	if _, err := gatewayCertificate(caDir, dir, names); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, tlsCertFile)); !bytes.Equal(again, cert) {
		t.Error("a certificate that covers its names was replaced")
	}

	// Another name: a new certificate, the same CA.
	more := append(names, "other.127.0.0.1.sslip.io")
	if certificateCovers(caDir, dir, more) {
		t.Fatal("the certificate covers a name it was not made for")
	}
	if _, err := gatewayCertificate(caDir, dir, more); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(caDir, caCertFile)); !bytes.Equal(again, ca) {
		t.Error("the CA was replaced")
	}
	if !certificateCovers(caDir, dir, more) {
		t.Error("the new certificate does not cover its names")
	}

	// A new CA: the certificate no longer chains, so it is replaced.
	if err := os.RemoveAll(caDir); err != nil {
		t.Fatal(err)
	}
	if certificateCovers(caDir, dir, more) {
		t.Fatal("a certificate of a CA that is gone counts as good")
	}
	if _, err := gatewayCertificate(caDir, dir, more); err != nil {
		t.Fatal(err)
	}
	if !certificateCovers(caDir, dir, more) {
		t.Error("the certificate of the new CA does not cover its names")
	}
}

func TestCorefileWithRewrites(t *testing.T) {
	const corefile = ".:53 {\n    errors\n    health\n}\n"
	once := corefileWithRewrites(corefile, "gw.svc", []string{"a.example", "b.example"})
	want := ".:53 {\n" + corednsBlockStart + "\n    rewrite name exact a.example gw.svc\n    rewrite name exact b.example gw.svc\n" +
		corednsBlockEnd + "\n    errors\n    health\n}\n"
	if once != want {
		t.Fatalf("got\n%s\nwant\n%s", once, want)
	}
	if twice := corefileWithRewrites(once, "gw.svc", []string{"a.example", "b.example"}); twice != once {
		t.Errorf("applying again changed it:\n%s", twice)
	}
	moved := corefileWithRewrites(once, "other.svc", []string{"a.example"})
	if strings.Contains(moved, "gw.svc") || strings.Count(moved, corednsBlockStart+"\n") != 1 {
		t.Errorf("the old block was not replaced:\n%s", moved)
	}
}

func TestPlatformManifests(t *testing.T) {
	e := &environment{
		state: t.TempDir(), caDir: t.TempDir(),
		host: consoleHost, apiHost: apiHost, appsDomain: appsDomain,
		settings: settings{Port: 30443, Version: "local", Addons: []string{"edges", "infrastructure", "agents", "worksuite"}},
	}
	if _, err := gatewayCertificate(e.caDir, filepath.Join(e.state, "gateway"), []string{consoleHost}); err != nil {
		t.Fatal(err)
	}
	data, err := e.platformManifests()
	if err != nil {
		t.Fatal(err)
	}

	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	kinds := map[string]int{}
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err != nil {
			break
		}
		if obj == nil {
			continue
		}
		kind, _ := obj["kind"].(string)
		kinds[kind]++
		spec, _ := obj["spec"].(map[string]any)
		switch kind {
		case "Platform":
			if spec["externalURL"] != "https://"+consoleHost+":30443" || spec["apiURL"] != "https://"+apiHost+":30443" {
				t.Errorf("Platform URLs = %v, %v", spec["externalURL"], spec["apiURL"])
			}
			if spec["version"] != "local" {
				t.Errorf("Platform version = %v", spec["version"])
			}
			// Signing in asks nothing: Dex's mock connector alone, and
			// the person it signs in as the platform's manager.
			identity, _ := spec["identity"].(map[string]any)
			dex, _ := identity["dex"].(map[string]any)
			connectors, _ := dex["connectors"].([]any)
			if len(connectors) != 1 {
				t.Fatalf("Platform Dex connectors = %v, want the mock one alone", dex["connectors"])
			}
			if connector, _ := connectors[0].(map[string]any); connector["type"] != "mockCallback" || connector["id"] == "" || connector["name"] == "" {
				t.Errorf("Platform Dex connector = %v", connectors[0])
			}
			hub, _ := spec["hub"].(map[string]any)
			if managers, _ := hub["managementUsers"].([]any); len(managers) != 1 || managers[0] != mockUserEmail {
				t.Errorf("Platform managementUsers = %v, want %s", hub["managementUsers"], mockUserEmail)
			}
		case "PlatformAddon":
			name := obj["metadata"].(map[string]any)["name"]
			want := operatorv1alpha1.PlacementHub
			if name == "agents" || name == "worksuite" {
				want = operatorv1alpha1.PlacementDedicated
			}
			if spec["placement"] != string(want) {
				t.Errorf("PlatformAddon %s placement = %v, want %s", name, spec["placement"], want)
			}
			_, hasRuntime := spec["runtimeClusterRef"]
			if hasRuntime != (name == "infrastructure") {
				t.Errorf("PlatformAddon %s runtimeClusterRef set = %v", name, hasRuntime)
			}
			// Only Worksuite is outside the catalog: it alone names an
			// image, its own release and not the Platform's version, and
			// says what the catalog would have.
			custom, isCustom := spec["custom"].(map[string]any)
			if isCustom != (name == "worksuite") {
				t.Errorf("PlatformAddon %s custom set = %v", name, isCustom)
			}
			if !isCustom {
				if image, has := spec["image"]; has {
					t.Errorf("PlatformAddon %s image = %v, want the catalog's", name, image)
				}
				break
			}
			if spec["image"] != "ghcr.io/railgrid/railgrid-worksuite-addon:v0.0.9" {
				t.Errorf("PlatformAddon %s image = %v", name, spec["image"])
			}
			if custom["port"] != float64(8086) || custom["database"] != true {
				t.Errorf("PlatformAddon %s custom = %v", name, custom)
			}
			requires, _ := custom["requires"].([]any)
			if len(requires) != 1 || requires[0].(map[string]any)["name"] != "agents" {
				t.Errorf("PlatformAddon %s requires = %v", name, custom["requires"])
			}
		case "RuntimeCluster":
			gateway, _ := spec["gateway"].(map[string]any)
			if gateway["appBaseDomain"] != appsDomain {
				t.Errorf("RuntimeCluster gateway = %v", gateway)
			}
		}
	}
	for kind, want := range map[string]int{"Namespace": 1, "Secret": 1, "Platform": 1, "RuntimeCluster": 1, "PlatformAddon": 4} {
		if kinds[kind] != want {
			t.Errorf("%d %s, want %d (all: %v)", kinds[kind], kind, want, kinds)
		}
	}

	// Without an add-on that needs one, no RuntimeCluster.
	e.Addons = []string{"edges"}
	if data, err = e.platformManifests(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("kind: RuntimeCluster")) {
		t.Error("a RuntimeCluster without an add-on that acts on one")
	}
}

func TestDefaultAddons(t *testing.T) {
	if !slices.Contains(defaultAddons, "worksuite") {
		t.Errorf("the default add-ons lack worksuite: %v", defaultAddons)
	}
	if err := checkAddons(defaultAddons); err != nil {
		t.Errorf("the default add-ons are refused: %v", err)
	}
}

func TestCheckAddons(t *testing.T) {
	for _, addons := range [][]string{nil, {"edges"}, {"edges", "ai", "agents"}, {"worksuite", "edges", "ai", "agents"}} {
		if err := checkAddons(addons); err != nil {
			t.Errorf("checkAddons(%v) = %v", addons, err)
		}
	}
	// Worksuite without the agents it runs, and agents without ai: the
	// catalog's requirements count as much as the custom add-ons'.
	err := checkAddons([]string{"edges", "worksuite"})
	if err == nil || !strings.Contains(err.Error(), "worksuite add-on requires agents") {
		t.Errorf("checkAddons without agents = %v", err)
	}
	err = checkAddons([]string{"edges", "agents"})
	if err == nil || !strings.Contains(err.Error(), "agents add-on requires ai") {
		t.Errorf("checkAddons without ai = %v", err)
	}
	// A typo is refused up front, with the names there are.
	err = checkAddons([]string{"edgse"})
	if err == nil || !strings.Contains(err.Error(), `no add-on called "edgse"`) || !strings.Contains(err.Error(), "worksuite") {
		t.Errorf("checkAddons with a typo = %v", err)
	}
}

// --load-images loads what this checkout builds under --version. A custom
// add-on's image is a release of another repository: it is not among them.
func TestImages(t *testing.T) {
	e := &environment{settings: settings{Version: "local", Addons: []string{"edges", "agents", "worksuite"}}}
	want := []string{
		"ghcr.io/railgrid/railgrid-operator:local",
		"ghcr.io/railgrid/railgrid-hub:local",
		"ghcr.io/railgrid/railgrid-dex:local",
		"ghcr.io/railgrid/railgrid-edges:local",
		"ghcr.io/railgrid/railgrid-agents:local",
	}
	if got := e.images(); !slices.Equal(got, want) {
		t.Errorf("images() = %v, want %v", got, want)
	}
}

func TestGatewayManifests(t *testing.T) {
	e := &environment{host: consoleHost, apiHost: apiHost, appsDomain: appsDomain, settings: settings{Port: 30443}}
	data, err := e.gatewayManifests()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`hostname: "` + consoleHost + `"`, `hostname: "*.` + appsDomain + `"`, "nodePort: 30443", "port: 30443"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("Gateway manifests lack %q:\n%s", want, data)
		}
	}
}
