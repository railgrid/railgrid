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

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/builtinskills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const serverInstructions = `Use these tools to build and manage Railgrid projects (apps.ai.railgrid.ai) in the user's workspace.
Workflow guidelines:
- Never ask the user for a workspace or cluster ID; tenant identity comes from your bearer token.
- If you do not already have system:build-app loaded via agent skills, call read_guide("build-app/SKILL.md") (and list_guides) before creating or modifying an app project.
- If the user's request is vague (for example, "I want to create an app" without saying what it does), ask what the app should do first. Only call create_project once you understand what to build and can choose a clean, descriptive kebab-case project slug (such as "todo-app" or "expense-hub") and display name.
- Call list_templates first and pass templateName explicitly on create_project: pick "simple-webapp" for client-side SPAs, landing pages, or single-container web apps; pick "application" for full-stack web apps with a backend API and managed PostgreSQL; use "addon*" templates ONLY when explicitly asked to build a Railgrid platform add-on (and consult build-addon/SKILL.md).
- For an existing or imported project that does not have a development template yet, inspect its files (list_files, read_file), check list_templates, and call select_project_template to bind the matching template before syncing or running the development sandbox.
- After creating or opening a project, inspect its files with list_files and read_file (starting with AGENTS.md and package.json), and implement the application directly inside the project using edit_file, write_file, and delete_file rather than pasting standalone HTML/code blocks into chat.
- Use sync_development, development_status, development_logs, restart_development, and exec_development to sync, build, test, and verify the live development sandbox.
- For monorepo Projects sharing a SourceWorkspace, list_files defaults to the Project's closure (pass scope="workspace" to browse the whole repository). Writes are allowed only to the Project's path, includePaths, and workflowFile; if a write fails with OwnedBySiblingProject, target the owning sibling Project named in the error.
- Consult list_guides and read_guide (such as build-app/SKILL.md, railgrid-auth/SKILL.md, build-addon/SKILL.md, or grill-me/SKILL.md) whenever building apps or integrating Railgrid platform capabilities.`

// NewHandler returns the stateless streamable-HTTP MCP handler for the apps
// add-on's mcp resource. Each request builds a server bound to the caller's
// kcp identity so kcp authorizes every CRUD and verb call as that caller.
func NewHandler(callers Callers) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv := mcp.NewServer(&mcp.Implementation{
			Name:    "railgrid-apps",
			Title:   "railgrid apps add-on",
			Version: "0.1.0",
		}, &mcp.ServerOptions{
			Instructions: serverInstructions,
		})
		register(srv, callers, r)
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true})
}

var (
	projectsGVR = appsv1alpha1.SchemeGroupVersion.WithResource("projects")
	studiosGVR  = appsv1alpha1.SchemeGroupVersion.WithResource("studios")
)

type projectSummary struct {
	Name               string `json:"name"`
	DisplayName        string `json:"displayName,omitempty"`
	Description        string `json:"description,omitempty"`
	Template           string `json:"template,omitempty"`
	Phase              string `json:"phase,omitempty"`
	RepositoryRef      string `json:"repositoryRef,omitempty"`
	Path               string `json:"path,omitempty"`
	SourceWorkspaceRef string `json:"sourceWorkspaceRef,omitempty"`
	DevelopmentURL     string `json:"developmentUrl,omitempty"`
	ProductionURL      string `json:"productionUrl,omitempty"`
}

type listProjectsOutput struct {
	Projects []projectSummary `json:"projects"`
}

type projectInput struct {
	Project string `json:"project" jsonschema:"the project's name (slug)"`
}

type listFilesInput struct {
	Project string `json:"project" jsonschema:"the project's name (slug)"`
	Prefix  string `json:"prefix,omitempty" jsonschema:"optional path prefix filter, e.g. src/"`
	Scope   string `json:"scope,omitempty" jsonschema:"optional listing scope: omit for the project closure (path + includePaths + workflowFile), or pass 'workspace' to list the full shared SourceWorkspace"`
}

type readFileInput struct {
	Project string `json:"project" jsonschema:"the project's name (slug)"`
	Path    string `json:"path" jsonschema:"project-relative file path"`
}

type developmentLogsInput struct {
	Project   string `json:"project" jsonschema:"the project's name (slug)"`
	Component string `json:"component,omitempty" jsonschema:"optional development component name"`
	TailLines int    `json:"tailLines,omitempty" jsonschema:"optional maximum number of trailing lines to return (default 200)"`
}

type developmentLogsOutput struct {
	Project string `json:"project"`
	Logs    string `json:"logs"`
}

type guideSummary struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type listGuidesOutput struct {
	Guides []guideSummary `json:"guides"`
}

type readGuideInput struct {
	Path string `json:"path" jsonschema:"guide file path from list_guides, e.g. railgrid-auth/SKILL.md"`
}

type readGuideOutput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type createProjectDevelopmentInput struct {
	InstallCommand string   `json:"installCommand,omitempty" jsonschema:"optional install command override layered on top of template defaults"`
	StartCommand   string   `json:"startCommand,omitempty" jsonschema:"optional start command override layered on top of template defaults"`
	WatchPaths     []string `json:"watchPaths,omitempty" jsonschema:"optional repo-relative watch paths or globs triggering dev reloads"`
}

type createProjectInput struct {
	Name                  string                         `json:"name" jsonschema:"clean kebab-case project slug (e.g. todo-app, expense-hub)"`
	DisplayName           string                         `json:"displayName" jsonschema:"human-readable title for the project"`
	Description           string                         `json:"description,omitempty" jsonschema:"short description of what the app does"`
	TemplateName          string                         `json:"templateName,omitempty" jsonschema:"template name from list_templates: pass 'simple-webapp' (SPA / single-container web app) or 'application' (full-stack web + api + Postgres) for web apps, or 'addon*' only for Railgrid add-ons; if omitted, defaults to a web app preview template"`
	Prompt                string                         `json:"prompt,omitempty" jsonschema:"initial application goal or specification"`
	RepositoryMode        string                         `json:"repositoryMode,omitempty" jsonschema:"auto (default), create, or none"`
	ExistingRepositoryRef string                         `json:"existingRepositoryRef,omitempty" jsonschema:"optional existing code Repository CR name to import or share (supports N:1 monorepo Projects on non-overlapping paths)"`
	Branch                string                         `json:"branch,omitempty" jsonschema:"optional repository branch (defaults to repository defaultBranch)"`
	Path                  string                         `json:"path,omitempty" jsonschema:"optional repo-relative project root directory (default '.', e.g. 'apps/web' for a monorepo Project)"`
	IncludePaths          []string                       `json:"includePaths,omitempty" jsonschema:"optional shared repo-relative paths or globs included in this project's closure (e.g. ['pnpm-lock.yaml','packages/ui/**'])"`
	WorkflowFile          string                         `json:"workflowFile,omitempty" jsonschema:"optional repo-relative GitHub Actions workflow path (default '.github/workflows/build.yaml' for '.' or '.github/workflows/build-<project>.yaml' for subpaths)"`
	PackagePrefix         string                         `json:"packagePrefix,omitempty" jsonschema:"optional GHCR package prefix disambiguating container packages for monorepo projects"`
	PublishMode           string                         `json:"publishMode,omitempty" jsonschema:"optional SourceWorkspace publish mode: 'direct' (default) or 'pullRequest'"`
	BaseBranch            string                         `json:"baseBranch,omitempty" jsonschema:"optional base branch when publishMode is 'pullRequest'"`
	Development           *createProjectDevelopmentInput `json:"development,omitempty" jsonschema:"optional development command overrides (installCommand, startCommand, watchPaths)"`
}

type selectProjectTemplateInput struct {
	Project  string `json:"project" jsonschema:"the project's name (slug)"`
	Template string `json:"template" jsonschema:"development template name from list_templates (e.g. 'simple-webapp' or 'application')"`
}

type writeFileInput struct {
	Project         string `json:"project" jsonschema:"the project's name (slug)"`
	Path            string `json:"path" jsonschema:"project-relative file path"`
	Content         string `json:"content" jsonschema:"complete UTF-8 text content of the file"`
	ExpectedVersion string `json:"expectedVersion,omitempty" jsonschema:"optional file version from read_file when replacing an existing file"`
}

type writeFileOutput struct {
	Project string `json:"project"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Size    int64  `json:"size"`
	Created bool   `json:"created,omitempty"`
}

type editFileInput struct {
	Project    string `json:"project" jsonschema:"the project's name (slug)"`
	Path       string `json:"path" jsonschema:"project-relative file path"`
	OldString  string `json:"oldString" jsonschema:"exact text to find and replace"`
	NewString  string `json:"newString" jsonschema:"replacement text"`
	ReplaceAll bool   `json:"replaceAll,omitempty" jsonschema:"replace every occurrence instead of requiring a unique match"`
}

type editFileOutput struct {
	Project      string `json:"project"`
	Path         string `json:"path"`
	Version      string `json:"version"`
	Size         int64  `json:"size"`
	Replacements int    `json:"replacements"`
}

type deleteFileInput struct {
	Project         string `json:"project" jsonschema:"the project's name (slug)"`
	Path            string `json:"path" jsonschema:"project-relative file path"`
	ExpectedVersion string `json:"expectedVersion,omitempty" jsonschema:"optional file version from read_file"`
}

type execDevelopmentInput struct {
	Project        string   `json:"project" jsonschema:"the project's name (slug)"`
	Component      string   `json:"component,omitempty" jsonschema:"optional development component name (may be omitted when the project template has only one)"`
	Argv           []string `json:"argv" jsonschema:"command and arguments executed directly with no shell (use [\"sh\",\"-c\",\"...\"] for pipes, redirects, globbing, or $VAR expansion)"`
	Workdir        string   `json:"workdir,omitempty" jsonschema:"working directory relative to the component root"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty" jsonschema:"command timeout in seconds (bounded by the template)"`
	IdempotencyKey string   `json:"idempotencyKey,omitempty" jsonschema:"optional key; pass the returned requestID to keep waiting on a still-running command instead of starting a second run"`
}

type promoteProjectInput struct {
	Project     string         `json:"project" jsonschema:"the project's name (slug)"`
	Values      map[string]any `json:"values,omitempty" jsonschema:"optional production template inputs"`
	CommitSHA   *string        `json:"commitSHA,omitempty"`
	ReleaseID   *string        `json:"releaseID,omitempty"`
	Note        string         `json:"note,omitempty"`
	AckRollback bool           `json:"acknowledgeRollback,omitempty"`
}

func register(srv *mcp.Server, callers Callers, r *http.Request) {
	var cluster string
	if req, ok := virtualworkspace.RequestFrom(r.Context()); ok {
		cluster = req.Cluster
	}
	caller, _ := virtualworkspace.CallerFrom(r.Context())
	// turn is the chat turn an agent's session names (?turn=), passed on to
	// create-project, which checks it before it asks for anything on that
	// turn's person's behalf (projects OnBehalf).
	turn := strings.TrimSpace(r.URL.Query().Get("turn"))
	config := func() (*rest.Config, error) {
		if callers == nil {
			return nil, errors.New("the add-on cannot act as the caller")
		}
		return callers.Config(cluster, caller)
	}

	yes := true
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_projects",
		Title:       "List projects",
		Description: "List Railgrid projects in the workspace, including their template, phase, and preview/production URLs.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listProjectsOutput, error) {
		cfg, err := config()
		if err != nil {
			return nil, listProjectsOutput{}, err
		}
		dyn, err := dynamic.NewForConfig(cfg)
		if err != nil {
			return nil, listProjectsOutput{}, err
		}
		l, err := dyn.Resource(projectsGVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, listProjectsOutput{}, fmt.Errorf("listing projects: %w", err)
		}
		out := make([]projectSummary, 0, len(l.Items))
		for _, item := range l.Items {
			out = append(out, summarizeProject(item))
		}
		return &mcp.CallToolResult{Meta: sources(projectsGVR, l.Items)}, listProjectsOutput{Projects: out}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_project",
		Title:       "Get project",
		Description: "Read detailed status, environment URLs, template, and setup state for one project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "view", nil, nil, nil, &out); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: projectSource(ctx, cfg, project)}, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_templates",
		Title:       "List development templates",
		Description: "List available project development templates in the workspace so you can pick one when creating a project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		if err := ensureStudio(ctx, cfg, client); err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "studios", appsv1alpha1.StudioName, "development-template-list", nil, nil, nil, &out); err != nil {
			return nil, nil, err
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_files",
		Title:       "List project files",
		Description: "List source files in a project's working copy.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listFilesInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var raw struct {
			Files []struct {
				Path         string `json:"path"`
				Size         int64  `json:"size,omitempty"`
				Ownership    string `json:"ownership,omitempty"`
				OwnerProject string `json:"ownerProject,omitempty"`
			} `json:"files"`
			Truncated bool `json:"truncated,omitempty"`
			Limit     int  `json:"limit,omitempty"`
		}
		var q url.Values
		if scope := strings.TrimSpace(in.Scope); scope != "" {
			q = url.Values{"scope": {scope}}
		}
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "file-list", q, nil, nil, &raw); err != nil {
			return nil, nil, err
		}
		prefix := strings.TrimPrefix(strings.TrimSpace(in.Prefix), "./")
		filtered := make([]map[string]any, 0, len(raw.Files))
		for _, f := range raw.Files {
			if prefix != "" && !strings.HasPrefix(f.Path, prefix) {
				continue
			}
			entry := map[string]any{"path": f.Path, "size": f.Size}
			if f.Ownership != "" {
				entry["ownership"] = f.Ownership
			}
			if f.OwnerProject != "" {
				entry["ownerProject"] = f.OwnerProject
			}
			filtered = append(filtered, entry)
		}
		return nil, map[string]any{
			"project":   project,
			"files":     filtered,
			"truncated": raw.Truncated,
			"limit":     raw.Limit,
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read_file",
		Title:       "Read project file",
		Description: "Read a file from a project's working copy, returning its content and opaque version.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in readFileInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		filePath := strings.TrimSpace(in.Path)
		if project == "" || filePath == "" {
			return nil, nil, errors.New("project and path are required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{"path": {filePath}}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "files-content", q, nil, nil, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "development_status",
		Title:       "Get development status",
		Description: "Read the development sandbox status and components for a project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "development-status", nil, nil, nil, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "development_logs",
		Title:       "Read development logs",
		Description: "Read recent logs from a component of a project's development sandbox.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in developmentLogsInput) (*mcp.CallToolResult, developmentLogsOutput, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, developmentLogsOutput{}, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, developmentLogsOutput{}, err
		}
		q := url.Values{}
		if c := strings.TrimSpace(in.Component); c != "" {
			q.Set("component", c)
		}
		logs, err := callVerbText(ctx, cfg, client, http.MethodGet, "projects", project, "development-logs", q)
		if err != nil {
			return nil, developmentLogsOutput{}, err
		}
		tail := in.TailLines
		if tail <= 0 {
			tail = 200
		}
		lines := strings.Split(strings.TrimRight(logs, "\n"), "\n")
		if len(lines) > tail {
			lines = lines[len(lines)-tail:]
		}
		return nil, developmentLogsOutput{Project: project, Logs: strings.Join(lines, "\n")}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_checkpoints",
		Title:       "List project checkpoints",
		Description: "List git commit / lifecycle checkpoints for a project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "checkpoint-list", nil, nil, nil, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_guides",
		Title:       "List project guides",
		Description: "List built-in project guides and skill documents (such as railgrid-auth and grill-me).",
		Annotations: readOnly,
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listGuidesOutput, error) {
		guides, err := listBuiltinGuides()
		if err != nil {
			return nil, listGuidesOutput{}, err
		}
		return nil, listGuidesOutput{Guides: guides}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read_guide",
		Title:       "Read project guide",
		Description: "Read one of the built-in project guides named by list_guides.",
		Annotations: readOnly,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in readGuideInput) (*mcp.CallToolResult, readGuideOutput, error) {
		cleaned := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(in.Path)), "/")
		if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
			return nil, readGuideOutput{}, errors.New("invalid guide path")
		}
		data, err := fs.ReadFile(builtinskills.FS, cleaned)
		if err != nil {
			return nil, readGuideOutput{}, fmt.Errorf("reading guide %q: %w", cleaned, err)
		}
		return nil, readGuideOutput{Path: cleaned, Content: string(data)}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "create_project",
		Title:       "Create project",
		Description: "Create a new project from list_templates (use templateName='simple-webapp' or 'application' for web apps, or 'addon*' only for Railgrid add-ons) and initialize its working copy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in createProjectInput) (*mcp.CallToolResult, map[string]any, error) {
		name := strings.TrimSpace(in.Name)
		displayName := strings.TrimSpace(in.DisplayName)
		if name == "" {
			return nil, nil, errors.New("name is required")
		}
		if displayName == "" {
			displayName = name
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		if err := ensureStudio(ctx, cfg, client); err != nil {
			return nil, nil, err
		}
		templateName := strings.TrimSpace(in.TemplateName)
		existingRef := strings.TrimSpace(in.ExistingRepositoryRef)
		if templateName == "" && existingRef == "" {
			picked, err := pickDefaultTemplate(ctx, cfg, client)
			if err != nil {
				return nil, nil, err
			}
			templateName = picked
		}
		repoMode := strings.TrimSpace(in.RepositoryMode)
		if repoMode == "" {
			repoMode = "auto"
		}
		payload := map[string]any{
			"name":           name,
			"displayName":    displayName,
			"repositoryMode": repoMode,
		}
		if templateName != "" {
			payload["templateName"] = templateName
		}
		if d := strings.TrimSpace(in.Description); d != "" {
			payload["description"] = d
		}
		if p := strings.TrimSpace(in.Prompt); p != "" {
			payload["prompt"] = p
		}
		if ref := strings.TrimSpace(in.ExistingRepositoryRef); ref != "" {
			payload["existingRepositoryRef"] = ref
		}
		if branch := strings.TrimSpace(in.Branch); branch != "" {
			payload["branch"] = branch
		}
		if p := strings.TrimSpace(in.Path); p != "" {
			payload["path"] = p
		}
		if len(in.IncludePaths) > 0 {
			payload["includePaths"] = in.IncludePaths
		}
		if wf := strings.TrimSpace(in.WorkflowFile); wf != "" {
			payload["workflowFile"] = wf
		}
		if pp := strings.TrimSpace(in.PackagePrefix); pp != "" {
			payload["packagePrefix"] = pp
		}
		if pm := strings.TrimSpace(in.PublishMode); pm != "" {
			payload["publishMode"] = pm
		}
		if bb := strings.TrimSpace(in.BaseBranch); bb != "" {
			payload["baseBranch"] = bb
		}
		if in.Development != nil {
			dev := map[string]any{}
			if ic := strings.TrimSpace(in.Development.InstallCommand); ic != "" {
				dev["installCommand"] = ic
			}
			if sc := strings.TrimSpace(in.Development.StartCommand); sc != "" {
				dev["startCommand"] = sc
			}
			if len(in.Development.WatchPaths) > 0 {
				dev["watchPaths"] = in.Development.WatchPaths
			}
			if len(dev) > 0 {
				payload["development"] = dev
			}
		}
		var query url.Values
		if turn != "" {
			query = url.Values{"turn": {turn}}
		}
		var view map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "studios", appsv1alpha1.StudioName, "create-project", query, nil, payload, &view); err != nil {
			return nil, nil, err
		}
		if _, ok := view["name"]; !ok {
			view["name"] = name
		}
		return &mcp.CallToolResult{Meta: projectSource(ctx, cfg, name)}, map[string]any{
			"name":        view["name"],
			"displayName": displayName,
			"template":    templateName,
			"status":      view["phase"],
			"project":     view,
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "select_project_template",
		Title:       "Select project template",
		Description: "Bind or change a project's development template from list_templates (e.g. 'simple-webapp' or 'application') so its development sandbox and preview can start. Preserves existing project source files.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in selectProjectTemplateInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		template := strings.TrimSpace(in.Template)
		if project == "" || template == "" {
			return nil, nil, errors.New("project and template are required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out struct {
			Template   string            `json:"template"`
			Components map[string]string `json:"components"`
		}
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "projects", project, "set-template", nil, nil, map[string]any{"template": template}, &out); err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: projectSource(ctx, cfg, project)}, map[string]any{
			"project":    project,
			"template":   firstNonEmpty(out.Template, template),
			"components": out.Components,
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "write_file",
		Title:       "Write project file",
		Description: "Create or overwrite a UTF-8 file in a project's working copy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in writeFileInput) (*mcp.CallToolResult, writeFileOutput, error) {
		project := strings.TrimSpace(in.Project)
		filePath := strings.TrimSpace(in.Path)
		if project == "" || filePath == "" {
			return nil, writeFileOutput{}, errors.New("project and path are required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, writeFileOutput{}, err
		}
		q := url.Values{"path": {filePath}}
		headers := http.Header{}
		version := strings.TrimSpace(in.ExpectedVersion)
		if version == "" {
			cur, found, err := readCurrentFile(ctx, cfg, client, project, filePath)
			if err != nil {
				return nil, writeFileOutput{}, err
			}
			if found {
				version = cur.Version
			}
		}
		if version == "" {
			headers.Set("If-None-Match", "*")
		} else {
			headers.Set("If-Match", `"`+strings.Trim(version, `"`)+`"`)
		}
		var res struct {
			Path    string `json:"path"`
			Size    int64  `json:"size"`
			Version string `json:"version"`
			Created bool   `json:"created,omitempty"`
		}
		body := map[string]any{"content": in.Content, "encoding": "utf-8"}
		if err := callVerbJSON(ctx, cfg, client, http.MethodPut, "projects", project, "files-content", q, headers, body, &res); err != nil {
			return nil, writeFileOutput{}, err
		}
		return nil, writeFileOutput{Project: project, Path: res.Path, Version: res.Version, Size: res.Size, Created: res.Created}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "edit_file",
		Title:       "Edit project file",
		Description: "Replace exact text inside an existing file in a project's working copy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in editFileInput) (*mcp.CallToolResult, editFileOutput, error) {
		project := strings.TrimSpace(in.Project)
		filePath := strings.TrimSpace(in.Path)
		if project == "" || filePath == "" {
			return nil, editFileOutput{}, errors.New("project and path are required")
		}
		if in.OldString == "" {
			return nil, editFileOutput{}, errors.New("oldString is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, editFileOutput{}, err
		}
		cur, found, err := readCurrentFile(ctx, cfg, client, project, filePath)
		if err != nil {
			return nil, editFileOutput{}, err
		}
		if !found {
			return nil, editFileOutput{}, fmt.Errorf("file %q not found in project %q", filePath, project)
		}
		if cur.Binary {
			return nil, editFileOutput{}, fmt.Errorf("file %q is binary and cannot be edited as text", filePath)
		}
		if cur.Truncated || cur.Version == "" {
			return nil, editFileOutput{}, fmt.Errorf("file %q could not be read completely with a version", filePath)
		}
		count := strings.Count(cur.Content, in.OldString)
		if count == 0 {
			return nil, editFileOutput{}, fmt.Errorf("oldString not found in %q", filePath)
		}
		if !in.ReplaceAll && count > 1 {
			return nil, editFileOutput{}, fmt.Errorf("oldString matched %d times in %q; pass replaceAll=true or provide more context", count, filePath)
		}
		updated := strings.ReplaceAll(cur.Content, in.OldString, in.NewString)
		replacements := count
		if !in.ReplaceAll {
			updated = strings.Replace(cur.Content, in.OldString, in.NewString, 1)
			replacements = 1
		}
		q := url.Values{"path": {filePath}}
		headers := http.Header{}
		headers.Set("If-Match", `"`+strings.Trim(cur.Version, `"`)+`"`)
		var res struct {
			Path    string `json:"path"`
			Size    int64  `json:"size"`
			Version string `json:"version"`
		}
		if err := callVerbJSON(ctx, cfg, client, http.MethodPut, "projects", project, "files-content", q, headers, map[string]any{"content": updated, "encoding": "utf-8"}, &res); err != nil {
			return nil, editFileOutput{}, err
		}
		return nil, editFileOutput{Project: project, Path: res.Path, Version: res.Version, Size: res.Size, Replacements: replacements}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delete_file",
		Title:       "Delete project file",
		Description: "Delete a file from a project's working copy.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in deleteFileInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		filePath := strings.TrimSpace(in.Path)
		if project == "" || filePath == "" {
			return nil, nil, errors.New("project and path are required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		version := strings.TrimSpace(in.ExpectedVersion)
		if version == "" {
			cur, found, err := readCurrentFile(ctx, cfg, client, project, filePath)
			if err != nil {
				return nil, nil, err
			}
			if !found {
				return nil, nil, fmt.Errorf("file %q not found in project %q", filePath, project)
			}
			version = cur.Version
		}
		q := url.Values{"path": {filePath}}
		headers := http.Header{}
		headers.Set("If-Match", `"`+strings.Trim(version, `"`)+`"`)
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodDelete, "projects", project, "files-content", q, headers, nil, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "sync_development",
		Title:       "Sync development sandbox",
		Description: "Push working-copy changes of a project into its running development sandbox.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "projects", project, "sync-development", nil, nil, map[string]any{}, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "restart_development",
		Title:       "Restart development sandbox",
		Description: "Restart the development sandbox of a project.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "projects", project, "restart-development", nil, nil, map[string]any{}, &out); err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"project": project, "components": out}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "exec_development",
		Title: "Run a command in development sandbox",
		Description: "Run one command (such as make generated, make portal, npm test, or go test) inside a project's development sandbox against the last synced source, returning state, exitCode, stdout, and stderr. " +
			"argv is executed directly with NO shell (pass [\"sh\",\"-c\",\"...\"] for pipes, redirects, globbing, or $VAR expansion). " +
			"If state is still \"running\", re-call exec_development with the same arguments and idempotencyKey set to the returned requestID to keep waiting.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, DestructiveHint: &yes, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in execDevelopmentInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		if len(in.Argv) == 0 || strings.TrimSpace(in.Argv[0]) == "" {
			return nil, nil, errors.New("argv is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		payload := map[string]any{"argv": in.Argv}
		if c := strings.TrimSpace(in.Component); c != "" {
			payload["component"] = c
		}
		if wd := strings.TrimSpace(in.Workdir); wd != "" {
			payload["workdir"] = wd
		}
		if in.TimeoutSeconds != 0 {
			payload["timeoutSeconds"] = in.TimeoutSeconds
		}
		var headers http.Header
		if key := strings.TrimSpace(in.IdempotencyKey); key != "" {
			payload["idempotencyKey"] = key
			headers = http.Header{"Idempotency-Key": []string{key}}
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "projects", project, "development-exec", nil, headers, payload, &out); err != nil {
			return nil, nil, err
		}
		if out == nil {
			out = map[string]any{}
		}
		out["project"] = project
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "promote_project",
		Title:       "Promote project to production",
		Description: "Promote a built project release to its production environment.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in promoteProjectInput) (*mcp.CallToolResult, map[string]any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, nil, errors.New("project is required")
		}
		cfg, client, err := callerClient(config)
		if err != nil {
			return nil, nil, err
		}
		payload := map[string]any{}
		if len(in.Values) > 0 {
			payload["values"] = in.Values
		}
		if in.CommitSHA != nil {
			payload["commitSHA"] = *in.CommitSHA
		}
		if in.ReleaseID != nil {
			payload["releaseID"] = *in.ReleaseID
		}
		if in.AckRollback {
			payload["acknowledgeRollback"] = true
		}
		var out map[string]any
		if err := callVerbJSON(ctx, cfg, client, http.MethodPost, "projects", project, "promote", nil, nil, payload, &out); err != nil {
			return nil, nil, err
		}
		if out != nil {
			out["project"] = project
		}
		return nil, out, nil
	})
}

func callerClient(config func() (*rest.Config, error)) (*rest.Config, *http.Client, error) {
	cfg, err := config()
	if err != nil {
		return nil, nil, err
	}
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, nil, err
	}
	return cfg, client, nil
}

func ensureStudio(ctx context.Context, cfg *rest.Config, client *http.Client) error {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	_, err = dyn.Resource(studiosGVR).Get(ctx, appsv1alpha1.StudioName, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("checking Studio: %w", err)
	}
	studio := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": appsv1alpha1.SchemeGroupVersion.String(),
			"kind":       "Studio",
			"metadata":   map[string]any{"name": appsv1alpha1.StudioName},
			"spec":       map[string]any{},
		},
	}
	if _, err := dyn.Resource(studiosGVR).Create(ctx, studio, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating Studio: %w", err)
	}
	return nil
}

func pickDefaultTemplate(ctx context.Context, cfg *rest.Config, client *http.Client) (string, error) {
	var out struct {
		Templates []struct {
			Name           string `json:"name"`
			BrowserPreview bool   `json:"browserPreview"`
			HasScaffold    bool   `json:"hasScaffold"`
		} `json:"templates"`
	}
	if err := callVerbJSON(ctx, cfg, client, http.MethodGet, "studios", appsv1alpha1.StudioName, "development-template-list", nil, nil, nil, &out); err != nil {
		return "", fmt.Errorf("listing templates: %w", err)
	}
	if len(out.Templates) == 0 {
		return "", errors.New("no project templates are available in this workspace")
	}
	for _, preferred := range []string{"simple-webapp", "application"} {
		for _, t := range out.Templates {
			if t.Name == preferred {
				return t.Name, nil
			}
		}
	}
	for _, t := range out.Templates {
		if !strings.HasPrefix(t.Name, "addon") && t.BrowserPreview && t.HasScaffold {
			return t.Name, nil
		}
	}
	for _, t := range out.Templates {
		if !strings.HasPrefix(t.Name, "addon") && t.BrowserPreview {
			return t.Name, nil
		}
	}
	for _, t := range out.Templates {
		if t.BrowserPreview && t.HasScaffold {
			return t.Name, nil
		}
	}
	for _, t := range out.Templates {
		if t.BrowserPreview {
			return t.Name, nil
		}
	}
	return out.Templates[0].Name, nil
}

type fileSnapshot struct {
	Content   string `json:"content"`
	Version   string `json:"version"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
}

func readCurrentFile(ctx context.Context, cfg *rest.Config, client *http.Client, project, filePath string) (fileSnapshot, bool, error) {
	q := url.Values{"path": {filePath}}
	var snap fileSnapshot
	err := callVerbJSON(ctx, cfg, client, http.MethodGet, "projects", project, "files-content", q, nil, nil, &snap)
	if err == nil {
		return snap, true, nil
	}
	var ve *verbHTTPError
	if errors.As(err, &ve) && ve.status == http.StatusNotFound {
		return fileSnapshot{}, false, nil
	}
	return fileSnapshot{}, false, err
}

type verbHTTPError struct {
	status  int
	code    string
	message string
}

func (e *verbHTTPError) Error() string {
	if e.code != "" && e.message != "" {
		return fmt.Sprintf("HTTP %d %s: %s", e.status, e.code, e.message)
	}
	if e.message != "" {
		return fmt.Sprintf("HTTP %d: %s", e.status, e.message)
	}
	// kcp answers a verb it could not deliver with a bare status.
	switch e.status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Sprintf("HTTP %d: the platform could not reach the server behind the projects API. It may be restarting, so try once more; "+
			"if it keeps failing, a platform admin has to look", e.status)
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

func verbURL(cfg *rest.Config, resource, name, verb string, query url.Values) string {
	base := strings.TrimRight(cfg.Host, "/")
	u := fmt.Sprintf("%s/apis/%s/%s/%s/%s/%s", base, appsv1alpha1.GroupName, appsv1alpha1.Version, resource, url.PathEscape(name), verb)
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

func callVerbJSON(ctx context.Context, cfg *rest.Config, client *http.Client, method, resource, name, verb string, query url.Values, headers http.Header, inputPayload, out any) error {
	var bodyReader io.Reader
	if inputPayload != nil {
		wrapped, err := json.Marshal(struct {
			Input any `json:"input"`
		}{Input: inputPayload})
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(wrapped)
	}
	req, err := http.NewRequestWithContext(ctx, method, verbURL(cfg, resource, name, verb, query), bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if inputPayload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s/%s on %q: %w", resource, verb, name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s/%s on %q: reading response: %w", resource, verb, name, err)
	}
	type conflictDetail struct {
		Code         string `json:"code"`
		Path         string `json:"path"`
		OwnerProject string `json:"ownerProject"`
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details *struct {
				Conflict *conflictDetail `json:"conflict"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	if resp.StatusCode/100 != 2 || env.Error != nil {
		if env.Error != nil {
			msg := env.Error.Message
			var c *conflictDetail
			if env.Error.Details != nil && env.Error.Details.Conflict != nil {
				c = env.Error.Details.Conflict
			}
			if c != nil && c.OwnerProject != "" && !strings.Contains(msg, c.OwnerProject) {
				msg = fmt.Sprintf("%s (ownerProject=%s)", msg, c.OwnerProject)
			}
			return &verbHTTPError{status: resp.StatusCode, code: env.Error.Code, message: msg}
		}
		var statusObj struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &statusObj)
		return &verbHTTPError{status: resp.StatusCode, code: statusObj.Reason, message: firstNonEmpty(statusObj.Message, strings.TrimSpace(string(raw)))}
	}
	if out == nil || len(env.Result) == 0 {
		return nil
	}
	return json.Unmarshal(env.Result, out)
}

func callVerbText(ctx context.Context, cfg *rest.Config, client *http.Client, method, resource, name, verb string, query url.Values) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, verbURL(cfg, resource, name, verb, query), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s/%s on %q: %w", resource, verb, name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", &verbHTTPError{status: resp.StatusCode, message: strings.TrimSpace(string(raw))}
	}
	return string(raw), nil
}

func summarizeProject(u unstructured.Unstructured) projectSummary {
	var p appsv1alpha1.Project
	if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &p) != nil {
		return projectSummary{Name: u.GetName()}
	}
	s := projectSummary{
		Name:               p.Name,
		DisplayName:        p.Spec.DisplayName,
		Description:        p.Spec.Description,
		Phase:              p.Status.Phase,
		SourceWorkspaceRef: strings.TrimSpace(p.Spec.SourceWorkspaceRef),
	}
	if p.Spec.Repository != nil {
		s.RepositoryRef = strings.TrimSpace(p.Spec.Repository.RepositoryRef)
		s.Path = strings.TrimSpace(p.Spec.Repository.Path)
	}
	if p.Spec.Template != nil {
		s.Template = p.Spec.Template.Name
	}
	for _, env := range p.Status.Environments {
		for _, b := range env.Bindings {
			if env.Name == "development" && s.DevelopmentURL == "" {
				s.DevelopmentURL = firstNonEmpty(b.PreviewURL, b.URL)
			}
			if env.Name == "production" && s.ProductionURL == "" {
				s.ProductionURL = firstNonEmpty(b.URL, b.PreviewURL)
			}
		}
	}
	return s
}

func listBuiltinGuides() ([]guideSummary, error) {
	var guides []guideSummary
	err := fs.WalkDir(builtinskills.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		name := strings.TrimSuffix(p, "/SKILL.md")
		desc := ""
		if data, rerr := fs.ReadFile(builtinskills.FS, p); rerr == nil {
			desc = guideDescription(string(data))
		}
		guides = append(guides, guideSummary{Path: p, Name: name, Description: desc})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(guides, func(i, j int) bool { return guides[i].Path < guides[j].Path })
	return guides, nil
}

func guideDescription(content string) string {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			break
		}
		if rest, ok := strings.CutPrefix(trimmed, "description:"); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func projectSource(ctx context.Context, cfg *rest.Config, name string) map[string]any {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil
	}
	u, err := dyn.Resource(projectsGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil || u == nil {
		return nil
	}
	return sources(projectsGVR, []unstructured.Unstructured{*u})
}

func sources(gvr schema.GroupVersionResource, items []unstructured.Unstructured) map[string]any {
	refs := make([]mcpsources.Reference, 0, len(items))
	for _, u := range items {
		refs = append(refs, mcpsources.Get(mcpsources.Object{
			Group:    gvr.Group,
			Version:  gvr.Version,
			Resource: gvr.Resource,
			Name:     u.GetName(),
			UID:      string(u.GetUID()),
		}))
	}
	return mcpsources.Attach(nil, refs...)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
