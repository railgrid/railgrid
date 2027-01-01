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

package skills

import (
	"testing"

	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestMetadataPathForSubpath(t *testing.T) {
	if got := MetadataPathFor(""); got != MetadataPath {
		t.Errorf("empty = %q", got)
	}
	if got := MetadataPathFor("."); got != MetadataPath {
		t.Errorf("root = %q", got)
	}
	if got := MetadataPathFor("apps/web"); got != "apps/web/.agents/skills/.railgrid-catalog.json" {
		t.Errorf("apps/web = %q", got)
	}
}

func TestSubpathSkillActivationsIsolated(t *testing.T) {
	f := newFixture(t)
	ctx := workspace.ContextWithLedger(t.Context(), projectledger.FromControllerClient(f.client))
	scope := workspace.Scope{Cluster: testCluster, ProjectName: "shop", ProjectUID: "uid-shop"}

	webPath := MetadataPathFor("apps/web")
	apiPath := MetadataPathFor("apps/api")
	act := aiskills.Activation{Enabled: true, Version: "v1"}
	if err := setActivationAt(ctx, f.files, scope, webPath, aiskills.ScopeWorkspace, "my-skill", &act); err != nil {
		t.Fatal(err)
	}
	webMeta, _, err := readMetadataAt(ctx, f.files, scope, webPath)
	if err != nil || !webMeta.Packages["my-skill"].Enabled {
		t.Fatalf("expected my-skill enabled under apps/web, got %+v err=%v", webMeta, err)
	}
	apiMeta, _, err := readMetadataAt(ctx, f.files, scope, apiPath)
	if err != nil || apiMeta.Packages["my-skill"].Enabled {
		t.Fatalf("expected my-skill NOT enabled under apps/api, got %+v err=%v", apiMeta, err)
	}
}
