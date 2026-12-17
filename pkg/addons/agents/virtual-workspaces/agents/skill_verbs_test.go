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
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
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
		AddonSkills: func(context.Context, string, *agentsv1alpha1.Agent, func(context.Context, string) (bool, error)) ([]skills.Source, error) {
			src, err := skills.NewBundledSource(fstest.MapFS{
				"worksuite-slides/SKILL.md":            {Data: []byte("---\nname: worksuite-slides\ndescription: Slides skill.\n---\nBuild clear slides.\n")},
				"worksuite-slides/reference/layout.md": {Data: []byte("# Layout\n960x540\n")},
			})
			if err != nil {
				return nil, err
			}
			return []skills.Source{src}, nil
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
	var bundled, ws *skillView
	for i := range cat.Skills {
		switch cat.Skills[i].Name {
		case "worksuite-slides":
			bundled = &cat.Skills[i]
		case "team-style":
			ws = &cat.Skills[i]
		}
	}
	if bundled == nil || bundled.Scope != skills.ScopeSystem || !bundled.Enabled || bundled.Editable {
		t.Fatalf("bundled skill view = %+v", bundled)
	}
	if ws == nil || ws.Scope != skills.ScopeWorkspace || !ws.Enabled || !ws.Editable {
		t.Fatalf("workspace skill view = %+v", ws)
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

type fakeReviews struct {
	allow func(user string, attrs authorizationv1.ResourceAttributes) bool
}

func (f fakeReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (f fakeReviews) SubjectAccessReview(_ context.Context, _ string, sar *authorizationv1.SubjectAccessReview) error {
	if sar.Spec.ResourceAttributes != nil && f.allow(sar.Spec.User, *sar.Spec.ResourceAttributes) {
		sar.Status.Allowed = true
	}
	return nil
}

func TestSkillCatalogCallerRBACFiltersBundledAddonSkills(t *testing.T) {
	ag := agent()
	c := fakes.Client(ag)
	src, err := skills.NewBundledSource(fstest.MapFS{
		"worksuite-slides/SKILL.md": {Data: []byte("---\nname: worksuite-slides\ndescription: Slides skill.\n---\nSecret guide.\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	allowWorksuiteByUser := map[string]bool{"bob": true}
	srv := New(Options{
		Clusters: fakes.Manager{C: c},
		Store:    memory.New(),
		Turns:    assistantmemory.New(),
		Reviewer: virtualworkspace.NewReviewer(fakeReviews{
			allow: func(userName string, attrs authorizationv1.ResourceAttributes) bool {
				if attrs.Resource == "skills" {
					return true
				}
				return attrs.Group == "worksuite.railgrid.ai" && attrs.Resource == "mcp" && attrs.Verb == "create" && allowWorksuiteByUser[userName]
			},
		}),
		AddonSkills: func(ctx context.Context, _ string, _ *agentsv1alpha1.Agent, allowGroup func(context.Context, string) (bool, error)) ([]skills.Source, error) {
			ok, err := allowGroup(ctx, "worksuite.railgrid.ai")
			if err != nil || !ok {
				return nil, err
			}
			return []skills.Source{src}, nil
		},
	})
	callCatalog := func(caller string) skillCatalogResponse {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "agents", Name: "helper", Verb: "skill-catalog",
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r.WithContext(ctx))
		if w.Code != http.StatusOK {
			t.Fatalf("skill-catalog: %d %s", w.Code, w.Body)
		}
		var out skillCatalogResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	hasSkill := func(cat skillCatalogResponse, name string) bool {
		for _, s := range cat.Skills {
			if s.Name == name {
				return true
			}
		}
		return false
	}

	deniedCat := callCatalog("alice")
	if hasSkill(deniedCat, "worksuite-slides") {
		t.Fatalf("expected worksuite-slides to be omitted when caller lacks worksuite mcp create, got %+v", deniedCat.Skills)
	}
	allowedCat := callCatalog("bob")
	if !hasSkill(allowedCat, "worksuite-slides") {
		t.Fatalf("expected worksuite-slides when caller has mcp create, got %+v", allowedCat.Skills)
	}
}

func TestSkillCatalogBundledSkillsDoNotStarveWorkspaceSkills(t *testing.T) {
	ag := agent()
	ag.Spec.Skills = []agentsv1alpha1.LocalObjectReference{{Name: "team-critical"}}
	wsSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "team-critical"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: team-critical\ndescription: Workspace skill.\n---\nBody.\n",
		},
	}
	c := fakes.Client(ag, wsSkill)
	many := fstest.MapFS{}
	for i := 0; i < 200; i++ {
		pkg := fmt.Sprintf("bundled-%03d", i)
		many[pkg+"/SKILL.md"] = &fstest.MapFile{
			Data: []byte(fmt.Sprintf("---\nname: %s\ndescription: Bundled skill %d.\n---\nBody.\n", pkg, i)),
		}
	}
	heavySrc, err := skills.NewBundledSource(many)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Options{
		Clusters: fakes.Manager{C: c},
		Store:    memory.New(),
		Turns:    assistantmemory.New(),
		AddonSkills: func(context.Context, string, *agentsv1alpha1.Agent, func(context.Context, string) (bool, error)) ([]skills.Source, error) {
			return []skills.Source{heavySrc}, nil
		},
	})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: "helper", Verb: "skill-catalog",
	})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("skill-catalog: %d %s", w.Code, w.Body)
	}
	var out skillCatalogResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	foundWS := false
	for _, s := range out.Skills {
		if s.Name == "team-critical" && s.Scope == skills.ScopeWorkspace {
			foundWS = true
		}
	}
	if !foundWS {
		t.Fatalf("expected workspace skill team-critical to survive 200 bundled addon skills, got %d skills", len(out.Skills))
	}
	if len(out.Warnings) == 0 {
		t.Fatalf("expected package_limit warning when bundled addon skills were truncated")
	}
}
