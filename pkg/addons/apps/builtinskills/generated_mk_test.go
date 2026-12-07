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
	"os"
	"path/filepath"
	"testing"
)

// The build-addon skill hands a project from an earlier scaffold the
// scaffold's own `generated` target: the two files are one.
func TestBuildAddonGeneratedMkIsTheScaffolds(t *testing.T) {
	skill, err := FS.ReadFile("build-addon/generated.mk")
	if err != nil {
		t.Fatal(err)
	}
	scaffold, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "hack", "addon-scaffold", "generated.mk"))
	if err != nil {
		t.Fatal(err)
	}
	if string(skill) != string(scaffold) {
		t.Fatal("build-addon/generated.mk differs from hack/addon-scaffold/generated.mk: copy the scaffold's")
	}
}
