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
	if err := gatewayCertificate(caDir, dir, names); err != nil {
		t.Fatal(err)
	}
	if !certificateCovers(caDir, dir, names) {
		t.Fatal("the certificate made does not cover its names")
	}
	ca, _ := os.ReadFile(filepath.Join(caDir, caCertFile))
	cert, _ := os.ReadFile(filepath.Join(dir, tlsCertFile))

	// Again: both kept.
	if err := gatewayCertificate(caDir, dir, names); err != nil {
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
	if err := gatewayCertificate(caDir, dir, more); err != nil {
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
	if err := gatewayCertificate(caDir, dir, more); err != nil {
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
		settings: settings{Port: 30443, Version: "local", Addons: []string{"edges", "infrastructure", "agents"}},
	}
	if err := gatewayCertificate(e.caDir, filepath.Join(e.state, "gateway"), []string{consoleHost}); err != nil {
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
		case "PlatformAddon":
			name := obj["metadata"].(map[string]any)["name"]
			want := operatorv1alpha1.PlacementHub
			if name == "agents" {
				want = operatorv1alpha1.PlacementDedicated
			}
			if spec["placement"] != string(want) {
				t.Errorf("PlatformAddon %s placement = %v, want %s", name, spec["placement"], want)
			}
			_, hasRuntime := spec["runtimeClusterRef"]
			if hasRuntime != (name == "infrastructure") {
				t.Errorf("PlatformAddon %s runtimeClusterRef set = %v", name, hasRuntime)
			}
		case "RuntimeCluster":
			gateway, _ := spec["gateway"].(map[string]any)
			if gateway["appBaseDomain"] != appsDomain {
				t.Errorf("RuntimeCluster gateway = %v", gateway)
			}
		}
	}
	for kind, want := range map[string]int{"Namespace": 1, "Secret": 1, "Platform": 1, "RuntimeCluster": 1, "PlatformAddon": 3} {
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
