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

package addon

import (
	"testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/version"
)

func TestRelease(t *testing.T) {
	defer func(v string) { version.Version = v }(version.Version)

	version.Version = "dev"
	if got := (Addon{}).release(); got != "" {
		t.Errorf("a build that is no release: got %q, want none", got)
	}
	version.Version = "v0.4.7"
	if got := (Addon{}).release(); got != "v0.4.7" {
		t.Errorf("a release build: got %q, want the binary's version", got)
	}
	named := Addon{Spec: extensionsv1alpha1.AddonSpec{Release: "v2.0.0"}}
	if got := named.release(); got != "v2.0.0" {
		t.Errorf("a release the add-on names: got %q, want it over the binary's", got)
	}
}
