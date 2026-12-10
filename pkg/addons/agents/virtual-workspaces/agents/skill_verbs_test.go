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
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func TestSkillCatalogIncludesAddonBundledSkills(t *testing.T) {
	ag := agent()
	ag.Spec.Skills = []agentsv1alpha1.LocalObjectReference{{Name: "team-style"}}
	wsSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "team-style"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: team-style\ndescription: Team writing style.\n---\nWrite crisply.\n",
		},
	}
	c := fakes.Client(ag, wsSkill)
	srv := New(Options{
		Clusters: fakes.Manager{C: c},
		Store:    memory.New(),
		Turns:    assistantmemory.New(),
		AddonSkills: func(context.Context, string, *agentsv1alpha1.Agent) (skills.Source, error) {
			return skills.NewBundledSource(fstest.MapFS{
				"worksuite-slides/SKILL.md":            {Data: []byte("---\nname: worksuite-slides\ndescription: Slides skill.\n---\nBuild clear slides.\n")},
				"worksuite-slides/reference/layout.md": {Data: []byte("# Layout\n960x540\n")},
			})
		},
	})
	f := fixture{server: srv, client: c}

	w := f.call(t, http.MethodGet, "agents", "helper", "skill-catalog", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("skill-catalog: %d %s", w.Code, w.Body)
	}
	var cat skillCatalogResponse
	if err := json.Unmarshal(w.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Skills) != 2 {
		t.Fatalf("skills = %+v, want 2", cat.Skills)
	}
	var bundled *skillView
	for i := range cat.Skills {
		if cat.Skills[i].Name == "worksuite-slides" {
			bundled = &cat.Skills[i]
		}
	}
	if bundled == nil || bundled.Scope != skills.ScopeSystem || !bundled.Enabled || bundled.Editable {
		t.Fatalf("bundled skill view = %+v", bundled)
	}

	r := httptest.NewRequest(http.MethodGet, "/?"+"skillID="+bundled.ID, nil)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: "helper", Verb: "skill-detail",
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	req := httptest.NewRecorder()
	srv.ServeHTTP(req, r.WithContext(ctx))
	if req.Code != http.StatusOK {
		t.Fatalf("skill-detail: %d %s", req.Code, req.Body)
	}
	var detail struct {
		skillView
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(req.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Instructions != "Build clear slides.\n" || len(detail.Resources) != 1 || detail.Resources[0].Content != "# Layout\n960x540\n" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
}
