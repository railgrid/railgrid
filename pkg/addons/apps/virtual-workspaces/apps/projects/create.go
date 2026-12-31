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

// Creating a project: its name, its Template and its Repository (a new one,
// an imported one or none) are planned here, and the Project, with all of it
// in its spec, is the one object written. Everything that follows is the
// Project reconciler's: the claim on an imported Repository, a new
// Repository, the Instances, and the scaffold or the imported tree in the
// working copy (controllers/project/seed.go), each reported by a condition.
// The streaming variant follows those conditions until the source is laid
// down.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	authorizationv1 "k8s.io/api/authorization/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// createProjectRequest is create-project's and create-project-stream's
// input.
type createProjectRequest struct {
	Name                     string `json:"name,omitempty"`
	DisplayName              string `json:"displayName,omitempty"`
	Description              string `json:"description,omitempty"`
	Prompt                   string `json:"prompt,omitempty"`
	TemplateName             string `json:"templateName,omitempty"`
	InferDevelopmentTemplate bool   `json:"inferDevelopmentTemplate,omitempty"`
	ConnectionRef            string `json:"connectionRef,omitempty"`
	RepositoryMode           string `json:"repositoryMode,omitempty"`
	// ExistingRepositoryRef imports or shares an existing Repository instead
	// of creating one. Multiple Projects may share one Repository on
	// non-overlapping paths.
	ExistingRepositoryRef string `json:"existingRepositoryRef,omitempty"`
	// Branch pins the Project to a branch of the Repository (defaults to the
	// Repository's default branch).
	Branch string `json:"branch,omitempty"`
	// Path is the repo-relative directory owned by this Project (default ".").
	Path string `json:"path,omitempty"`
	// IncludePaths lists shared repo-relative paths/globs included in this
	// Project's closure (e.g. lockfiles and internal workspace packages).
	IncludePaths []string `json:"includePaths,omitempty"`
	// WorkflowFile overrides the CI workflow path at repo root (default
	// ".github/workflows/build.yaml" for "." or "build-<project>.yaml" for subpaths).
	WorkflowFile string `json:"workflowFile,omitempty"`
	// PackagePrefix overrides the GHCR package prefix for component images.
	PackagePrefix string `json:"packagePrefix,omitempty"`
	// PublishMode sets the SourceWorkspace publish mode ("direct" | "pullRequest").
	PublishMode string `json:"publishMode,omitempty"`
	// BaseBranch sets the PR target branch when PublishMode is "pullRequest".
	BaseBranch string `json:"baseBranch,omitempty"`
	// Development optionally overrides install/start commands and watchPaths.
	Development *appsv1alpha1.ProjectDevelopmentSpec `json:"development,omitempty"`
	// turn is the chat turn an agent caller creates the project in, from the
	// request's ?turn=; never read from the body. It names a person only
	// once OnBehalf has checked it.
	turn string
}

// turnOf is the ?turn= an agent's MCP session forwards to create-project.
func turnOf(r *http.Request) string {
	return strings.TrimSpace(r.URL.Query().Get("turn"))
}

// statusFunc reports a creation step; an error stops the creation (the
// caller hung up).
type statusFunc func(string) error

func (f statusFunc) emit(message string) error {
	if f == nil {
		return nil
	}
	return f(message)
}

// blankRequest is a prompt that only asks for an empty project.
var blankRequest = regexp.MustCompile(`^(?:please )?create (?:a blank|an empty) project(?: (?:called|named) [^.!?]+)?(?: and (?:do not|don't) write code yet)?(?:,? please)?$`)

// promptDefersImplementation is a prompt that, on its own, asks for a
// project with no code yet: it needs no Template. An app idea that merely
// quotes these words does not.
func promptDefersImplementation(prompt string) bool {
	normalized := strings.TrimRight(strings.Join(strings.Fields(strings.ToLower(prompt)), " "), ".!?")
	switch normalized {
	case "create a project without any code", "create a project, but do not write code yet",
		"do not write code yet", "don't write code yet", "no source code yet",
		"leave the project blank", "keep the project blank":
		return true
	}
	return blankRequest.MatchString(normalized)
}

func validateRepositoryMode(req createProjectRequest) error {
	switch req.RepositoryMode {
	case "", "auto", "create":
	case "none":
		if strings.TrimSpace(req.ConnectionRef) != "" || strings.TrimSpace(req.ExistingRepositoryRef) != "" {
			return verbs.BadRequest("repositoryMode none cannot include connectionRef or existingRepositoryRef")
		}
	default:
		return verbs.BadRequest("repositoryMode must be auto, none, or create")
	}
	return nil
}

// optionalRepository plans the Repository a new project is created with:
// none when asked for none, or, unless one is demanded, when the workspace
// has no validated Connection.
func optionalRepository(ctx context.Context, c client.Client, req createProjectRequest, base string) (repositoryPlan, error) {
	if req.RepositoryMode == "none" {
		return repositoryPlan{}, nil
	}
	if req.ConnectionRef == "" && req.RepositoryMode != "create" {
		readiness, err := gitConnection(ctx, c)
		if err != nil {
			return repositoryPlan{}, err
		}
		if !readiness.Ready {
			return repositoryPlan{}, nil
		}
		req.ConnectionRef = readiness.ConnectionRef
	}
	// An explicit project name pins the repository's: it is not suffixed.
	return planRepository(ctx, c, req.ConnectionRef, base, req.DisplayName, req.Name != "")
}

// createProject is POST studios/{studio}/create-project.
func (s *Server) createProject(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req createProjectRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	req.turn = turnOf(r)
	created, err := s.create(r.Context(), call, req, nil)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	// Answered once the reconciler laid down the source (or within a bound
	// a request through kcp allows): a caller that writes right away does
	// not beat the seed. The view's setup says where it stands.
	ctx, cancel := context.WithTimeout(r.Context(), s.createWaitTimeout)
	defer cancel()
	if seeded := s.followSeed(ctx, call, created, nil); seeded != nil {
		created = seeded
	}
	verbs.WriteResult(w, r, call, s.projectView(r.Context(), call, created))
}

// createProjectStream is POST studios/{studio}/create-project-stream: the
// same creation, its steps streamed as server-sent events.
//
//	event: status   data: {"message":"Attaching scaffold to application"}
//	event: created  data: <the project view>
//	event: error    data: {"message":"..."}
func (s *Server) createProjectStream(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req createProjectRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusInternalServerError, "InternalError", "streaming is not supported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(event string, payload any) {
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		// A failed write is a caller that left; the next status stops the
		// creation on the request's context.
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		flusher.Flush()
	}
	status := func(message string) error {
		send("status", map[string]string{"message": message})
		return r.Context().Err()
	}
	req.turn = turnOf(r)
	created, err := s.create(r.Context(), call, req, status)
	if err != nil {
		send("error", map[string]string{"message": err.Error()})
		return
	}
	// The project exists; what the reconciler does with it is followed on
	// the Project until its source is laid down. A caller that hangs up
	// stops the following, never the creation.
	ctx, cancel := context.WithTimeout(r.Context(), s.followTimeout)
	defer cancel()
	if seeded := s.followSeed(ctx, call, created, status); seeded != nil {
		created = seeded
	}
	// The view's setup says whether the source is laid down, still under
	// way (the stream stopped following) or failed.
	view := s.projectView(r.Context(), call, created)
	if view.Setup.State != setupOK && view.Setup.Line != "" {
		send("status", map[string]string{"message": view.Setup.Line})
	}
	send("created", view)
}

// seedFollowTimeout bounds how long create-project-stream follows the
// reconciler, and createWaitTimeout how long create-project waits for it (a
// request through kcp is cut after a minute); the project is answered as it
// is then.
const (
	seedFollowTimeout = 3 * time.Minute
	createWaitTimeout = 45 * time.Second
)

// followSeed reports the reconciler's progress on a new Project, read off
// its conditions on the Project's events, until SourceSeeded is reported for
// it or ctx ends, and returns the Project as it then is (nil when it could
// not be read).
func (s *Server) followSeed(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, status statusFunc) *appsv1alpha1.Project {
	reported := map[string]string{}
	current := p.DeepCopy()
	stopped := false
	settled := func() bool {
		for _, t := range []string{appsv1alpha1.ProjectConditionRepositoryClaimed, appsv1alpha1.ProjectConditionSourceSeeded} {
			c := apimeta.FindStatusCondition(current.Status.Conditions, t)
			if c == nil || c.Message == "" || reported[t] == c.Message {
				continue
			}
			reported[t] = c.Message
			if status.emit(c.Message) != nil {
				stopped = true
				return true
			}
		}
		seeded := apimeta.FindStatusCondition(current.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded)
		return seeded != nil && seeded.ObservedGeneration >= p.Generation && seeded.Reason != seedPendingReason
	}
	if err := verbs.Await(ctx, call.Workspace, current, settled); err != nil && !stopped && current.UID != p.UID {
		return nil
	}
	return current
}

// seedPendingReason is the SourceSeeded reason of a seed still under way
// (controllers/project/seed.go).
const seedPendingReason = "Seeding"

// create creates the project req asks for.
func (s *Server) create(ctx context.Context, call verbs.Call, req createProjectRequest, status statusFunc) (*appsv1alpha1.Project, error) {
	if err := validateRepositoryMode(req); err != nil {
		return nil, err
	}
	c := call.Workspace.Client
	req.Name = strings.TrimSpace(req.Name)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.Description = strings.TrimSpace(req.Description)
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.TemplateName = strings.TrimSpace(req.TemplateName)
	req.ConnectionRef = strings.TrimSpace(req.ConnectionRef)
	req.ExistingRepositoryRef = strings.TrimSpace(req.ExistingRepositoryRef)
	req.Branch = strings.TrimSpace(req.Branch)
	rawWorkflowFile := req.WorkflowFile
	rawPackagePrefix := req.PackagePrefix
	req.WorkflowFile = strings.TrimSpace(req.WorkflowFile)
	req.PackagePrefix = strings.Trim(strings.TrimSpace(req.PackagePrefix), "/")
	req.PublishMode = strings.TrimSpace(req.PublishMode)
	req.BaseBranch = strings.TrimSpace(req.BaseBranch)

	normPath, err := workspace.NormalizeRepoPath(req.Path)
	if err != nil {
		return nil, verbs.BadRequest("%v", err)
	}
	normIncludes, err := normalizeIncludePaths(req.IncludePaths)
	if err != nil {
		return nil, verbs.BadRequest("%v", err)
	}
	if err := validateDiscoverBranch(req.Branch); err != nil {
		return nil, verbs.BadRequest("%v", err)
	}
	if err := validateDiscoverBranch(req.BaseBranch); err != nil {
		return nil, verbs.BadRequest("baseBranch: %v", err)
	}
	switch req.PublishMode {
	case "", appsv1alpha1.SourcePublishModeDirect, appsv1alpha1.SourcePublishModePullRequest:
	default:
		return nil, verbs.BadRequest("publishMode must be %q or %q", appsv1alpha1.SourcePublishModeDirect, appsv1alpha1.SourcePublishModePullRequest)
	}
	if req.WorkflowFile != "" {
		validated, err := seed.ValidateWorkflowFile(rawWorkflowFile)
		if err != nil {
			return nil, verbs.BadRequest("%v", err)
		}
		req.WorkflowFile = validated
	}
	if rawPackagePrefix != "" {
		validated, err := seed.ValidatePackagePrefix(rawPackagePrefix)
		if err != nil {
			return nil, verbs.BadRequest("%v", err)
		}
		req.PackagePrefix = validated
	}

	// An app idea needs a runtime; an import or an explicitly blank project
	// can start without one.
	requireTemplate := req.ExistingRepositoryRef == "" && !promptDefersImplementation(req.Prompt) &&
		(req.InferDevelopmentTemplate || req.Prompt != "")
	var selected *template
	if req.TemplateName != "" {
		t, err := resolveCreateTemplate(ctx, c, req.TemplateName)
		if err != nil {
			return nil, err
		}
		selected = &t
	}
	// An import resolves its Repository first: overlap is checked before
	// anything is created, and the project can be named after it (or subpath).
	var adopted *repositoryPlan
	if req.ExistingRepositoryRef != "" {
		if s.opts.Reviewer == nil {
			return nil, unavailable("the add-on cannot check access to repositories")
		}
		allowed, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
			Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories", Name: req.ExistingRepositoryRef, Verb: "get",
		})
		if err != nil {
			return nil, unavailable("could not check access to Repository %q", req.ExistingRepositoryRef)
		}
		if !allowed {
			return nil, verbs.Errorf(http.StatusForbidden, "Forbidden", "you do not have permission to read Repository %q", req.ExistingRepositoryRef)
		}
		plan, err := adoptRepository(ctx, c, req.ExistingRepositoryRef)
		if err != nil {
			return nil, err
		}
		plan.Branch = req.Branch
		plan.Path = normPath
		plan.IncludePaths = normIncludes
		plan.WorkflowFile = req.WorkflowFile
		plan.PackagePrefix = req.PackagePrefix
		plan.PublishMode = req.PublishMode
		plan.BaseBranch = req.BaseBranch
		if overlapErr := checkPathOverlap(ctx, c, plan.Ref, req.Branch, normPath, req.Name); overlapErr != nil {
			return nil, overlapErr
		}
		adopted = &plan
		if req.DisplayName == "" && req.Prompt == "" {
			if normPath != "." {
				req.DisplayName = humanizeName(suggestCandidateName(normPath, plan.Name, ""))
			} else {
				req.DisplayName = plan.Name
			}
		}
	}
	repoBase := slugify(req.DisplayName)
	// A prompt with no Template is planned as the plan verb would: a model
	// names the project and picks its Template. A caller that sent both a
	// name and a Template (the wizard, after plan) is not planned again.
	if req.Prompt != "" && requireTemplate && selected == nil {
		if err := status.emit("Planning project"); err != nil {
			return nil, err
		}
		templates, err := creationTemplates(ctx, c)
		if err != nil {
			return nil, err
		}
		if len(templates) == 0 {
			return nil, verbs.BadRequest("%s", noPreviewTemplatesMessage)
		}
		planned, err := s.inferPlan(ctx, call, req.Prompt, templates)
		if err != nil {
			return nil, err
		}
		if req.DisplayName == "" {
			req.DisplayName, repoBase = planned.DisplayName, planned.RepositoryName
		}
		if planned.TemplateName == "" {
			return nil, verbs.BadRequest("Project planning did not select a usable development template. Retry or choose a template explicitly to create an app with a runtime and preview.")
		}
		t, err := resolveCreateTemplate(ctx, c, planned.TemplateName)
		if err != nil {
			return nil, err
		}
		selected = &t
	}
	if req.DisplayName == "" && req.Prompt != "" {
		req.DisplayName = promptDisplayName(req.Prompt)
		repoBase = slugify(req.DisplayName)
	}
	if req.Name != "" {
		// The caller's name is the project's identity: the repository
		// follows it, and a taken one is refused rather than suffixed.
		repoBase = req.Name
	}
	if req.DisplayName == "" {
		return nil, verbs.BadRequest("displayName is required")
	}
	if requireTemplate {
		if selected == nil {
			return nil, verbs.BadRequest("Choose a development template (templateName) to create an app with a runtime and preview.")
		}
		if err := validatePreviewTemplate(*selected); err != nil {
			return nil, err
		}
	}
	if err := status.emit("Preparing project"); err != nil {
		return nil, err
	}
	name, err := projectName(ctx, c, req.Name, req.DisplayName)
	if err != nil {
		return nil, err
	}
	var plan repositoryPlan
	if adopted != nil {
		plan = *adopted
	} else if plan, err = optionalRepository(ctx, c, req, repoBase); err != nil {
		return nil, err
	} else if plan.Ref != "" {
		plan.Branch = req.Branch
		plan.Path = normPath
		plan.IncludePaths = normIncludes
		plan.WorkflowFile = req.WorkflowFile
		plan.PackagePrefix = req.PackagePrefix
		plan.PublishMode = req.PublishMode
		plan.BaseBranch = req.BaseBranch
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			// The teardown owner from the start: a deletion that lands before
			// the reconciler first sees the project still tears it down.
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: defaultProjectSpec(req.DisplayName, req.Description, plan.binding()),
	}
	if req.Development != nil {
		dev := req.Development.DeepCopy()
		dev.InstallCommand = strings.TrimSpace(dev.InstallCommand)
		dev.StartCommand = strings.TrimSpace(dev.StartCommand)
		if wp, err := normalizeIncludePaths(dev.WatchPaths); err == nil {
			dev.WatchPaths = wp
		} else {
			return nil, verbs.BadRequest("development.watchPaths: %v", err)
		}
		if dev.InstallCommand != "" || dev.StartCommand != "" || len(dev.WatchPaths) > 0 {
			p.Spec.Development = dev
		}
	}
	if selected != nil {
		if err := applyDevelopmentTemplate(p, *selected); err != nil {
			return nil, err
		}
	}
	if err := status.emit("Creating project"); err != nil {
		return nil, err
	}
	if plan.Ref != "" && plan.Adopted {
		if overlapErr := checkPathOverlap(ctx, c, plan.Ref, plan.Branch, normPath, name); overlapErr != nil {
			return nil, overlapErr
		}
	}
	// The one write. The reconciler claims an imported Repository, creates
	// a new one, and seeds the working copy from the scaffold or the
	// imported tree; a failure of any of them is a condition on the
	// Project, retried, never a rollback.
	if err := c.Create(ctx, p); err != nil {
		return nil, err
	}
	// A Template that runs an add-on (the addon flavours, known by their
	// schema) makes the project an add-on: it gets its development add-on.
	if selected != nil && selected.Addon && s.opts.DevelopmentAddon != nil {
		if err := s.requestDevelopmentAddon(ctx, call, p, req.turn, status); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// developmentAddonWait bounds how long creation waits for the hub to name a
// new project's development add-on; it does so on its first pass.
const developmentAddonWait = 20 * time.Second

// requestDevelopmentAddon asks, as the person creating it, for the
// development add-on of p, a project of an add-on Template, and hands its
// kubeconfig to the sandbox. Choosing that Template is asking for it: the
// project is an add-on, and its sandbox serves it to the project's workspace.
// When it cannot be had (only a workspace admin may ask), the project is
// kept and says why (addonrequests.DevelopmentAnnotation); the sandbox then
// generates, builds and tests, and the assistant can ask later.
//
// An agent creating the project asks for nothing itself: only a person may.
// When OnBehalf finds the agent acting in a person's live chat turn (turn,
// from the agent's session), the add-on is asked for as that person, for
// this project only, and kcp decides whether they may.
func (s *Server) requestDevelopmentAddon(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, turn string, status statusFunc) error {
	if err := status.emit("Requesting the project's development add-on"); err != nil {
		return err
	}
	requester := call.Caller
	var ar *extensionsv1alpha1.AddonRequest
	var failed error
	if virtualworkspace.IsServiceAccount(requester) {
		person, err := s.personOf(ctx, call, turn)
		if err != nil {
			klog.FromContext(ctx).Info("Not asking for a development add-on on an agent's behalf", "project", p.Name, "agent", requester.GetName(), "turn", turn, "reason", err.Error())
			failed = err
		}
		requester = person
	}
	if failed == nil {
		waitCtx, cancel := context.WithTimeout(ctx, developmentAddonWait+5*time.Second)
		ar, failed = s.opts.DevelopmentAddon(waitCtx, call.Cluster, requester, p)
		cancel()
	}
	if err := recordDevelopmentAddon(ctx, call.Workspace.Client, p, ar, failed); err != nil {
		return err
	}
	if problem := p.GetAnnotations()[addonrequests.DevelopmentAnnotation]; problem != "" {
		return status.emit("The project has no development add-on yet: " + problem)
	}
	return status.emit("The development add-on " + addonrequests.DevelopmentName(p.Name) + " is asked for; the sandbox serves it once the hub has made it")
}

// personOf is the person an agent caller acts for in turn, as OnBehalf
// checks it. Any failure is addonrequests.ErrNeedsPerson: its detail goes
// to the log, never to the project.
func (s *Server) personOf(ctx context.Context, call verbs.Call, turn string) (user.Info, error) {
	if s.opts.OnBehalf == nil {
		return nil, fmt.Errorf("%w (no person can be found for an agent here)", addonrequests.ErrNeedsPerson)
	}
	if turn == "" {
		return nil, fmt.Errorf("%w (the request names no chat turn)", addonrequests.ErrNeedsPerson)
	}
	person, err := s.opts.OnBehalf(ctx, call.Cluster, call.Caller, turn)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", addonrequests.ErrNeedsPerson, err)
	}
	if person == nil || person.GetName() == "" || virtualworkspace.IsServiceAccount(person) {
		return nil, fmt.Errorf("%w (the turn names no person)", addonrequests.ErrNeedsPerson)
	}
	return person, nil
}

func recordDevelopmentAddon(ctx context.Context, c client.Client, p *appsv1alpha1.Project, ar *extensionsv1alpha1.AddonRequest, failed error) error {
	origUID := p.UID
	origTemplate := p.Spec.Template.DeepCopy()
	for attempt := 0; ; attempt++ {
		candidate := p.DeepCopy()
		changed, err := addonrequests.Record(candidate, ar, failed)
		if err != nil {
			return err
		}
		if !changed {
			return nil
		}
		err = c.Update(ctx, candidate)
		if err == nil {
			*p = *candidate
			return nil
		}
		if !apierrors.IsConflict(err) || attempt >= 3 {
			return err
		}
		var latest appsv1alpha1.Project
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), &latest); err != nil {
			return err
		}
		if latest.DeletionTimestamp != nil || latest.UID != origUID || !apiequality.Semantic.DeepEqual(latest.Spec.Template, origTemplate) {
			return conflict("project changed while recording development add-on")
		}
		*p = latest
	}
}

// requestDevelopmentAddonVerb is POST projects/{project}/request-development-addon:
// asks, as the signed-in caller, for the development add-on of an add-on
// Template project (replacing any failed AddonRequest) and records its
// kubeconfig Secret on the Project.
func (s *Server) requestDevelopmentAddonVerb(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if p.DeletionTimestamp != nil {
		verbs.WriteError(w, r, call, conflict("project is being deleted"))
		return
	}
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("the project has no Template"))
		return
	}
	info, err := templateinfo.Read(ctx, call.Workspace.Client, p.Spec.Template.Name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if !info.Addon {
		verbs.WriteError(w, r, call, verbs.BadRequest("template %s does not serve an add-on", p.Spec.Template.Name))
		return
	}
	if s.opts.DevelopmentAddon == nil {
		verbs.WriteError(w, r, call, unavailable("development add-on provisioning is not configured"))
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, developmentAddonWait+5*time.Second)
	ar, failed := s.opts.DevelopmentAddon(waitCtx, call.Cluster, call.Caller, p)
	cancel()
	if failed != nil {
		if errors.Is(failed, addonrequests.ErrRefused) {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusForbidden, "Forbidden", "%s", failed.Error()))
			return
		}
		verbs.WriteError(w, r, call, badGateway("%s", failed.Error()))
		return
	}
	if err := recordDevelopmentAddon(ctx, call.Workspace.Client, p, ar, nil); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, s.developmentAddonOf(ctx, call.Cluster, call.Workspace.Client, p))
}

// defaultProjectSpec is a new project: private, with an empty memory and a
// development environment that runs nothing until a Template is bound.
func defaultProjectSpec(displayName, description string, repository *appsv1alpha1.ProjectRepositoryBinding) appsv1alpha1.ProjectSpec {
	return appsv1alpha1.ProjectSpec{
		DisplayName: displayName,
		Description: description,
		Repository:  repository,
		Memory:      appsv1alpha1.ProjectMemory{Goals: []string{}, Requirements: []string{}, Constraints: []string{}},
		Sharing: appsv1alpha1.ProjectSharingSpec{
			Preview:    appsv1alpha1.ProjectPreviewSharingPolicy{Mode: appsv1alpha1.ProjectSharingModePrivate},
			Publishing: appsv1alpha1.ProjectSharingPolicy{Mode: appsv1alpha1.ProjectSharingModePrivate},
		},
		Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
			Name:      bindings.DevelopmentEnvironment,
			Mode:      appsv1alpha1.ProjectEnvironmentModeLive,
			Promotion: appsv1alpha1.ProjectPromotionManual,
		}},
	}
}

// promptDisplayName names a project after the prompt it was created from.
func promptDisplayName(prompt string) string {
	if p := strings.TrimSpace(prompt); p != "" {
		if len(p) > 60 {
			p = strings.TrimSpace(p[:60])
		}
		return p
	}
	return "New project"
}

// projectName is the new Project's name: the caller's, which must be a DNS
// label, or one derived from the display name and suffixed until free.
func projectName(ctx context.Context, c client.Client, requested, displayName string) (string, error) {
	if requested != "" {
		if slugify(requested) != requested {
			return "", verbs.BadRequest("name must be a valid DNS label")
		}
		return requested, nil
	}
	base := slugify(displayName)
	if base == "" {
		base = "project"
	}
	if len(base) > 48 {
		base = strings.Trim(base[:48], "-")
	}
	for i := 0; i < 5; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%s", base, uuid.NewString()[:6])
		}
		err := c.Get(ctx, client.ObjectKey{Name: name}, &appsv1alpha1.Project{})
		if apierrors.IsNotFound(err) {
			return name, nil
		}
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%s-%s", base, uuid.NewString()[:8]), nil
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// slugify is s as a DNS label.
func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = invalidNameChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 63 {
		s = strings.Trim(s[:63], "-")
	}
	return s
}
