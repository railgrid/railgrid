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
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

func project() *appsv1alpha1.Project {
	p := &appsv1alpha1.Project{}
	p.Name = "demo"
	p.Spec.DisplayName = "Demo App"
	p.Spec.Memory = appsv1alpha1.ProjectMemory{
		Goals:        []string{"Ship a todo app"},
		Requirements: []string{"Users can add todos"},
		Constraints:  []string{"Keep it small"},
	}
	return p
}

func open(t *testing.T, opts Options) map[string]tools.Tool {
	t.Helper()
	set, err := New(opts).Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	byName := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		if err := tool.Validate(); err != nil {
			t.Fatalf("tool %s: %v", tool.Name, err)
		}
		byName[tool.Name] = tool
	}
	return byName
}

func call(t *testing.T, tool tools.Tool, args string, out any) {
	t.Helper()
	raw, err := tool.Exec(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s: %v", tool.Name, err)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatalf("%s result is not JSON: %v\n%s", tool.Name, err, raw)
	}
}

func baseOptions(p *appsv1alpha1.Project, repo *Repository, files []string) Options {
	return Options{
		Project:    func(context.Context) (*appsv1alpha1.Project, error) { return p, nil },
		Repository: func(context.Context) (*Repository, error) { return repo, nil },
		Files: func(_ context.Context, limit int) ([]string, bool, error) {
			if len(files) > limit {
				return files[:limit], true, nil
			}
			return files, false, nil
		},
	}
}

func TestToolsAreReadsWithSchemas(t *testing.T) {
	got := open(t, baseOptions(project(), nil, nil))
	want := []string{ToolPlanProjectChanges, ToolCheckProjectReadiness, ToolPrepareProjectDeployment, ToolInspectDevelopmentTemplate, ToolGetRuntimeStatus, ToolGetPreviewURL}
	if len(got) != len(want) {
		t.Fatalf("tools = %d, want %d", len(got), len(want))
	}
	for _, name := range want {
		tool, ok := got[name]
		if !ok {
			t.Fatalf("missing tool %s", name)
		}
		if tool.Effect != assistant.ToolRead || tool.Approval != tools.ApprovalNever {
			t.Errorf("%s effect=%s approval=%s, want a read that asks nobody", name, tool.Effect, tool.Approval)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.SchemaOrEmpty(), &schema); err != nil || schema["type"] != "object" {
			t.Errorf("%s schema = %s, want an object schema", name, tool.Schema)
		}
	}
}

func TestOpenNeedsAProject(t *testing.T) {
	if _, err := New(Options{}).Open(context.Background(), tools.TurnInfo{}); err == nil {
		t.Fatal("Open without a project succeeded")
	}
}

func TestPlanFromMemoryRepositoryAndWorkspace(t *testing.T) {
	repo := &Repository{Ref: "demo-repo", Name: "demo", Status: RepositoryReady}
	byName := open(t, baseOptions(project(), repo, []string{"package.json", "src/app.tsx"}))
	var plan Plan
	call(t, byName[ToolPlanProjectChanges], `{"includeFiles":true,"maxFiles":5}`, &plan)
	if plan.Summary != "Plan project changes for Demo App." {
		t.Errorf("summary = %q", plan.Summary)
	}
	if !reflect.DeepEqual(plan.Requirements, []string{"Users can add todos"}) || !reflect.DeepEqual(plan.Files, []string{"package.json", "src/app.tsx"}) {
		t.Errorf("plan = %+v", plan)
	}
	if plan.Repository == nil || plan.Repository.Status != RepositoryReady {
		t.Errorf("repository = %+v", plan.Repository)
	}
	if len(plan.Steps) != 2 || !strings.Contains(plan.Steps[1], "Inspect the listed workspace files") {
		t.Errorf("steps = %q", plan.Steps)
	}

	// Planning leaves files out unless asked.
	var bare Plan
	call(t, byName[ToolPlanProjectChanges], `{}`, &bare)
	if len(bare.Files) != 0 {
		t.Errorf("files = %q, want none by default", bare.Files)
	}
}

func TestPlanBoundsLargeResultAsJSON(t *testing.T) {
	p := project()
	p.Spec.DisplayName = strings.Repeat("Demo App ", 80)
	for range 80 {
		p.Spec.Memory.Goals = append(p.Spec.Memory.Goals, strings.Repeat("goal ", 80))
		p.Spec.Memory.Requirements = append(p.Spec.Memory.Requirements, strings.Repeat("requirement ", 80))
		p.Spec.Memory.Constraints = append(p.Spec.Memory.Constraints, strings.Repeat("constraint ", 80))
	}
	byName := open(t, baseOptions(p, nil, nil))
	raw, err := byName[ToolPlanProjectChanges].Exec(context.Background(), json.RawMessage(`{"includeFiles":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxResultBytes {
		t.Fatalf("result is %d bytes, want <= %d", len(raw), maxResultBytes)
	}
	var plan Plan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil || len(plan.Steps) == 0 {
		t.Fatalf("bounded plan = %s (%v)", raw, err)
	}
}

func TestReadinessReportsWhatIsMissing(t *testing.T) {
	ready := &Repository{Ref: "r", Status: RepositoryReady}
	for _, tc := range []struct {
		name    string
		mutate  func(*appsv1alpha1.Project)
		repo    *Repository
		files   []string
		status  string
		summary string
	}{
		{name: "ready", repo: ready, files: []string{"package.json"}, status: "ready_to_verify", summary: "has the context needed"},
		{name: "requirements", mutate: func(p *appsv1alpha1.Project) { p.Spec.Memory.Requirements = nil }, repo: ready, files: []string{"a"}, status: "needs_requirements"},
		{name: "repository provisioning", repo: &Repository{Status: RepositoryProvisioning}, files: []string{"a"}, status: "needs_repository", summary: "waiting for its Git repository"},
		{name: "no repository", files: []string{"a"}, status: "needs_repository", summary: "needs a ready Git repository"},
		{name: "no files", repo: ready, status: "needs_workspace_context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project()
			if tc.mutate != nil {
				tc.mutate(p)
			}
			var result Readiness
			call(t, open(t, baseOptions(p, tc.repo, tc.files))[ToolCheckProjectReadiness], `{}`, &result)
			if result.Status != tc.status || !strings.Contains(result.Summary, tc.summary) {
				t.Fatalf("readiness = %+v, want %s containing %q", result, tc.status, tc.summary)
			}
		})
	}
}

func TestReadinessRecommendsChecksFromFiles(t *testing.T) {
	var result Readiness
	call(t, open(t, baseOptions(project(), nil, []string{"package.json"}))[ToolCheckProjectReadiness], `{}`, &result)
	if !reflect.DeepEqual(result.RecommendedChecks, []string{"build", "test"}) {
		t.Errorf("checks = %q", result.RecommendedChecks)
	}
	call(t, open(t, baseOptions(project(), nil, []string{"main.go"}))[ToolCheckProjectReadiness], `{}`, &result)
	if !reflect.DeepEqual(result.RecommendedChecks, []string{"build"}) {
		t.Errorf("checks = %q", result.RecommendedChecks)
	}
}

func TestDeploymentReadyAndBlocked(t *testing.T) {
	var result Deployment
	call(t, open(t, baseOptions(project(), &Repository{Status: RepositoryReady}, []string{"package.json"}))[ToolPrepareProjectDeployment], `{}`, &result)
	if result.Status != "ready_for_build" || len(result.Blockers) != 0 || result.Artifact.Type != "oci-image" || result.Runtime.Status != "not_configured" {
		t.Fatalf("deployment = %+v", result)
	}
	p := project()
	p.Spec.Memory.Requirements = nil
	call(t, open(t, baseOptions(p, nil, nil))[ToolPrepareProjectDeployment], `{}`, &result)
	if result.Status != "blocked" || len(result.Blockers) != 3 {
		t.Fatalf("deployment = %+v, want three blockers", result)
	}
}

func TestFileListIsBoundedAndMarked(t *testing.T) {
	files := make([]string, 60)
	for i := range files {
		files[i] = fmt.Sprintf("f%02d", i)
	}
	var result Readiness
	call(t, open(t, baseOptions(project(), nil, files))[ToolCheckProjectReadiness], `{"maxFiles":500}`, &result)
	if len(result.Files) != 51 || result.Files[50] != "+more (limit 50)" {
		t.Fatalf("files = %d, last %q", len(result.Files), result.Files[len(result.Files)-1])
	}
}

func TestErrorsReachTheModel(t *testing.T) {
	opts := baseOptions(project(), nil, nil)
	opts.Files = func(context.Context, int) ([]string, bool, error) { return nil, false, errors.New("disk gone") }
	_, err := open(t, opts)[ToolCheckProjectReadiness].Exec(context.Background(), json.RawMessage(`{}`))
	if err == nil || !strings.Contains(err.Error(), "disk gone") {
		t.Fatalf("err = %v", err)
	}
	_, err = open(t, opts)[ToolPlanProjectChanges].Exec(context.Background(), json.RawMessage(`{"maxFiles":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "arguments") {
		t.Fatalf("bad arguments err = %v", err)
	}
}

func applicationTemplate(name string) unstructured.Unstructured {
	obj := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"displayName": "Simple application",
			"description": "A development-capable application",
			"agent":       map[string]any{"usage": "Use this for a simple app."},
			"development": map[string]any{"components": map[string]any{
				"frontend": map[string]any{"workspacePath": "web", "devImage": "${railgrid.devImage.node}", "port": "http"},
				"backend":  map[string]any{"workspacePath": "api", "devImage": "${railgrid.devImage.node}", "startCommand": "npm run dev || npm start"},
			}},
		},
	}}
	return obj
}

func inspect(t *testing.T, items []unstructured.Unstructured, auth func(*unstructured.Unstructured) (bool, string)) TemplateInspection {
	t.Helper()
	opts := baseOptions(project(), nil, nil)
	opts.Templates = func(context.Context) ([]unstructured.Unstructured, error) { return items, nil }
	opts.AuthSupport = auth
	var result TemplateInspection
	call(t, open(t, opts)[ToolInspectDevelopmentTemplate], `{}`, &result)
	return result
}

func TestInspectTemplatesFiltersAndCarriesContracts(t *testing.T) {
	prodOnly := applicationTemplate("database")
	unstructured.RemoveNestedField(prodOnly.Object, "spec", "development")
	platform := applicationTemplate("universal-coding-sandbox")
	platform.SetLabels(map[string]string{PlatformOwnedLabel: "true"})
	result := inspect(t, []unstructured.Unstructured{prodOnly, applicationTemplate("application"), platform}, nil)
	if result.Status != "ok" || len(result.Templates) != 1 {
		t.Fatalf("result = %+v, want one template", result)
	}
	c := result.Templates[0]
	if c.Name != "application" || c.DisplayName != "Simple application" || c.AgentUsage != "Use this for a simple app." {
		t.Fatalf("candidate = %+v", c)
	}
	if c.Components["frontend"].WorkspacePath != "web" {
		t.Errorf("components = %+v", c.Components)
	}
	// The runtime contract is what stops code being written in a language
	// its sandbox cannot run.
	if b := c.Components["backend"]; b.Toolchain != "node" || b.StartCommand != "npm run dev || npm start" {
		t.Errorf("backend = %+v, want toolchain and start command", b)
	}
	if c.RailgridAuthSupported || c.RailgridAuthReason != "not_declared" {
		t.Errorf("auth = %v %q, want not_declared without a checker", c.RailgridAuthSupported, c.RailgridAuthReason)
	}
}

func TestInspectTemplatesReturnsEveryEligibleTemplateSorted(t *testing.T) {
	var items []unstructured.Unstructured
	for _, name := range []string{"zeta", "alpha", "delta", "beta"} {
		items = append(items, applicationTemplate(name))
	}
	result := inspect(t, items, func(obj *unstructured.Unstructured) (bool, string) {
		if obj.GetName() == "alpha" {
			return true, "supported"
		}
		return false, "pending"
	})
	var names []string
	for _, c := range result.Templates {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"alpha", "beta", "delta", "zeta"}) {
		t.Fatalf("names = %q", names)
	}
	if !result.Templates[0].RailgridAuthSupported || result.Templates[1].RailgridAuthReason != "pending" {
		t.Errorf("auth not carried: %+v", result.Templates[:2])
	}
	if !strings.Contains(result.Summary, "railgridAuthSupported") {
		t.Errorf("summary = %q", result.Summary)
	}
}

// A template's DEVELOPMENT MODE contract is thousands of characters in; it
// must reach the model whole.
func TestInspectTemplatesCarriesFullAgentUsage(t *testing.T) {
	usage := strings.Repeat("Production guidance that buries the runtime contract. ", 70) +
		"DEVELOPMENT MODE: each tier runs a Node.js dev server; write package.json."
	obj := applicationTemplate("application")
	_ = unstructured.SetNestedField(obj.Object, usage, "spec", "agent", "usage")
	result := inspect(t, []unstructured.Unstructured{obj}, nil)
	if result.Templates[0].AgentUsage != usage {
		t.Errorf("agent usage was cut to %d of %d chars", len(result.Templates[0].AgentUsage), len(usage))
	}
	if strings.Contains(result.Summary, "shortened") {
		t.Errorf("summary claims a cut: %q", result.Summary)
	}
}

// An oversized catalog is shortened, never dropped from.
func TestInspectTemplatesBoundsOversizedCatalog(t *testing.T) {
	usage := strings.Repeat("x", usageChars)
	var items []unstructured.Unstructured
	for i := range 40 {
		obj := applicationTemplate(fmt.Sprintf("template-%02d", i))
		_ = unstructured.SetNestedField(obj.Object, usage, "spec", "agent", "usage")
		items = append(items, obj)
	}
	result := inspect(t, items, nil)
	if len(result.Templates) != 40 {
		t.Fatalf("templates = %d, want all 40", len(result.Templates))
	}
	raw, _ := json.Marshal(result.Templates)
	if len(raw) > inspectionMaxBytes {
		t.Errorf("encoded = %d bytes, want <= %d", len(raw), inspectionMaxBytes)
	}
	if !strings.Contains(result.Summary, "shortened") {
		t.Errorf("summary = %q, want the describe_template pointer", result.Summary)
	}
}

func TestInspectTemplatesUnavailableAndEmpty(t *testing.T) {
	var result TemplateInspection
	call(t, open(t, baseOptions(project(), nil, nil))[ToolInspectDevelopmentTemplate], `{}`, &result)
	if result.Status != "unavailable" {
		t.Errorf("no lister: %+v", result)
	}
	opts := baseOptions(project(), nil, nil)
	opts.Templates = func(context.Context) ([]unstructured.Unstructured, error) { return nil, errors.New("forbidden") }
	call(t, open(t, opts)[ToolInspectDevelopmentTemplate], `{}`, &result)
	if result.Status != "unavailable" || !strings.Contains(result.Summary, "forbidden") {
		t.Errorf("list error: %+v", result)
	}
	if got := inspect(t, nil, nil); got.Status != "empty" {
		t.Errorf("empty catalog: %+v", got)
	}
}

func runtimeOptions(preview Preview, bound bool, err error) Options {
	opts := baseOptions(project(), nil, nil)
	opts.Preview = func(context.Context) (Preview, bool, error) { return preview, bound, err }
	return opts
}

func TestRuntimeStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   Options
		status string
	}{
		{name: "no resolver", opts: baseOptions(project(), nil, nil), status: "not_configured"},
		{name: "no binding", opts: runtimeOptions(Preview{}, false, nil), status: "not_configured"},
		{name: "reachable", opts: runtimeOptions(Preview{Ready: true, PreviewURL: "https://demo.example"}, true, nil), status: "reachable"},
		{name: "provisioning", opts: runtimeOptions(Preview{Reason: "edge_provisioning", Message: "Preview is getting ready."}, true, nil), status: "provisioning"},
		{name: "unavailable", opts: runtimeOptions(Preview{}, true, errors.New("instance read failed")), status: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result RuntimeResult
			call(t, open(t, tc.opts)[ToolGetRuntimeStatus], `{}`, &result)
			if result.Status != tc.status {
				t.Fatalf("status = %+v, want %s", result, tc.status)
			}
		})
	}
	// Provisioning does not suggest a restart or logs.
	var result RuntimeResult
	call(t, open(t, runtimeOptions(Preview{Reason: "edge_provisioning", Message: "getting ready"}, true, nil))[ToolGetRuntimeStatus], `{}`, &result)
	for _, step := range result.NextSteps {
		if strings.Contains(step, "restart") || strings.Contains(step, "log") {
			t.Errorf("provisioning suggests %q", step)
		}
	}
	if !strings.Contains(result.Summary, "(reason: edge_provisioning)") {
		t.Errorf("summary = %q", result.Summary)
	}
}

func TestPreviewURL(t *testing.T) {
	var result RuntimeResult
	call(t, open(t, runtimeOptions(Preview{Ready: true, PreviewURL: "https://demo.example"}, true, nil))[ToolGetPreviewURL], `{}`, &result)
	if result.Status != "available" || result.PreviewURL != "https://demo.example" {
		t.Fatalf("live = %+v", result)
	}
	call(t, open(t, runtimeOptions(Preview{}, true, nil))[ToolGetPreviewURL], `{}`, &result)
	if result.Status != "provisioning" || result.Summary != "Preview is getting ready." {
		t.Fatalf("starting = %+v", result)
	}
	// Without a live runtime the URL the project records is reported.
	p := project()
	p.Status.Environments = []appsv1alpha1.ProjectEnvironmentStatus{{
		Name:     "development",
		Bindings: []appsv1alpha1.ProjectProviderBindingStatus{{Name: "dev", Outputs: map[string]string{"previewURL": "https://recorded.example"}}},
	}}
	call(t, open(t, baseOptions(p, nil, nil))[ToolGetPreviewURL], `{}`, &result)
	if result.Status != "ready" || result.PreviewURL != "https://recorded.example" {
		t.Fatalf("recorded = %+v", result)
	}
	call(t, open(t, baseOptions(project(), nil, nil))[ToolGetPreviewURL], `{}`, &result)
	if result.Status != "not_configured" {
		t.Fatalf("none = %+v", result)
	}
}

func TestReviewContent(t *testing.T) {
	content, err := ReviewContent(ReviewTarget{Type: " Current_Workspace "})
	if err != nil || content != "Review the current Project workspace." {
		t.Fatalf("default = %q, %v", content, err)
	}
	content, err = ReviewContent(ReviewTarget{Type: ReviewTargetCurrentWorkspace, Instructions: " focus on auth "})
	if err != nil || content != "focus on auth" {
		t.Fatalf("instructions = %q, %v", content, err)
	}
	if _, err := ReviewContent(ReviewTarget{Type: "commit"}); err == nil {
		t.Error("unknown target accepted")
	}
	if _, err := ReviewContent(ReviewTarget{Type: ReviewTargetCurrentWorkspace, Instructions: strings.Repeat("x", reviewInstructionsMaxBytes+1)}); err == nil {
		t.Error("oversized instructions accepted")
	}
}

type templateView struct{ Name string }

func TestPlanProject(t *testing.T) {
	ctx := context.Background()
	resolve := func(_ context.Context, name string) (PlanTemplate, error) {
		if name != "application" {
			return PlanTemplate{}, errors.New("not a preview template")
		}
		return PlanTemplate{Name: name, Components: map[string]string{"web": "web"}, ScaffoldRepo: "github.com/x/starter"}, nil
	}
	in := PlanInputs[templateView]{
		Templates: []templateView{{Name: "application"}},
		Infer: func(_ context.Context, _ string, catalog []templateView) (string, string, string, error) {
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
	plan, err = PlanProject(ctx, PlanRequest{Prompt: "create a blank project"}, PlanInputs[templateView]{
		DefersImplementation: in.DefersImplementation,
		Infer:                func(context.Context, string, []templateView) (string, string, string, error) { return "", "", "", nil },
		Slugify:              strings.ToLower,
	})
	if err != nil || plan.Template != "" || !plan.AllowEmptyTemplate {
		t.Fatalf("blank = %+v, %v", plan, err)
	}
	if _, err := PlanProject(ctx, PlanRequest{}, in); !errors.Is(err, ErrPlanInvalid) {
		t.Errorf("empty request err = %v", err)
	}
	if _, err := PlanProject(ctx, PlanRequest{Prompt: "an app"}, PlanInputs[templateView]{}); !errors.Is(err, ErrPlanInvalid) || err.Error() != NoPreviewTemplatesMessage {
		t.Errorf("no templates err = %v", err)
	}
	if _, err := PlanProject(ctx, PlanRequest{TemplateName: "database"}, in); err == nil {
		t.Error("non-preview template accepted")
	}
}
