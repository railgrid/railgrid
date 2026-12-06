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

// Creating a project: its name, its Template, its Repository (a new one, an
// imported one or none), the Project itself, and the scaffold or the
// imported tree in its working copy. The Instances and a new Repository are
// the Project reconciler's to create; the response reports them pending.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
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
	// ExistingRepositoryRef imports an existing Repository instead of
	// creating one: the project claims it (and never deletes it), and its
	// working copy is loaded from the default branch.
	ExistingRepositoryRef string `json:"existingRepositoryRef,omitempty"`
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
	created, err := s.create(r.Context(), call, req, nil)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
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
	created, err := s.create(r.Context(), call, req, status)
	if err != nil {
		send("error", map[string]string{"message": err.Error()})
		return
	}
	send("created", s.projectView(r.Context(), call, created))
}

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
	// An import resolves its Repository first: the claim is checked before
	// anything is created, and the project can be named after it.
	var adopted *repositoryPlan
	if req.ExistingRepositoryRef != "" {
		plan, err := adoptRepository(ctx, c, req.ExistingRepositoryRef)
		if err != nil {
			return nil, err
		}
		adopted = &plan
		if req.DisplayName == "" && req.Prompt == "" {
			req.DisplayName = plan.Name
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
	}
	now := metav1.Now()
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			// The teardown owner from the start: a deletion that lands before
			// the reconciler first sees the project still tears it down.
			Finalizers: []string{appsv1alpha1.ProjectFinalizer},
		},
		Spec: defaultProjectSpec(req.DisplayName, req.Description, plan.binding()),
	}
	if selected != nil {
		if err := applyDevelopmentTemplate(p, *selected); err != nil {
			return nil, err
		}
	}
	if err := status.emit("Creating project"); err != nil {
		return nil, err
	}
	if err := c.Create(ctx, p); err != nil {
		return nil, err
	}
	switch {
	case plan.Adopted:
		// An import claims a Repository that exists, as the add-on, before
		// anything else: the person sees at once whether it can be had.
		if err := status.emit("Importing repository"); err != nil {
			s.cleanupCreated(ctx, c, p)
			return nil, err
		}
		if err := claimRepository(ctx, c, p, plan); err != nil {
			s.cleanupCreated(ctx, c, p)
			return nil, err
		}
	case plan.Ref != "":
		// The reconciler creates a new Repository from the binding.
		if err := status.emit("Creating repository"); err != nil {
			s.cleanupCreated(ctx, c, p)
			return nil, err
		}
	}
	if !plan.Adopted && selected != nil {
		s.seedOnCreate(ctx, call, p, *selected, status)
	}
	// Phase and update time now, so the answer is not a project the
	// reconciler has never seen.
	patch, err := json.Marshal(map[string]any{"status": map[string]any{"phase": appsv1alpha1.ProjectPhaseReady, "updatedAt": now}})
	if err != nil {
		s.cleanupCreated(ctx, c, p)
		return nil, err
	}
	if err := c.Status().Patch(ctx, p, client.RawPatch("application/merge-patch+json", patch)); err != nil {
		s.cleanupCreated(ctx, c, p)
		return nil, err
	}
	if plan.Adopted {
		// The imported tree, best effort: a failure leaves an empty project
		// that hydrate-workspace loads again.
		if err := status.emit("Importing repository files"); err != nil {
			return p, nil
		}
		if _, err := s.hydrate(ctx, call, p, ""); err != nil {
			klog.FromContext(ctx).V(1).Info("Imported repository not loaded", "project", p.Name, "err", err.Error())
			_ = status.emit("Repository import incomplete — retry from project settings")
		} else if selected != nil {
			// An imported tree rarely has the Template's build workflow, and
			// without it nothing builds an image: that one file is added.
			if workflow, err := s.seedBuildWorkflow(ctx, call, p, *selected); err != nil {
				klog.FromContext(ctx).V(1).Info("Build workflow not seeded", "project", p.Name, "err", err.Error())
			} else if workflow != "" {
				_ = status.emit("Added the template's build workflow " + workflow)
			}
		}
	}
	return p, nil
}

// cleanupCreated undoes a creation that failed half way: an imported
// Repository this project claimed is released, and the Project deleted, its
// finalizer tearing down whatever else it got.
func (s *Server) cleanupCreated(ctx context.Context, c client.Client, p *appsv1alpha1.Project) {
	if p.Spec.Repository != nil && p.Spec.Repository.Adopted {
		if repo, err := getObject(ctx, c, bindings.RepositoryGVK, p.Spec.Repository.RepositoryRef); err == nil &&
			strings.TrimSpace(repo.GetLabels()[bindings.ProjectLabel]) == p.Name && repositoryAdopted(repo) {
			_ = releaseRepository(ctx, c, p.Spec.Repository.RepositoryRef)
		}
	}
	if err := c.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
		klog.FromContext(ctx).Error(err, "Deleting a project whose creation failed", "project", p.Name)
	}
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
