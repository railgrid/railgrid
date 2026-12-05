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

// Package workflow is the App Studio assistant's project workflow tools: the
// deterministic reads that plan a change, check a project's handoff
// readiness, prepare its deployment, inspect the development Templates it may
// run on, and report its development runtime and preview. Every one is a
// read: none changes the project, the working copy or the sandbox.
//
// In App Studio each was an eino graph tool built with eino-examples'
// graphtool (normalize, read context, format). The graphs had no branches
// and no state of their own, so here each is a plain tools.Tool doing the
// same three steps in order; nothing of their behaviour needed a graph.
//
// # What it needs injected
//
// New takes Options, all read per call so a tool sees the project as it is
// now:
//
//   - Project: the turn's Project (required).
//   - Repository: the state of its code Repository, nil when it has none.
//   - Files: the working copy's paths, bounded.
//   - Templates: the workspace's infrastructure Templates, and AuthSupport,
//     whether a Template's Railgrid Auth capability is verified (the
//     projects verbs' check).
//   - Preview: the development preview as the development verbs resolve it
//     (authorize-development-preview), and whether the project has a
//     development binding at all.
//
// A nil Files, Templates or Preview leaves that part out the way App Studio
// did when it had no client: no file list, an unavailable catalog, a
// not_configured runtime.
//
// # Provenance
//
// Ported from providers/app-studio/api: assistant_workflow.go (the tools
// above and their result shapes, unchanged), the non-model parts of
// project_plan.go (plan.go) and the review turn request of
// assistant_review.go (review.go). Not here: get_runtime_logs,
// verify_development_runtime, restart_runtime, set_runtime_env and
// exec_command, which v1 built in the same graph registry but which live in
// assistant_runtime_tools.go and belong with the sandbox and exec tools; the
// graph permission and durable-ledger adapters, which are tools.Assemble's;
// and the exec action-feed callbacks, which are the actionfeed package's.
// assistant_eino_plan_progress.go was taken by runtime/adk (plan.go).
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// The tools' names, as the model and the action feed know them.
const (
	ToolPlanProjectChanges         = "plan_project_changes"
	ToolCheckProjectReadiness      = "check_project_readiness"
	ToolPrepareProjectDeployment   = "prepare_project_deployment"
	ToolInspectDevelopmentTemplate = "inspect_development_templates"
	ToolGetRuntimeStatus           = "get_runtime_status"
	ToolGetPreviewURL              = "get_preview_url"
)

// maxResultBytes bounds a plan handed to the model.
const maxResultBytes = 4096

// Repository statuses the readiness and deployment checks distinguish.
const (
	RepositoryReady        = "ready"
	RepositoryProvisioning = "provisioning"
)

// Repository is the project's code Repository as the assistant sees it.
type Repository struct {
	Ref    string `json:"ref,omitempty"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status,omitempty"`
}

// Preview is the development preview: the answer of
// authorize-development-preview.
type Preview struct {
	Ready          bool   `json:"ready"`
	PreviewURL     string `json:"previewURL,omitempty"`
	Message        string `json:"message,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ObservedAccess string `json:"observedAccess,omitempty"`
}

// Options is what the tools read.
type Options struct {
	// Project is the turn's Project.
	Project func(ctx context.Context) (*appsv1alpha1.Project, error)
	// Repository is its Repository, nil when it has none.
	Repository func(ctx context.Context) (*Repository, error)
	// Files lists at most limit working-copy paths and whether there were
	// more.
	Files func(ctx context.Context, limit int) (paths []string, truncated bool, err error)
	// Templates lists the workspace's infrastructure Templates.
	Templates func(ctx context.Context) ([]unstructured.Unstructured, error)
	// AuthSupport reports a Template's verified Railgrid Auth capability
	// and the reason it has it or not; nil reports none.
	AuthSupport func(template *unstructured.Unstructured) (supported bool, reason string)
	// Preview resolves the development preview. bound is false when the
	// project has no development binding, so nothing is deployed; an error
	// is a bound runtime whose status is unavailable.
	Preview func(ctx context.Context) (preview Preview, bound bool, err error)
}

// New is the Source of the workflow tools.
func New(opts Options) tools.Source {
	return tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		if opts.Project == nil {
			return tools.Set{}, errors.New("workflow tools need the project")
		}
		return tools.Set{Tools: opts.tools()}, nil
	})
}

const filesSchema = `{"type":"object","properties":{"includeFiles":{"type":"boolean","description":"Whether to include a bounded current workspace file list."},"maxFiles":{"type":"integer","minimum":1,"maximum":50,"description":"Maximum workspace file paths to include when includeFiles is true."}}}`

func (o Options) tools() []tools.Tool {
	read := func(name, description, schema string, exec func(context.Context, json.RawMessage) (any, error)) tools.Tool {
		return tools.Tool{
			Name:        name,
			Description: description,
			Schema:      json.RawMessage(schema),
			Effect:      assistant.ToolRead,
			Approval:    tools.ApprovalNever,
			Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
				result, err := exec(ctx, args)
				if err != nil {
					return "", err
				}
				raw, err := json.Marshal(result)
				if err != nil {
					return "", err
				}
				return string(raw), nil
			},
		}
	}
	return []tools.Tool{
		read(ToolPlanProjectChanges,
			"Create a deterministic read-only plan for project changes from project memory, repository status, and the current workspace file list.",
			filesSchema,
			func(ctx context.Context, args json.RawMessage) (any, error) {
				c, err := o.context(ctx, args, false)
				if err != nil {
					return nil, err
				}
				return formatPlan(c)
			}),
		read(ToolCheckProjectReadiness,
			"Check deterministic App Studio handoff readiness from memory, repository status, and workspace context before verification or commit. This does not grant or block authorized coding-workspace edits or compiler/test execution.",
			filesSchema,
			func(ctx context.Context, args json.RawMessage) (any, error) {
				c, err := o.context(ctx, args, true)
				if err != nil {
					return nil, err
				}
				return formatReadiness(c), nil
			}),
		read(ToolPrepareProjectDeployment,
			"Prepare deterministic App Studio deployment handoff context from project memory, repository status, workspace files, build checks, and runtime handoff constraints.",
			filesSchema,
			func(ctx context.Context, args json.RawMessage) (any, error) {
				c, err := o.context(ctx, args, true)
				if err != nil {
					return nil, err
				}
				return formatDeployment(c), nil
			}),
		read(ToolInspectDevelopmentTemplate,
			"Inspect every selectable hosted development/preview infrastructure template available to this project in one read. These templates provide the shared project runtime used by the hosted preview and default exec_command. Use this before choosing a hosted preview template; it does not bind or change one. An explicitly enabled private coding sandbox remains a separate opt-in mode.",
			`{"type":"object","properties":{}}`,
			func(ctx context.Context, _ json.RawMessage) (any, error) {
				return o.inspectTemplates(ctx)
			}),
		read(ToolGetRuntimeStatus,
			"Return the live development runtime status for this project: whether the environment is provisioning, the preview edge is reachable, the status source is unavailable, or nothing is deployed.",
			`{"type":"object","properties":{}}`,
			func(ctx context.Context, _ json.RawMessage) (any, error) {
				in, err := o.runtime(ctx)
				if err != nil {
					return nil, err
				}
				return formatRuntimeStatus(in), nil
			}),
		read(ToolGetPreviewURL,
			"Return the live development preview URL for this project when its public edge is reachable, or the reason it is not available yet.",
			`{"type":"object","properties":{}}`,
			func(ctx context.Context, _ json.RawMessage) (any, error) {
				in, err := o.runtime(ctx)
				if err != nil {
					return nil, err
				}
				return formatPreviewURL(in), nil
			}),
	}
}

// filesArgs is the argument of the planning tools.
type filesArgs struct {
	IncludeFiles *bool `json:"includeFiles,omitempty"`
	MaxFiles     int   `json:"maxFiles,omitempty"`
}

// projectContext is what the planning tools format.
type projectContext struct {
	Project        *appsv1alpha1.Project
	Repository     *Repository
	WorkspaceFiles []string
}

// context reads the project, its repository and, when asked (or by default
// for the readiness checks), a bounded list of its files.
func (o Options) context(ctx context.Context, raw json.RawMessage, defaultIncludeFiles bool) (projectContext, error) {
	var args filesArgs
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return projectContext{}, fmt.Errorf("arguments: %w", err)
		}
	}
	include := defaultIncludeFiles
	if args.IncludeFiles != nil {
		include = *args.IncludeFiles
	}
	project, err := o.Project(ctx)
	if err != nil {
		return projectContext{}, err
	}
	if project == nil {
		return projectContext{}, errors.New("project is required")
	}
	out := projectContext{Project: project}
	if o.Repository != nil {
		if out.Repository, err = o.Repository(ctx); err != nil {
			return projectContext{}, err
		}
	}
	if !include || o.Files == nil {
		return out, nil
	}
	limit := fileLimit(args.MaxFiles)
	paths, truncated, err := o.Files(ctx, limit)
	if err != nil {
		return projectContext{}, err
	}
	for _, p := range paths {
		if strings.TrimSpace(p) != "" {
			out.WorkspaceFiles = append(out.WorkspaceFiles, p)
		}
	}
	if truncated {
		out.WorkspaceFiles = append(out.WorkspaceFiles, fmt.Sprintf("+more (limit %d)", limit))
	}
	return out, nil
}

func fileLimit(limit int) int {
	switch {
	case limit <= 0:
		return 20
	case limit > 50:
		return 50
	}
	return limit
}

func displayName(p *appsv1alpha1.Project) string {
	if name := strings.TrimSpace(p.Spec.DisplayName); name != "" {
		return name
	}
	return p.Name
}

// Plan is plan_project_changes' result.
type Plan struct {
	Summary      string      `json:"summary"`
	Goals        []string    `json:"goals,omitempty"`
	Requirements []string    `json:"requirements,omitempty"`
	Constraints  []string    `json:"constraints,omitempty"`
	Repository   *Repository `json:"repository,omitempty"`
	Files        []string    `json:"files,omitempty"`
	Steps        []string    `json:"steps"`
}

// Readiness is check_project_readiness' result.
type Readiness struct {
	Status            string      `json:"status"`
	Summary           string      `json:"summary"`
	RecommendedChecks []string    `json:"recommendedChecks,omitempty"`
	Repository        *Repository `json:"repository,omitempty"`
	Files             []string    `json:"files,omitempty"`
}

// Deployment is prepare_project_deployment's result.
type Deployment struct {
	Status            string              `json:"status"`
	Summary           string              `json:"summary"`
	Artifact          *DeploymentArtifact `json:"artifact,omitempty"`
	Runtime           *DeploymentRuntime  `json:"runtime,omitempty"`
	RecommendedChecks []string            `json:"recommendedChecks,omitempty"`
	Repository        *Repository         `json:"repository,omitempty"`
	Files             []string            `json:"files,omitempty"`
	Blockers          []string            `json:"blockers,omitempty"`
	NextSteps         []string            `json:"nextSteps,omitempty"`
}

// DeploymentArtifact is what a deployment needs built.
type DeploymentArtifact struct {
	Status string `json:"status"`
	Type   string `json:"type"`
	Source string `json:"source"`
}

// DeploymentRuntime is a runtime's state.
type DeploymentRuntime struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	URL     string `json:"url,omitempty"`
}

func copyRepository(r *Repository) *Repository {
	if r == nil {
		return nil
	}
	c := *r
	return &c
}

func formatPlan(in projectContext) (*Plan, error) {
	p := in.Project
	plan := Plan{
		Summary:      fmt.Sprintf("Plan project changes for %s.", displayName(p)),
		Goals:        append([]string(nil), p.Spec.Memory.Goals...),
		Requirements: append([]string(nil), p.Spec.Memory.Requirements...),
		Constraints:  append([]string(nil), p.Spec.Memory.Constraints...),
		Files:        append([]string(nil), in.WorkspaceFiles...),
		Steps:        planSteps(p.Spec.Memory, in.WorkspaceFiles),
		Repository:   copyRepository(in.Repository),
	}
	raw, err := marshalPlan(plan)
	if err != nil {
		return nil, err
	}
	var bounded Plan
	if err := json.Unmarshal(raw, &bounded); err != nil {
		return nil, err
	}
	return &bounded, nil
}

func planSteps(memory appsv1alpha1.ProjectMemory, files []string) []string {
	var steps []string
	if len(memory.Requirements) > 0 {
		steps = append(steps, "Review the project requirements and identify the smallest file changes needed.")
	} else {
		steps = append(steps, "Clarify the project requirements before mutating workspace files.")
	}
	if len(files) > 0 {
		steps = append(steps, "Inspect the listed workspace files before writing or editing source.")
	} else {
		steps = append(steps, "List the workspace files before editing an existing project.")
	}
	return steps
}

// marshalPlan encodes a plan within maxResultBytes, shedding detail in steps
// rather than cutting the JSON.
func marshalPlan(plan Plan) ([]byte, error) {
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) <= maxResultBytes {
		return raw, err
	}
	bounded := plan
	bounded.Summary = trim(bounded.Summary, 240)
	bounded.Goals = boundedStrings(bounded.Goals, 5, 160)
	bounded.Requirements = boundedStrings(bounded.Requirements, 5, 160)
	bounded.Constraints = boundedStrings(bounded.Constraints, 5, 160)
	bounded.Repository = boundedRepository(bounded.Repository)
	bounded.Files = nil
	steps := append(append([]string(nil), bounded.Steps...), "Review detailed workspace file lists separately; the planning result was bounded for assistant context.")
	bounded.Steps = boundedStrings(steps, 5, 180)
	raw, err = json.Marshal(bounded)
	if err != nil || len(raw) <= maxResultBytes {
		return raw, err
	}
	minimal := Plan{
		Summary:    trim(plan.Summary, 160),
		Repository: boundedRepository(plan.Repository),
		Steps:      []string{"Review detailed project context separately; workflow result was bounded for assistant context."},
	}
	raw, err = json.Marshal(minimal)
	if err != nil || len(raw) <= maxResultBytes {
		return raw, err
	}
	minimal.Summary = "Project planning context was bounded for assistant context."
	minimal.Repository = nil
	return json.Marshal(minimal)
}

func boundedRepository(repo *Repository) *Repository {
	if repo == nil {
		return nil
	}
	return &Repository{Ref: trim(repo.Ref, 80), Name: trim(repo.Name, 80), Status: trim(repo.Status, 80)}
}

func boundedStrings(values []string, maxValues, maxChars int) []string {
	if len(values) == 0 || maxValues <= 0 {
		return nil
	}
	limit := min(len(values), maxValues)
	out := make([]string, 0, limit+1)
	for _, value := range values[:limit] {
		if trimmed := trim(value, maxChars); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(values) > limit {
		out = append(out, fmt.Sprintf("+%d more", len(values)-limit))
	}
	return out
}

// trim cuts value to maxChars runes, marking the cut.
func trim(value string, maxChars int) string {
	value = strings.TrimSpace(value)
	if maxChars <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxChars {
		return value
	}
	if maxChars <= 3 {
		return string(runes[:maxChars])
	}
	return strings.TrimSpace(string(runes[:maxChars-3])) + "..."
}

func formatReadiness(in projectContext) *Readiness {
	p := in.Project
	name := displayName(p)
	status := "ready_to_verify"
	switch {
	case len(p.Spec.Memory.Requirements) == 0:
		status = "needs_requirements"
	case in.Repository == nil || in.Repository.Status != RepositoryReady:
		status = "needs_repository"
	case len(in.WorkspaceFiles) == 0:
		status = "needs_workspace_context"
	}
	result := &Readiness{
		Status:            status,
		RecommendedChecks: recommendedChecks(in.WorkspaceFiles),
		Files:             append([]string(nil), in.WorkspaceFiles...),
		Repository:        copyRepository(in.Repository),
	}
	switch status {
	case "ready_to_verify":
		result.Summary = fmt.Sprintf("Project %s has the context needed for runtime verification.", name)
	case "needs_requirements":
		result.Summary = fmt.Sprintf("Project %s needs requirements before runtime verification.", name)
	case "needs_repository":
		if in.Repository != nil && in.Repository.Status == RepositoryProvisioning {
			result.Summary = fmt.Sprintf("Project %s is waiting for its Git repository to become ready for commit and CI handoff; authorized App Studio workspace authoring remains available, and runtime commands use the shared development component when configured.", name)
		} else {
			result.Summary = fmt.Sprintf("Project %s needs a ready Git repository before Git handoff can finish; this does not block authorized App Studio workspace authoring.", name)
		}
	case "needs_workspace_context":
		result.Summary = fmt.Sprintf("Project %s needs workspace files before runtime verification.", name)
	}
	return result
}

func formatDeployment(in projectContext) *Deployment {
	p := in.Project
	name := displayName(p)
	result := &Deployment{
		Artifact: &DeploymentArtifact{Status: "required", Type: "oci-image", Source: "app-studio-build"},
		Runtime: &DeploymentRuntime{
			Status:  "not_configured",
			Message: "Runtime deployment is not configured; App Studio can prepare source and build handoff context only.",
		},
		RecommendedChecks: recommendedChecks(in.WorkspaceFiles),
		Files:             append([]string(nil), in.WorkspaceFiles...),
		Repository:        copyRepository(in.Repository),
	}
	if len(p.Spec.Memory.Requirements) == 0 {
		result.Blockers = append(result.Blockers, "Project requirements are missing.")
	}
	if in.Repository == nil || in.Repository.Status != RepositoryReady {
		result.Blockers = append(result.Blockers, "Managed repository is not ready.")
	}
	if len(in.WorkspaceFiles) == 0 {
		result.Blockers = append(result.Blockers, "Workspace file context is missing.")
	}
	if len(result.Blockers) > 0 {
		result.Status = "blocked"
		result.Summary = fmt.Sprintf("Project %s is blocked for deployment preparation.", name)
		result.NextSteps = []string{"Resolve deployment preparation blockers before build or runtime handoff."}
		return result
	}
	result.Status = "ready_for_build"
	result.Summary = fmt.Sprintf("Project %s is ready for App Studio build preparation; runtime deployment is not configured yet.", name)
	result.NextSteps = []string{
		"Build an OCI image for the current workspace before runtime deployment.",
		"Run recommended checks before publishing the build artifact.",
		"Create a runtime deployment only after a tenant-isolated runtime target is available.",
	}
	return result
}

func recommendedChecks(files []string) []string {
	for _, file := range files {
		if strings.EqualFold(strings.TrimSpace(file), "package.json") {
			return []string{"build", "test"}
		}
	}
	if len(files) == 0 {
		return nil
	}
	return []string{"build"}
}
