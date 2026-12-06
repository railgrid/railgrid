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

package operators

import (
	"testing"

	infrascheme "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/usage"
)

// Every counted kind has to be in the scheme the controller manager runs
// with, or the emitter would fail at the first leadership term.
func TestUsageMetersMatchScheme(t *testing.T) {
	if err := usage.Validate(usageMeters(), infrascheme.NewScheme()); err != nil {
		t.Fatal(err)
	}
}
