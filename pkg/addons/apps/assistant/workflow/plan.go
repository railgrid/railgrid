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

package workflow

import (
	"context"
	"errors"
	"strings"
)

// The creation wizard's blueprint: what a project would be (a proposed name,
// the recommended development Template, the starter code it attaches),
// created from nothing. The portal shows it as a confirm step and then
// creates the project with the confirmed Template. Choosing a Template from a
// prompt takes a model; that inference is injected (PlanInputs.Infer), and
// everything around it is here.

// NoPreviewTemplatesMessage is the answer when no Template can give a new
// app a browser preview.
const NoPreviewTemplatesMessage = "No development templates are available for app creation. A template needs spec.exposure: public and a development component port to provide a browser preview by default."

// ErrPlanInvalid marks a plan request that cannot be planned as asked.
var ErrPlanInvalid = errors.New("invalid project plan request")

// PlanRequest is the wizard's intake.
type PlanRequest struct {
	// Prompt is what to build, in the person's words.
	Prompt string `json:"prompt"`
	// TemplateName pins the Template instead of inferring it.
	TemplateName string `json:"templateName,omitempty"`
}

// PlanScaffold is the starter code a plan attaches.
type PlanScaffold struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref,omitempty"`
}

// ProjectPlan is the blueprint the wizard confirms. T is the view of a
// Template the wizard lists.
type ProjectPlan[T any] struct {
	DisplayName    string `json:"displayName"`
	RepositoryName string `json:"repositoryName"`
	// Template is the recommended development Template. A request for an
	// explicitly blank project may leave it out; an app idea may not.
	Template           string `json:"template,omitempty"`
	AllowEmptyTemplate bool   `json:"allowEmptyTemplate,omitempty"`
	// Components maps the Template's components to their directories.
	Components map[string]string `json:"components,omitempty"`
	Scaffold   *PlanScaffold     `json:"scaffold,omitempty"`
	// AvailableTemplates lets the wizard offer alternatives without a
	// second round trip.
	AvailableTemplates []T `json:"availableTemplates"`
}

// PlanTemplate is a resolved, preview-capable Template.
type PlanTemplate struct {
	Name         string
	Components   map[string]string
	ScaffoldRepo string
	ScaffoldRef  string
}

// PlanInputs is what planning reads.
type PlanInputs[T any] struct {
	// Templates are the Templates a project can be created on.
	Templates []T
	// DefersImplementation reports a prompt that asks for a blank project.
	DefersImplementation func(prompt string) bool
	// Infer names the project and, given a catalog, picks a Template from
	// the prompt; a nil catalog asks for naming only.
	Infer func(ctx context.Context, prompt string, catalog []T) (displayName, repositoryName, templateName string, err error)
	// Resolve reads a Template and fails unless it gives a preview.
	Resolve func(ctx context.Context, name string) (PlanTemplate, error)
	// Slugify makes a repository name of a display name.
	Slugify func(string) string
}

// PlanProject plans the project req asks for, creating nothing. A request
// that cannot be planned wraps ErrPlanInvalid.
func PlanProject[T any](ctx context.Context, req PlanRequest, in PlanInputs[T]) (ProjectPlan[T], error) {
	prompt := strings.TrimSpace(req.Prompt)
	templateName := strings.TrimSpace(req.TemplateName)
	if prompt == "" && templateName == "" {
		return ProjectPlan[T]{}, planError("prompt or templateName is required to plan a project")
	}
	allowEmpty := templateName == "" && in.DefersImplementation != nil && in.DefersImplementation(prompt)
	if len(in.Templates) == 0 && templateName == "" && !allowEmpty {
		return ProjectPlan[T]{}, planError(NoPreviewTemplatesMessage)
	}
	plan := ProjectPlan[T]{AvailableTemplates: in.Templates, AllowEmptyTemplate: allowEmpty}
	if plan.AvailableTemplates == nil {
		plan.AvailableTemplates = []T{}
	}
	// A prompt runs the same inference creation does, so the proposal and
	// the eventual project agree; a pinned Template needs naming only.
	if prompt != "" {
		if in.Infer == nil {
			return ProjectPlan[T]{}, errors.New("project planning needs a model to read the prompt")
		}
		catalog := in.Templates
		if templateName != "" {
			catalog = nil
		}
		name, repo, inferred, err := in.Infer(ctx, prompt, catalog)
		if err != nil {
			return ProjectPlan[T]{}, err
		}
		plan.DisplayName, plan.RepositoryName = name, repo
		if templateName == "" {
			templateName = strings.TrimSpace(inferred)
		}
	}
	if templateName == "" && !allowEmpty {
		return ProjectPlan[T]{}, planError("Project planning did not select a development template. Choose an available template before creating an app with a runtime and preview.")
	}
	if templateName != "" {
		if in.Resolve == nil {
			return ProjectPlan[T]{}, errors.New("project planning cannot read templates")
		}
		t, err := in.Resolve(ctx, templateName)
		if err != nil {
			return ProjectPlan[T]{}, err
		}
		plan.Template, plan.Components = t.Name, t.Components
		if t.ScaffoldRepo != "" {
			plan.Scaffold = &PlanScaffold{Repository: t.ScaffoldRepo, Ref: t.ScaffoldRef}
		}
	}
	if plan.DisplayName == "" {
		plan.DisplayName = DefaultPlanDisplayName(plan.Template, prompt)
	}
	if plan.RepositoryName == "" && in.Slugify != nil {
		plan.RepositoryName = in.Slugify(plan.DisplayName)
	}
	return plan, nil
}

// DefaultPlanDisplayName names a project when inference did not: the
// prompt's start, else the Template's.
func DefaultPlanDisplayName(template, prompt string) string {
	if p := strings.TrimSpace(prompt); p != "" {
		if len(p) > 60 {
			p = p[:60]
		}
		return p
	}
	if template != "" {
		return template + " project"
	}
	return "New project"
}

type planErr string

func (e planErr) Error() string        { return string(e) }
func (e planErr) Is(target error) bool { return target == ErrPlanInvalid }

func planError(message string) error { return planErr(message) }
