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

// A project's code Repository: the one creation plans (a new one the
// Project reconciler creates, or an existing one the project adopts), the
// Connection it is created with, and how the project view reads it.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The code add-on's kinds the verbs read.
var (
	connectionGVK       = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Connection"}
	repositoryCommitGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "RepositoryCommit"}
)

// repositoryLabel names the Repository a RepositoryCommit is of.
const repositoryLabel = "code.railgrid.ai/repository"

const (
	conditionReady     = "Ready"
	conditionValidated = "Validated"

	// repositoryCommitViewMaxItems bounds the commit history a project view
	// carries.
	repositoryCommitViewMaxItems = 100

	// repositoryCreationGrace is how long after its creation a project's
	// missing Repository reads as being created rather than gone.
	repositoryCreationGrace = 10 * time.Minute
)

// The states of a project's Repository, as the view shows it.
const (
	repositoryReady             = "Ready"
	repositoryProvisioning      = "Provisioning"
	repositoryFailed            = "Failed"
	repositoryMissing           = "RepositoryMissing"
	repositoryConnectionMissing = "ConnectionMissing"
	repositoryUnavailable       = "Unavailable"
)

// The states of the workspace's git Connection, as create-readiness shows it.
const (
	gitReady             = "ready"
	gitProviderMissing   = "provider-missing"
	gitConnectionMissing = "connection-missing"
	gitValidating        = "validating"
	gitFailed            = "failed"
)

// repositoryNameLimitMessage answers a project whose Repository was renamed
// as often as the reconciler renames one.
var repositoryNameLimitMessage = fmt.Sprintf("Repository creation stopped after %d automatic name retries. Review the Git connection and choose Create new repository in Git settings to try again, or explicitly import an existing repository.", bindings.MaxRepositoryNameAttempts)

// repositoryPlan is the Repository a project is created with.
type repositoryPlan struct {
	Ref           string
	Name          string
	ConnectionRef string
	// Adopted is a Repository that exists already (an import or shared
	// monorepo): the project never deletes it.
	Adopted       bool
	Branch        string
	Path          string
	IncludePaths  []string
	WorkflowFile  string
	PackagePrefix string
	PublishMode   string
	BaseBranch    string
}

func (p repositoryPlan) binding() *appsv1alpha1.ProjectRepositoryBinding {
	if p.Ref == "" {
		return nil
	}
	b := &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: p.Ref,
		Name:          p.Name,
		ConnectionRef: p.ConnectionRef,
		Adopted:       p.Adopted,
		Branch:        p.Branch,
		IncludePaths:  p.IncludePaths,
		WorkflowFile:  p.WorkflowFile,
		PackagePrefix: p.PackagePrefix,
		PublishMode:   p.PublishMode,
		BaseBranch:    p.BaseBranch,
	}
	if p.Path != "" {
		b.Path = p.Path
	}
	return b
}

func getObject(ctx context.Context, reader client.Reader, gvk schema.GroupVersionKind, name string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func listObjects(ctx context.Context, reader client.Reader, gvk schema.GroupVersionKind, opts ...client.ListOption) (*unstructured.UnstructuredList, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	if err := reader.List(ctx, list, opts...); err != nil {
		return nil, err
	}
	return list, nil
}

// codeRequestError is err of a read of the code add-on's kinds, as the
// caller learns it: a workspace that does not serve them is one without the
// code add-on.
func codeRequestError(op string, err error) error {
	if err == nil {
		return nil
	}
	if codeKindMissing(err) {
		return verbs.BadRequest("enable the code add-on to connect a Git repository")
	}
	return fmt.Errorf("%s: %w", op, err)
}

// codeKindMissing is a read of a kind the workspace does not serve.
func codeKindMissing(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "server could not find the requested resource") ||
		strings.Contains(msg, "the server doesn't have a resource type") ||
		strings.Contains(msg, "no matches for kind")
}

// planRepository plans a new Repository. With exact the name is the
// caller's and is used as it is or refused; otherwise a derived name is
// suffixed until it is free.
func planRepository(ctx context.Context, c client.Client, connection, name, displayName string, exact bool) (repositoryPlan, error) {
	connectionRef, err := selectConnection(ctx, c, connection)
	if err != nil {
		return repositoryPlan{}, err
	}
	repoName, err := repositoryName(ctx, c, name, displayName, exact)
	if err != nil {
		return repositoryPlan{}, err
	}
	return repositoryPlan{Ref: repoName, Name: repoName, ConnectionRef: connectionRef}, nil
}

// adoptRepository plans binding a Project to an existing Repository. Under N:1
// monorepo support, multiple Projects may share the same Repository as long as
// their (branch, path) bindings do not overlap (checked in create).
func adoptRepository(ctx context.Context, c client.Client, ref string) (repositoryPlan, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return repositoryPlan{}, verbs.BadRequest("existingRepositoryRef is empty")
	}
	repo, err := getObject(ctx, c, bindings.RepositoryGVK, ref)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return repositoryPlan{}, verbs.BadRequest("Code repository %q not found", ref)
		}
		return repositoryPlan{}, codeRequestError("get Code repository", err)
	}
	name, _, _ := unstructured.NestedString(repo.Object, "spec", "name")
	connectionRef, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef")
	if strings.TrimSpace(connectionRef) == "" {
		return repositoryPlan{}, verbs.BadRequest("Code repository %q has no connectionRef", ref)
	}
	if strings.TrimSpace(name) == "" {
		name = ref
	}
	return repositoryPlan{Ref: ref, Name: strings.TrimSpace(name), ConnectionRef: strings.TrimSpace(connectionRef), Adopted: true}, nil
}

// createReadinessView is create-readiness.
type createReadinessView struct {
	GitConnection gitConnectionReadiness `json:"gitConnection"`
}

type gitConnectionReadiness struct {
	Ready         bool   `json:"ready"`
	Status        string `json:"status"`
	ConnectionRef string `json:"connectionRef,omitempty"`
	Message       string `json:"message,omitempty"`
}

// gitConnection is whether the workspace has a validated git Connection a
// new project's Repository can be created with: the first, by name, or why
// there is none.
func gitConnection(ctx context.Context, c client.Client) (gitConnectionReadiness, error) {
	list, err := listObjects(ctx, c, connectionGVK)
	if err != nil {
		if codeKindMissing(err) {
			return gitConnectionReadiness{Status: gitProviderMissing, Message: "Enable the code add-on to connect Git"}, nil
		}
		return gitConnectionReadiness{}, fmt.Errorf("list Code connections: %w", err)
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].GetName() < list.Items[j].GetName() })
	for i := range list.Items {
		if conditionTrue(&list.Items[i], conditionValidated) {
			return gitConnectionReadiness{Ready: true, Status: gitReady, ConnectionRef: list.Items[i].GetName()}, nil
		}
	}
	if len(list.Items) == 0 {
		return gitConnectionReadiness{Status: gitConnectionMissing, Message: "Connect Git to keep an external copy of your project source"}, nil
	}
	var failure *gitConnectionReadiness
	pending := false
	for i := range list.Items {
		status, reason, message, found := condition(&list.Items[i], conditionValidated)
		observed, hasObserved, _ := unstructured.NestedInt64(list.Items[i].Object, "status", "observedGeneration")
		if !found || status != string(metav1.ConditionFalse) || !hasObserved || observed < list.Items[i].GetGeneration() {
			pending = true
			continue
		}
		switch reason {
		case "ProviderNotFound", "ValidationFailed":
			if failure == nil {
				if strings.TrimSpace(message) == "" {
					message = "The Git connection could not be validated. Review its credential and try again."
				}
				failure = &gitConnectionReadiness{Status: gitFailed, ConnectionRef: list.Items[i].GetName(), Message: message}
			}
		default:
			pending = true
		}
	}
	if failure != nil && !pending {
		return *failure, nil
	}
	return gitConnectionReadiness{Status: gitValidating, Message: "Your Git connection is still validating"}, nil
}

// selectConnection is the Connection a new Repository is created with: the
// one asked for, which must be validated, else the workspace's first
// validated one.
func selectConnection(ctx context.Context, c client.Client, requested string) (string, error) {
	if requested != "" {
		conn, err := getObject(ctx, c, connectionGVK, requested)
		if err != nil {
			return "", codeRequestError("get Code connection", err)
		}
		if !conditionTrue(conn, conditionValidated) {
			return "", verbs.BadRequest("Code connection %q is not validated yet", requested)
		}
		return requested, nil
	}
	readiness, err := gitConnection(ctx, c)
	if err != nil {
		return "", err
	}
	if readiness.Ready {
		return readiness.ConnectionRef, nil
	}
	return "", verbs.BadRequest("%s", readiness.Message)
}

// repositoryName is the name of a new Repository. A derived name is
// suffixed while one of that name exists. An exact name, the caller's own,
// never is: a Repository of that name (often one a deleted project left,
// since deletion keeps repositories) is a conflict to resolve by importing
// it or choosing another.
func repositoryName(ctx context.Context, c client.Client, requested, displayName string, exact bool) (string, error) {
	base := slugify(requested)
	if base == "" {
		base = slugify(displayName)
	}
	if base == "" {
		base = "app"
	}
	exists := func(name string) (bool, error) {
		_, err := getObject(ctx, c, bindings.RepositoryGVK, name)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, codeRequestError("get Code repository", err)
		}
		return true, nil
	}
	if exact {
		taken, err := exists(base)
		if err != nil {
			return "", err
		}
		if taken {
			return "", conflict("a code Repository named %q already exists (possibly left by a deleted project); adopt it with existingRepositoryRef or choose another name", base)
		}
		return base, nil
	}
	for i := 0; i < 5; i++ {
		name := base
		if i > 0 {
			name = withSuffix(base, uuid.NewString()[:6])
		}
		taken, err := exists(name)
		if err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return withSuffix(base, uuid.NewString()[:8]), nil
}

// withSuffix is base-suffix as a DNS label.
func withSuffix(base, suffix string) string {
	suffix = slugify(suffix)
	if suffix == "" {
		suffix = uuid.NewString()[:6]
	}
	maxBase := max(63-len(suffix)-1, 1)
	if len(base) > maxBase {
		base = strings.Trim(base[:maxBase], "-")
	}
	if base == "" {
		base = "app"
	}
	return base + "-" + suffix
}

// repositoryView is a project's Repository, as the view shows it.
type repositoryView struct {
	CanRetryCreation bool                   `json:"canRetryCreation,omitempty"`
	Ref              string                 `json:"ref"`
	Name             string                 `json:"name,omitempty"`
	ConnectionRef    string                 `json:"connectionRef,omitempty"`
	HTMLURL          string                 `json:"htmlURL,omitempty"`
	Branch           string                 `json:"branch,omitempty"`
	Path             string                 `json:"path,omitempty"`
	IncludePaths     []string               `json:"includePaths,omitempty"`
	WorkflowFile     string                 `json:"workflowFile,omitempty"`
	PackagePrefix    string                 `json:"packagePrefix,omitempty"`
	PublishMode      string                 `json:"publishMode,omitempty"`
	BaseBranch       string                 `json:"baseBranch,omitempty"`
	Status           string                 `json:"status,omitempty"`
	Message          string                 `json:"message,omitempty"`
	Ready            bool                   `json:"ready,omitempty"`
	Commits          []repositoryCommitView `json:"commits,omitempty"`
	CommitsError     string                 `json:"commitsError,omitempty"`
}

type repositoryCommitView struct {
	Name        string     `json:"name"`
	Phase       string     `json:"phase,omitempty"`
	Branch      string     `json:"branch,omitempty"`
	CommitSHA   string     `json:"commitSHA,omitempty"`
	CommitURL   string     `json:"commitURL,omitempty"`
	Message     string     `json:"message,omitempty"`
	FileCount   int64      `json:"fileCount,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

// projectRepository reads a project's Repository, its Connection and its
// commit history (scoped to the Project's closure when available).
func projectRepository(ctx context.Context, c client.Reader, p *appsv1alpha1.Project) *repositoryView {
	return projectRepositoryWithHistory(ctx, c, "", nil, p)
}

func projectRepositoryWithHistory(ctx context.Context, c client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project) *repositoryView {
	binding := p.Spec.Repository
	if binding == nil || strings.TrimSpace(binding.RepositoryRef) == "" {
		return nil
	}
	ref := strings.TrimSpace(binding.RepositoryRef)
	subPath := projectPathOf(p)
	view := &repositoryView{
		Ref:           ref,
		Name:          strings.TrimSpace(binding.Name),
		ConnectionRef: strings.TrimSpace(binding.ConnectionRef),
		Branch:        strings.TrimSpace(binding.Branch),
		Path:          subPath,
		IncludePaths:  append([]string(nil), binding.IncludePaths...),
		WorkflowFile:  strings.TrimSpace(binding.WorkflowFile),
		PackagePrefix: strings.TrimSpace(binding.PackagePrefix),
		PublishMode:   strings.TrimSpace(binding.PublishMode),
		BaseBranch:    strings.TrimSpace(binding.BaseBranch),
		Status:        repositoryProvisioning,
	}
	repo, err := getObject(ctx, c, bindings.RepositoryGVK, ref)
	if err != nil {
		if apierrors.IsNotFound(err) {
			if repositoryAwaitingCreation(p, time.Now()) {
				view.Message = fmt.Sprintf("Creating repository %q.", ref)
				return view
			}
			view.Status = repositoryMissing
			view.Message = fmt.Sprintf("Repository resource %q no longer exists.", ref)
			return view
		}
		view.Status = repositoryUnavailable
		view.Message = fmt.Sprintf("Could not read repository resource %q.", ref)
		return view
	}
	if name, _, _ := unstructured.NestedString(repo.Object, "spec", "name"); name != "" {
		view.Name = name
	}
	if connection, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef"); connection != "" {
		view.ConnectionRef = connection
	}
	view.CanRetryCreation = repositoryCreationRetryable(p, repo)
	view.HTMLURL, _, _ = unstructured.NestedString(repo.Object, "status", "htmlURL")
	if view.ConnectionRef == "" {
		view.Status = repositoryConnectionMissing
		view.Message = fmt.Sprintf("Repository resource %q does not reference a Code connection.", ref)
		return view
	}
	if _, err := getObject(ctx, c, connectionGVK, view.ConnectionRef); err != nil {
		if apierrors.IsNotFound(err) {
			view.Status = repositoryConnectionMissing
			view.Message = fmt.Sprintf("Connection resource %q no longer exists.", view.ConnectionRef)
			return view
		}
		view.Status = repositoryUnavailable
		view.Message = fmt.Sprintf("Could not read connection resource %q.", view.ConnectionRef)
		return view
	}
	readyStatus, _, readyMessage, readyFound := condition(repo, conditionReady)
	view.Ready = readyStatus == string(metav1.ConditionTrue)
	if view.Ready {
		view.Status = repositoryReady
	} else if readyFound && readyStatus == string(metav1.ConditionFalse) {
		view.Status = repositoryFailed
		view.Message = strings.TrimSpace(readyMessage)
		if view.Message == "" {
			view.Message = fmt.Sprintf("Repository resource %q failed to reconcile.", ref)
		}
	}
	if attempts, _ := strconv.Atoi(p.Annotations[bindings.RepositoryNameAttemptsAnnotation]); view.CanRetryCreation && attempts >= bindings.MaxRepositoryNameAttempts {
		view.Message = repositoryNameLimitMessage
	}
	commits, err := projectCommits(ctx, c, cluster, history, p)
	if err != nil {
		view.CommitsError = "Git commit history is temporarily unavailable."
	}
	view.Commits = commits
	return view
}

// projectCommits returns path-scoped commits for p, preferring the git-backed
// SourceWorkspace HistoryReader when available and falling back to
// RepositoryCommit CRs filtered by branch and closure.
func projectCommits(ctx context.Context, c client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project) ([]repositoryCommitView, error) {
	ref := linkedRepository(p)
	if ref == "" {
		return nil, nil
	}
	closure := projectClosureOf(p)
	if history != nil {
		if swScope, sw, ok := sourceWorkspaceScope(ctx, c, cluster, p); ok {
			if head, headErr := history.HeadCommit(ctx, swScope); headErr == nil && strings.TrimSpace(head) != "" {
				gitCommits, err := history.Log(ctx, swScope, workspace.LogOptions{
					ClosurePaths: closure.Patterns(),
					Limit:        repositoryCommitViewMaxItems,
				})
				if err == nil {
					out := make([]repositoryCommitView, 0, len(gitCommits))
					branch := projectBranchOf(p)
					if branch == "" && sw != nil {
						branch = strings.TrimSpace(sw.Spec.Branch)
					}
					for _, gc := range gitCommits {
						created := gc.AuthoredAt
						var completed *time.Time
						if !gc.AuthoredAt.IsZero() {
							t := gc.AuthoredAt
							completed = &t
						}
						out = append(out, repositoryCommitView{
							Name:        gc.ShortSHA,
							Phase:       "Succeeded",
							Branch:      branch,
							CommitSHA:   gc.SHA,
							Message:     gc.Subject,
							FileCount:   int64(len(gc.Paths)),
							CreatedAt:   created,
							CompletedAt: completed,
						})
					}
					return out, nil
				}
			}
		}
	}
	return repositoryCommitsForClosure(ctx, c, ref, projectBranchOf(p), closure.spec())
}

// repositoryCommitsForClosure returns RepositoryCommit CRs for ref filtered by
// branch and closure, newest first.
func repositoryCommitsForClosure(ctx context.Context, c client.Reader, ref, branch string, closure workspace.ClosureSpec) ([]repositoryCommitView, error) {
	if strings.TrimSpace(ref) == "" {
		return nil, nil
	}
	items, err := buildrun.ListCommitsForClosure(ctx, c, ref, branch, closure)
	if err != nil {
		return nil, err
	}
	commits := make([]repositoryCommitView, 0, len(items))
	for i := range items {
		commits = append(commits, commitView(&items[i]))
	}
	if len(commits) > repositoryCommitViewMaxItems {
		commits = commits[:repositoryCommitViewMaxItems]
	}
	return commits, nil
}

// repositoryAwaitingCreation is a missing Repository the reconciler is
// still to create: not adopted, with a Connection, and a project the
// reconciler has not seen yet or that is younger than the grace.
func repositoryAwaitingCreation(p *appsv1alpha1.Project, now time.Time) bool {
	if p == nil || p.Spec.Repository == nil || p.DeletionTimestamp != nil {
		return false
	}
	binding := p.Spec.Repository
	if binding.Adopted || strings.TrimSpace(binding.ConnectionRef) == "" {
		return false
	}
	if !slices.Contains(p.Finalizers, appsv1alpha1.ProjectFinalizer) {
		return true
	}
	created := p.CreationTimestamp.Time
	return !created.IsZero() && now.Sub(created) < repositoryCreationGrace
}

// repositoryCreationRetryable is the project's own create-only Repository
// the code add-on could not create because its name is taken on the git
// host: set-repository may point the project at a new one. The old one and
// its remote are kept: without a recorded remote there is nothing safe to
// delete.
func repositoryCreationRetryable(p *appsv1alpha1.Project, repo *unstructured.Unstructured) bool {
	b := p.Spec.Repository
	if b == nil || b.Adopted || p.GetDeletionTimestamp() != nil || p.UID == "" || repo == nil || repo.GetDeletionTimestamp() != nil || repo.GetName() != b.RepositoryRef {
		return false
	}
	if repo.GetAnnotations()[bindings.RepositoryCreateOnlyAnnotation] != "true" {
		return false
	}
	if uid := repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation]; uid != "" && uid != string(p.UID) {
		return false
	}
	id, _, _ := unstructured.NestedString(repo.Object, "status", "repoID")
	connection, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef")
	generation, _, _ := unstructured.NestedInt64(repo.Object, "status", "observedGeneration")
	status, reason, _, found := condition(repo, conditionReady)
	return id == "" && connection == b.ConnectionRef && generation == repo.GetGeneration() && found && status == "False" && reason == "RepositoryIdentityConflict"
}

func commitView(obj *unstructured.Unstructured) repositoryCommitView {
	view := repositoryCommitView{Name: obj.GetName(), CreatedAt: obj.GetCreationTimestamp().Time}
	view.Phase, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	view.Branch, _, _ = unstructured.NestedString(obj.Object, "status", "branch")
	view.CommitSHA, _, _ = unstructured.NestedString(obj.Object, "status", "commitSHA")
	view.CommitURL, _, _ = unstructured.NestedString(obj.Object, "status", "commitURL")
	view.CommitURL = safeExternalURL(view.CommitURL)
	view.Message, _, _ = unstructured.NestedString(obj.Object, "spec", "message")
	if count, ok, _ := unstructured.NestedInt64(obj.Object, "status", "source", "fileCount"); ok {
		view.FileCount = count
	} else if files, ok, _ := unstructured.NestedSlice(obj.Object, "status", "files"); ok {
		view.FileCount = int64(len(files))
	}
	if completed, ok, _ := unstructured.NestedString(obj.Object, "status", "completedAt"); ok && completed != "" {
		if t, err := time.Parse(time.RFC3339, completed); err == nil {
			view.CompletedAt = &t
		}
	}
	return view
}

func conditionTrue(obj *unstructured.Unstructured, conditionType string) bool {
	status, _, _, found := condition(obj, conditionType)
	return found && status == string(metav1.ConditionTrue)
}

func condition(obj *unstructured.Unstructured, conditionType string) (status, reason, message string, found bool) {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != conditionType {
			continue
		}
		status, _ = cond["status"].(string)
		reason, _ = cond["reason"].(string)
		message, _ = cond["message"].(string)
		return status, reason, message, true
	}
	return "", "", "", false
}

// createReadiness is GET studios/{studio}/create-readiness.
func (s *Server) createReadiness(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	readiness, err := gitConnection(r.Context(), call.Workspace.Client)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, createReadinessView{GitConnection: readiness})
}

// importRepositoryView is a Repository a new project may be imported from or
// shared with (N:1 monorepo support).
type importRepositoryView struct {
	Ref           string                   `json:"ref"`
	Name          string                   `json:"name,omitempty"`
	ConnectionRef string                   `json:"connectionRef,omitempty"`
	HTMLURL       string                   `json:"htmlURL,omitempty"`
	DefaultBranch string                   `json:"defaultBranch,omitempty"`
	ProjectCount  int                      `json:"projectCount"`
	Projects      []existingProjectSummary `json:"projects,omitempty"`
}

// importRepositories is GET studios/{studio}/import-repositories: all
// Repositories in the workspace (N:1 monorepo Projects may share an existing
// Repository on non-overlapping paths), annotated with Projects already using each.
func (s *Server) importRepositories(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if s.opts.Reviewer == nil {
		verbs.WriteError(w, r, call, unavailable("the add-on cannot check access to repositories"))
		return
	}
	allowed, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
		Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories", Verb: "list",
	})
	if err != nil {
		verbs.WriteError(w, r, call, unavailable("could not check access to repositories"))
		return
	}
	if !allowed {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusForbidden, "Forbidden", "you do not have permission to list Repositories"))
		return
	}
	list, err := listObjects(ctx, call.Workspace.Client, bindings.RepositoryGVK)
	if err != nil {
		verbs.WriteError(w, r, call, codeRequestError("list Code repositories", err))
		return
	}
	projList := &appsv1alpha1.ProjectList{}
	if err := call.Workspace.Client.List(ctx, projList); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	projectsByRepo := map[string][]existingProjectSummary{}
	for i := range projList.Items {
		p := &projList.Items[i]
		if p.DeletionTimestamp != nil || p.Spec.Repository == nil {
			continue
		}
		ref := strings.TrimSpace(p.Spec.Repository.RepositoryRef)
		if ref == "" {
			continue
		}
		projectsByRepo[ref] = append(projectsByRepo[ref], existingProjectSummary{
			Name:        p.Name,
			DisplayName: p.Spec.DisplayName,
			Path:        projectPathOf(p),
			Branch:      strings.TrimSpace(p.Spec.Repository.Branch),
		})
	}
	out := make([]importRepositoryView, 0, len(list.Items))
	for i := range list.Items {
		repo := &list.Items[i]
		ref := repo.GetName()
		view := importRepositoryView{Ref: ref}
		view.Name, _, _ = unstructured.NestedString(repo.Object, "spec", "name")
		view.ConnectionRef, _, _ = unstructured.NestedString(repo.Object, "spec", "connectionRef")
		view.HTMLURL, _, _ = unstructured.NestedString(repo.Object, "status", "htmlURL")
		for _, field := range [][]string{{"status", "defaultBranch"}, {"spec", "defaultBranch"}} {
			if val, _, _ := unstructured.NestedString(repo.Object, field...); strings.TrimSpace(val) != "" {
				view.DefaultBranch = strings.TrimSpace(val)
				break
			}
		}
		if used := projectsByRepo[ref]; len(used) > 0 {
			sort.Slice(used, func(a, b int) bool { return used[a].Name < used[b].Name })
			view.Projects = used
			view.ProjectCount = len(used)
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	verbs.WriteResult(w, r, call, map[string]any{"repositories": out})
}

type setRepositoryRequest struct {
	ConnectionRef      string `json:"connectionRef"`
	RetryRepositoryRef string `json:"retryRepositoryRef,omitempty"`
	ProjectUID         string `json:"projectUID,omitempty"`
}

// setRepository is POST projects/{project}/set-repository: the person asks
// for a private Repository, created with the Connection named, and for the
// project's working copy to be its first commit. The reconciler creates it
// and commits; this records the intent. A retry points a project whose
// Repository name was taken on the git host at a new one.
func (s *Server) setRepository(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req setRepositoryRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	req.ConnectionRef = strings.TrimSpace(req.ConnectionRef)
	if req.ConnectionRef == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("connectionRef is required"))
		return
	}
	ctx, c := r.Context(), call.Workspace.Client
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	retry := req.RetryRepositoryRef != ""
	if retry {
		if req.ProjectUID == "" || req.ProjectUID != string(p.UID) || p.Spec.Repository == nil ||
			p.Spec.Repository.RepositoryRef != req.RetryRepositoryRef || p.Spec.Repository.ConnectionRef != req.ConnectionRef {
			verbs.WriteError(w, r, call, conflict("Project Git setup changed; refresh before retrying."))
			return
		}
		repo, err := getObject(ctx, c, bindings.RepositoryGVK, req.RetryRepositoryRef)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if !repositoryCreationRetryable(p, repo) {
			verbs.WriteError(w, r, call, conflict("Only an unconfirmed repository creation can be retried with a new name."))
			return
		}
	}
	if p.Spec.Repository != nil && !retry {
		if p.Spec.Repository.ConnectionRef != req.ConnectionRef || p.Spec.Repository.Adopted {
			verbs.WriteError(w, r, call, conflict("This project already has a repository; it cannot be replaced here."))
			return
		}
	} else {
		previous := ""
		if retry {
			previous = p.Spec.Repository.RepositoryRef
		}
		// A fresh name across workspaces and project incarnations; the code
		// add-on also refuses to take over a remote of that name.
		plan, err := planRepository(ctx, c, req.ConnectionRef, withSuffix(p.Name, uuid.NewString()[:8]), p.Spec.DisplayName, false)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if retry && p.Spec.Repository != nil {
			plan.Branch = p.Spec.Repository.Branch
			plan.Path = p.Spec.Repository.Path
			plan.IncludePaths = append([]string(nil), p.Spec.Repository.IncludePaths...)
			plan.WorkflowFile = p.Spec.Repository.WorkflowFile
			plan.PackagePrefix = p.Spec.Repository.PackagePrefix
			plan.PublishMode = p.Spec.Repository.PublishMode
			plan.BaseBranch = p.Spec.Repository.BaseBranch
		}
		p.Spec.Repository = plan.binding()
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		// A person's retry starts a new budget of automatic renames.
		delete(p.Annotations, bindings.RepositoryNameAttemptsAnnotation)
		p.Annotations[bindings.InitializeRepositoryAnnotation] = plan.Ref
		if previous != "" && previous != plan.Ref {
			p.Annotations[bindings.SupersededRepositoryAnnotation] = previous
		}
	}
	// Even an idempotent request is a write, under the version read.
	if err := c.Update(ctx, p); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, s.projectView(ctx, call, p))
}
