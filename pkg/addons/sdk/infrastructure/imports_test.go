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

package infrastructure

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const forbiddenPrefix = "github.com/railgrid/railgrid/pkg/addons/infrastructure"

func TestDoesNotImportInfrastructureAddon(t *testing.T) {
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
		if dep == forbiddenPrefix || strings.HasPrefix(dep, forbiddenPrefix+"/") {
			t.Errorf("transitively imports %s: sdk/infrastructure must not depend on pkg/addons/infrastructure", dep)
		}
	}
	if !seen {
		t.Fatal("expected transitive dependencies from go list -test")
	}
}
