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

package catalog

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
)

// The add-on Templates' scaffolds are the add-on scaffold's flavours,
// published to railgrid/scaffold-addon by publish-addon-scaffold.yaml from
// every release, each flavour a branch and a tag line of that repository:
//
//	flavour   branch     tag
//	base      main       <release tag>
//	database  database   database-<release tag>
//	backend   backend    backend-<release tag>
//
// A Template names its flavour, not a ref: spec.development.scaffold.ref is
// the token ${railgrid.scaffold.<flavour>}, resolved when the Templates are
// seeded. A release build resolves it to the flavour's tag for its own
// version, which the release publishes from the same commit, so a release
// pins its own scaffold by construction and no release names a tag before it
// exists. Any other build (the dev loop) resolves it to the flavour's
// branch, the newest release's export.
const scaffoldRefTokenPrefix = "${railgrid.scaffold."

// ScaffoldFlavourBase is the flavour on the scaffold repository's default
// branch, whose tags carry no flavour prefix.
const ScaffoldFlavourBase = "base"

// ScaffoldRef is the ref of a scaffold flavour for a build of version: its
// tag when version is a release's, its branch otherwise.
func ScaffoldRef(flavour, version string) string {
	if krobackend.IsReleaseVersion(version) {
		if flavour == ScaffoldFlavourBase {
			return version
		}
		return flavour + "-" + version
	}
	if flavour == ScaffoldFlavourBase {
		return "main"
	}
	return flavour
}

// resolveScaffoldRef replaces a Template's ${railgrid.scaffold.<flavour>}
// token, if its scaffold has one, with the flavour's ref for version. A ref
// that is not a token is left as written.
func resolveScaffoldRef(object map[string]any, version string) error {
	ref, found, err := unstructured.NestedString(object, "spec", "development", "scaffold", "ref")
	if err != nil || !found {
		return err
	}
	flavour, ok := strings.CutPrefix(ref, scaffoldRefTokenPrefix)
	if !ok {
		return nil
	}
	flavour, ok = strings.CutSuffix(flavour, "}")
	if !ok || flavour == "" || strings.ContainsAny(flavour, "${}/ ") {
		return fmt.Errorf("spec.development.scaffold.ref %q is not a %s<flavour>} token", ref, scaffoldRefTokenPrefix)
	}
	return unstructured.SetNestedField(object, ScaffoldRef(flavour, version), "spec", "development", "scaffold", "ref")
}
