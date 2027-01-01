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

package agents

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestNoAgentsAddonImports(t *testing.T) {
	const forbidden = "github.com/railgrid/railgrid/pkg/addons/agents"
	cmd := exec.Command("go", "list", "-test", "-f", `{{join .Deps "\n"}}`, ".")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -test failed: %v", err)
	}
	seen := false
	for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if dep == "" {
			continue
		}
		seen = true
		if dep == forbidden || strings.HasPrefix(dep, forbidden+"/") {
			t.Errorf("transitively imports forbidden package %s", dep)
		}
	}
	if !seen {
		t.Fatal("expected transitive dependencies from go list -test")
	}
}
