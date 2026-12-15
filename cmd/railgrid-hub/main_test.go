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

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/operator/catalog"
)

// The operator may place any add-on of its catalog in the hub
// (PlatformAddon spec.placement Hub), and the hub refuses to start with
// --hosted-addons naming one it does not carry.
func TestEveryCatalogAddonCanBeHosted(t *testing.T) {
	var carried []string
	for _, m := range addonModules {
		carried = append(carried, m.Name())
	}
	for _, name := range catalog.Names() {
		if !slices.Contains(carried, name) {
			t.Errorf("the operator's catalog has the %s add-on and the hub carries no module of it: placement Hub would stop the hub", name)
		}
	}
}

// A hosted add-on's pages are embedded in the hub's binary, so the hub's
// image has to build each add-on's micro-frontend and copy it where the
// add-on's portal package embeds it from. Without that the image builds and
// the add-on is served with no pages.
func TestHubImageCarriesTheHostedAddonsPages(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "Dockerfile.hub"))
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := string(raw)
	for _, m := range addonModules {
		name := m.Name()
		for _, want := range []string{
			fmt.Sprintf("AS portal-%s\n", name),
			fmt.Sprintf("COPY --from=portal-%[1]s /workspace/pkg/addons/%[1]s/portal/dist/ pkg/addons/%[1]s/portal/dist/\n", name),
		} {
			if !strings.Contains(dockerfile, want) {
				t.Errorf("deploy/Dockerfile.hub lacks %q: the hub would host the %s add-on without its pages", strings.TrimSpace(want), name)
			}
		}
	}
}
