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

package builtinskills

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The railgrid-auth skill pins the Auth SDK release that lives in this add-on.
func TestRailgridAuthSkillPinsThePackageVersion(t *testing.T) {
	raw, err := os.ReadFile("../../apps/sdk/auth-node/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	pin := `"` + pkg.Name + `": "` + pkg.Version + `"`
	for _, file := range []string{"railgrid-auth/SKILL.md", "railgrid-auth/express.md"} {
		doc, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(doc), pin) {
			t.Errorf("%s does not pin %s", file, pin)
		}
	}
}
