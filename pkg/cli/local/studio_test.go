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
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestStudioManifests(t *testing.T) {
	var kinds []string
	for _, doc := range strings.Split(studioManifests(), "\n---\n") {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatalf("a document does not parse: %v\n%s", err, doc)
		}
		if obj == nil {
			continue
		}
		kinds = append(kinds, obj["kind"].(string))
		meta := obj["metadata"].(map[string]any)
		if obj["kind"] != "Namespace" && meta["namespace"] != studioNamespace {
			t.Errorf("%s %v is in namespace %v, want %s", obj["kind"], meta["name"], meta["namespace"], studioNamespace)
		}
	}
	slices.Sort(kinds)
	want := []string{"ConfigMap", "Deployment", "Deployment", "Namespace", "NetworkPolicy", "Service", "Service"}
	if !slices.Equal(kinds, want) {
		t.Errorf("kinds = %v, want %v", kinds, want)
	}
	m := studioManifests()
	// The browser answers only for the host the add-on calls it by.
	if !strings.Contains(m, "- "+studioBrowserHost()+"\n") || !strings.HasPrefix(studioBrowserURL(), "http://"+studioBrowserHost()+"/") {
		t.Errorf("--allowed-hosts and studioBrowserURL disagree")
	}
	for _, placeholder := range []string{"SEARCH_", "BROWSER_", "_NAMESPACE", ": NAMESPACE"} {
		if strings.Contains(m, placeholder) {
			t.Errorf("placeholder %q left in the manifests", placeholder)
		}
	}
	if !strings.Contains(m, "kubernetes.io/metadata.name: "+platformNamespace+"\n") || !strings.Contains(m, "kubernetes.io/metadata.name: "+gatewayNamespace+"\n") {
		t.Errorf("the NetworkPolicy does not name the platform and gateway namespaces")
	}
}

func TestAgentsUseTheStudioTools(t *testing.T) {
	e := &environment{
		state: t.TempDir(), caDir: t.TempDir(),
		host: consoleHost, apiHost: apiHost, appsDomain: appsDomain,
		settings: settings{Port: 30443, Version: "local", Addons: []string{"agents"}},
	}
	if _, err := gatewayCertificate(e.caDir, filepath.Join(e.state, "gateway"), []string{consoleHost}); err != nil {
		t.Fatal(err)
	}
	manifests, err := e.platformManifests()
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range bytes.Split(manifests, []byte("---\n")) {
		var obj struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct{ Config json.RawMessage }
		}
		if err := yaml.Unmarshal(doc, &obj); err != nil || obj.Kind != "PlatformAddon" || obj.Metadata.Name != "agents" {
			continue
		}
		var config map[string]string
		if err := json.Unmarshal(obj.Spec.Config, &config); err != nil {
			t.Fatalf("agents spec.config: %v", err)
		}
		if config["studioSearchURL"] != studioSearchURL() || config["studioBrowserURL"] != studioBrowserURL() {
			t.Errorf("agents spec.config = %v", config)
		}
		return
	}
	t.Fatal("no agents PlatformAddon")
}

func TestCorefileRewritesTheAppsDomain(t *testing.T) {
	corefile := ".:53 {\n    errors\n}\n"
	got := corefileWithRewrites(corefile, "gw.svc", []string{"a.example", "*.apps.example"})
	want := `    rewrite name regex ^[^.]+\.apps\.example\.?$ gw.svc answer auto`
	if !strings.Contains(got, want+"\n") {
		t.Errorf("no wildcard rewrite in\n%s", got)
	}
}
