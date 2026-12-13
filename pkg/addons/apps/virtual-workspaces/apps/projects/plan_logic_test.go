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

package projects

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type planTemplateFixture struct{ Name string }

func TestPlanProject(t *testing.T) {
	ctx := context.Background()
	resolve := func(_ context.Context, name string) (PlanTemplate, error) {
		if name != "application" {
			return PlanTemplate{}, errors.New("not a preview template")
		}
		return PlanTemplate{Name: name, Components: map[string]string{"web": "web"}, ScaffoldRepo: "github.com/x/starter"}, nil
	}
	in := PlanInputs[planTemplateFixture]{
		Templates: []planTemplateFixture{{Name: "application"}},
		Infer: func(_ context.Context, _ string, catalog []planTemplateFixture) (string, string, string, error) {
			if catalog == nil {
				return "Todo", "todo", "", nil
			}
			return "Todo", "todo", "application", nil
		},
		Resolve: resolve,
		Slugify: strings.ToLower,
		DefersImplementation: func(prompt string) bool {
			return prompt == "create a blank project"
		},
	}
	plan, err := PlanProject(ctx, PlanRequest{Prompt: "a todo app"}, in)
	if err != nil || plan.Template != "application" || plan.DisplayName != "Todo" || plan.Scaffold == nil || len(plan.AvailableTemplates) != 1 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	// A pinned template needs no inference and no prompt.
	plan, err = PlanProject(ctx, PlanRequest{TemplateName: "application"}, in)
	if err != nil || plan.DisplayName != "application project" || plan.RepositoryName != "application project" {
		t.Fatalf("pinned = %+v, %v", plan, err)
	}
	plan, err = PlanProject(ctx, PlanRequest{Prompt: "create a blank project"}, PlanInputs[planTemplateFixture]{
		DefersImplementation: in.DefersImplementation,
		Infer:                func(context.Context, string, []planTemplateFixture) (string, string, string, error) { return "", "", "", nil },
		Slugify:              strings.ToLower,
	})
	if err != nil || plan.Template != "" || !plan.AllowEmptyTemplate {
		t.Fatalf("blank = %+v, %v", plan, err)
	}
	if _, err := PlanProject(ctx, PlanRequest{}, in); !errors.Is(err, ErrPlanInvalid) {
		t.Errorf("empty request err = %v", err)
	}
	if _, err := PlanProject(ctx, PlanRequest{Prompt: "an app"}, PlanInputs[planTemplateFixture]{}); !errors.Is(err, ErrPlanInvalid) || err.Error() != NoPreviewTemplatesMessage {
		t.Errorf("no templates err = %v", err)
	}
	if _, err := PlanProject(ctx, PlanRequest{TemplateName: "database"}, in); err == nil {
		t.Error("non-preview template accepted")
	}
}
