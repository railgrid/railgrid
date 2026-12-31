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

// The lifecycle checkpoints: the four gates a project passes on its way to a
// running production deployment. They are computed when asked for, from the
// objects of the add-ons the project runs on, and kept nowhere; the console
// shows them as chips in the project header, and the assistant reads them to
// know what to do next.

import (
	"context"
	"net/http"
	"path"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/release"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The checkpoints, by key.
const (
	checkpointTemplate   = "template"
	checkpointGit        = "git"
	checkpointCI         = "ci"
	checkpointProduction = "production"
)

// The states of a checkpoint.
const (
	// checkpointDone is satisfied.
	checkpointDone = "done"
	// checkpointPending is not satisfied yet: in progress, or waiting for an
	// action.
	checkpointPending = "pending"
	// checkpointBlocked cannot progress until an earlier checkpoint, or
	// something outside the project, is met.
	checkpointBlocked = "blocked"
	// checkpointError failed and needs attention.
	checkpointError = "error"
)

// How a checkpoint is advanced.
const (
	// fixAuto is advanced by the assistant, calling the remediation's tool.
	fixAuto = "auto"
	// fixManual is advanced by a person.
	fixManual = "manual"
)

// The assistant tools a remediation names.
const (
	toolSelectTemplate     = "select_project_template"
	toolCommitProjectFiles = "commit_project_files"
	toolCheckProjectBuild  = "check_project_build"
)

// checkpointRemediation says how a checkpoint is advanced: the assistant tool
// that does it, or what a person has to do.
type checkpointRemediation struct {
	Kind      string `json:"kind"`
	Tool      string `json:"tool,omitempty"`
	ActionURL string `json:"actionUrl,omitempty"`
	Message   string `json:"message,omitempty"`
}

type checkpoint struct {
	Key         string                 `json:"key"`
	Label       string                 `json:"label"`
	State       string                 `json:"state"`
	Reason      string                 `json:"reason,omitempty"`
	Remediation *checkpointRemediation `json:"remediation,omitempty"`
}

type checkpointsView struct {
	Items []checkpoint `json:"items"`
}

// checkpoints is GET projects/{project}/checkpoints.
func (s *Server) checkpoints(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, s.projectCheckpoints(r.Context(), call, p))
}

// projectCheckpoints reads the four checkpoints off what the project's view,
// its promotion and its working copy read, so the chips, the promotion form
// and the assistant never disagree.
func (s *Server) projectCheckpoints(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) checkpointsView {
	c := call.Workspace.Client
	templateName := ""
	if p.Spec.Template != nil {
		templateName = strings.TrimSpace(p.Spec.Template.Name)
	}
	repo := projectRepositoryWithHistory(ctx, c, call.Cluster, s.opts.History, p)

	template := templateCheckpoint(templateName)
	git := gitCheckpoint(repo)
	ci := sourceCheckpoint(repo, git.State)
	if ci.State == checkpointDone && templateName != "" {
		ci = s.buildWorkflowCheckpoint(ctx, call, p, templateName, ci)
	}
	// The build check gates promotion; a project without a Template has
	// nothing to build.
	build, err := release.CheckBuild(ctx, c, p)
	if err != nil {
		build = release.BuildCheck{Status: "unavailable", Note: err.Error()}
	}
	production := productionCheckpoint(ctx, c, p, templateName, build)
	return checkpointsView{Items: []checkpoint{template, git, ci, production}}
}

func templateCheckpoint(templateName string) checkpoint {
	cp := checkpoint{Key: checkpointTemplate, Label: "Template"}
	if templateName != "" {
		cp.State = checkpointDone
		cp.Reason = "Bound to template " + templateName + "."
		return cp
	}
	cp.State = checkpointPending
	cp.Reason = "No template selected yet."
	cp.Remediation = &checkpointRemediation{Kind: fixAuto, Tool: toolSelectTemplate, Message: "Select a development template for this project."}
	return cp
}

func gitCheckpoint(repo *repositoryView) checkpoint {
	cp := checkpoint{Key: checkpointGit, Label: "Git"}
	if repo == nil || strings.TrimSpace(repo.Ref) == "" {
		cp.State = checkpointPending
		cp.Reason = "Git is optional for development. Connect a repository for external source persistence."
		cp.Remediation = &checkpointRemediation{Kind: fixManual, Message: "Open project settings to connect Git and save project files."}
		return cp
	}
	switch repo.Status {
	case repositoryReady:
		cp.State = checkpointDone
		cp.Reason = "Repository " + repositoryDisplayName(repo) + " is connected."
	case repositoryConnectionMissing:
		cp.State = checkpointBlocked
		cp.Reason = firstNonEmpty(repo.Message, "The repository has no Code connection.")
		cp.Remediation = &checkpointRemediation{Kind: fixManual, Message: "Connect a Git provider (grant access) to establish the repository."}
	case repositoryFailed:
		cp.State = checkpointError
		cp.Reason = firstNonEmpty(repo.Message, "The repository failed to reconcile.")
		cp.Remediation = &checkpointRemediation{Kind: fixManual, Message: "Resolve the repository error, then retry."}
	default:
		// Provisioning, Unavailable, RepositoryMissing.
		cp.State = checkpointPending
		cp.Reason = firstNonEmpty(repo.Message, "Repository is provisioning.")
	}
	return cp
}

// sourceCheckpoint keeps the key "ci" but says only whether source has
// landed: a commit does not prove CI is configured, and the add-on never
// writes or repairs a repository's CI.
func sourceCheckpoint(repo *repositoryView, gitState string) checkpoint {
	cp := checkpoint{Key: checkpointCI, Label: "Source"}
	if gitState != checkpointDone {
		cp.State = checkpointBlocked
		cp.Reason = "Connect a repository before committing project source."
		return cp
	}
	if repo != nil && repo.CommitsError != "" {
		cp.State = checkpointError
		cp.Reason = "Could not read repository commit history."
		return cp
	}
	if repo != nil {
		for _, commit := range repo.Commits {
			if commit.Phase == "Succeeded" {
				cp.State = checkpointDone
				cp.Reason = "Repository source is committed."
				return cp
			}
		}
	}
	cp.State = checkpointPending
	cp.Reason = "No source commit has landed yet."
	cp.Remediation = &checkpointRemediation{
		Kind: fixAuto, Tool: toolCommitProjectFiles,
		Message: "Commit the project source, including any repository-owned workflow supplied by its template.",
	}
	return cp
}

// buildWorkflowCheckpoint blocks a committed source whose working copy has no
// copy of the Project's build workflow at the SourceWorkspace root (its
// configured workflowFile, default .github/workflows/build-<project>.yaml for
// subpath Projects, or the Template's BuildWorkflowPath for root Projects).
func (s *Server) buildWorkflowCheckpoint(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, templateName string, cp checkpoint) checkpoint {
	if s.opts.Files == nil {
		return cp
	}
	info, err := readTemplate(ctx, call.Workspace.Client, templateName)
	if err != nil {
		return cp
	}
	opts := subpathOptionsOf(p)
	if info.BuildWorkflowPath == "" && strings.TrimSpace(opts.WorkflowFile) == "" {
		return cp
	}
	want := opts.EffectiveWorkflowFile(info.BuildWorkflowPath)
	files, err := s.opts.Files.ListFiles(withLedger(ctx, call.Workspace.Client), scopeOf(ctx, call, p), workspace.ListOptions{})
	if err != nil || files.Truncated {
		return cp
	}
	for _, f := range files.Files {
		if path.Clean(strings.TrimPrefix(f.Path, "./")) == want {
			return cp
		}
	}
	hint := ""
	if info.ScaffoldRepo != "" {
		hint = " (" + info.ScaffoldRepo + ")"
	}
	cp.State = checkpointBlocked
	cp.Reason = "The repository has no " + want + ", the build workflow for project " + p.Name + "; nothing builds an image until it exists."
	cp.Remediation = &checkpointRemediation{
		Kind:    fixManual,
		Message: "Add the template's workflow: POST the project's scaffold verb (it seeds only the missing workflow into a non-empty workspace), or commit the file from the scaffold repository" + hint + ".",
	}
	return cp
}

func productionCheckpoint(ctx context.Context, c client.Reader, p *appsv1alpha1.Project, templateName string, build release.BuildCheck) checkpoint {
	cp := checkpoint{Key: checkpointProduction, Label: "Production"}
	if templateName == "" {
		cp.State = checkpointBlocked
		cp.Reason = "Select a template before promoting to production."
		return cp
	}
	prod, err := release.Production(ctx, c, p)
	if err == nil && prod != nil {
		if strings.EqualFold(prod.Phase, "Ready") {
			cp.State = checkpointDone
			cp.Reason = "Production is running."
			if url := strings.TrimSpace(prod.URL); url != "" {
				cp.Reason = "Production is running at " + url + "."
			}
			return cp
		}
		cp.State = checkpointPending
		cp.Reason = firstNonEmpty(prod.Phase, "Production is deploying.")
		return cp
	}
	// Never promoted. Promotion is a person's action, offered once the build
	// is green.
	if build.Status == "built" {
		cp.State = checkpointPending
		cp.Reason = "Build is green; ready to promote to production."
		cp.Remediation = &checkpointRemediation{Kind: fixManual, Message: "Click \"Promote to production\" to launch the production instance."}
		return cp
	}
	cp.State = checkpointBlocked
	cp.Reason = firstNonEmpty(build.Note, "The build must be green before promoting.")
	cp.Remediation = &checkpointRemediation{Kind: fixAuto, Tool: toolCheckProjectBuild, Message: "Get the build green (commit/rebuild), then promote."}
	return cp
}

func repositoryDisplayName(repo *repositoryView) string {
	return firstNonEmpty(strings.TrimSpace(repo.Name), strings.TrimSpace(repo.Ref))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
