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
	"net/http"
	"net/url"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// projectView is a project as the console shows it: the Project, joined with
// its Repository and commit history and its working copy's source revision.
// It is a verb, not a read of the Project, because the join is what no one
// object carries.
type projectView struct {
	CommitBlock *workspace.CommitBlock `json:"commitBlock,omitempty"`
	Name        string                 `json:"name"`
	// UID is the project's incarnation: a name is reused after a deletion,
	// so a change is never keyed on the name alone.
	UID string `json:"uid"`
	// Deleting is set from the deletion timestamp, not a phase the
	// reconciler writes later.
	Deleting              bool                                 `json:"deleting"`
	DisplayName           string                               `json:"displayName"`
	Description           string                               `json:"description,omitempty"`
	Phase                 string                               `json:"phase,omitempty"`
	Template              string                               `json:"template,omitempty"`
	Repository            *repositoryView                      `json:"repository,omitempty"`
	SourceWorkspaceRef    string                               `json:"sourceWorkspaceRef,omitempty"`
	SourceWorkspace       *sourceWorkspaceView                 `json:"sourceWorkspace,omitempty"`
	Development           *appsv1alpha1.ProjectDevelopmentSpec `json:"development,omitempty"`
	Memory                appsv1alpha1.ProjectMemory           `json:"memory,omitempty"`
	Sharing               appsv1alpha1.ProjectSharingSpec      `json:"sharing,omitempty"`
	Environments          []environmentView                    `json:"environments,omitempty"`
	CreatedAt             time.Time                            `json:"createdAt"`
	UpdatedAt             *time.Time                           `json:"updatedAt,omitempty"`
	LastSourceChange      *workspace.SourceChange              `json:"lastSourceChange,omitempty"`
	LastPreviewCheckpoint *workspace.SourceChange              `json:"lastPreviewCheckpoint,omitempty"`
	SourceRevision        uint64                               `json:"sourceRevision,omitempty"`
	Thumbnail             *thumbnail.View                      `json:"thumbnail,omitempty"`
	DevelopmentAddon      *developmentAddonView                `json:"developmentAddon,omitempty"`
	// Setup is where the project's source and sandbox stand, from its
	// conditions: ok, waiting (a step under way) or failed (one a person has
	// to look at), with a line that says which.
	Setup setupView `json:"setup"`
}

// developmentAddonView summarizes an add-on Template project's development
// AddonRequest so the console can link straight to its bound add-on pages
// instead of waiting on a web preview.
type developmentAddonView struct {
	Request          string `json:"request"`
	DisplayName      string `json:"displayName"`
	Addon            string `json:"addon,omitempty"`
	Phase            string `json:"phase,omitempty"`
	Binding          string `json:"binding,omitempty"`
	Message          string `json:"message,omitempty"`
	Problem          string `json:"problem,omitempty"`
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
}

// setupView is projectView.Setup.
type setupView struct {
	State     string `json:"state"`
	Line      string `json:"line,omitempty"`
	Condition string `json:"condition,omitempty"`
}

const (
	setupOK      = "ok"
	setupWaiting = "waiting"
	setupFailed  = "failed"
)

// setupPending are the reasons of a setup step that only waits.
var setupPending = map[string]bool{seedPendingReason: true, "WaitingForSandbox": true}

// setupOf is the setup of p (the portal's projectSetup reads the same
// conditions): the first failed step, else the first one under way.
func setupOf(p *appsv1alpha1.Project) setupView {
	steps := []string{appsv1alpha1.ProjectConditionRepositoryClaimed, appsv1alpha1.ProjectConditionSourceSeeded, appsv1alpha1.ProjectConditionDevelopmentSynced}
	var waiting *setupView
	for _, t := range steps {
		c := apimeta.FindStatusCondition(p.Status.Conditions, t)
		if c == nil || c.Status != metav1.ConditionFalse || c.ObservedGeneration < p.Generation {
			continue
		}
		if setupPending[c.Reason] {
			if waiting == nil {
				waiting = &setupView{State: setupWaiting, Line: c.Message, Condition: t}
			}
			continue
		}
		return setupView{State: setupFailed, Line: c.Message, Condition: t}
	}
	if waiting != nil {
		return *waiting
	}
	if c := apimeta.FindStatusCondition(p.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded); c == nil && p.Generation > 0 {
		// A project the reconciler has not seeded yet.
		return setupView{State: setupWaiting, Line: "The project's source is being set up", Condition: appsv1alpha1.ProjectConditionSourceSeeded}
	}
	return setupView{State: setupOK}
}

type environmentView struct {
	Name     string        `json:"name"`
	Mode     string        `json:"mode,omitempty"`
	Phase    string        `json:"phase,omitempty"`
	Bindings []bindingView `json:"bindings,omitempty"`
}

type bindingView struct {
	Name           string                                         `json:"name"`
	Provider       string                                         `json:"provider,omitempty"`
	Kind           appsv1alpha1.ProjectBindingKind                `json:"kind,omitempty"`
	ResourceRef    *appsv1alpha1.ProjectProviderResourceReference `json:"resourceRef,omitempty"`
	AllowedActions []appsv1alpha1.ProjectProviderActionSpec       `json:"allowedActions,omitempty"`
	Phase          string                                         `json:"phase,omitempty"`
	URL            string                                         `json:"url,omitempty"`
	PreviewURL     string                                         `json:"previewURL,omitempty"`
	Outputs        map[string]string                              `json:"outputs,omitempty"`
}

// view is GET projects/{project}/view.
func (s *Server) view(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, s.projectView(r.Context(), call, p))
}

// sourceWorkspaceView summarizes the Project's shared git-backed SourceWorkspace.
type sourceWorkspaceView struct {
	Name              string   `json:"name"`
	Branch            string   `json:"branch,omitempty"`
	Phase             string   `json:"phase,omitempty"`
	Synced            bool     `json:"synced"`
	SyncConflict      bool     `json:"syncConflict,omitempty"`
	ConflictPaths     []string `json:"conflictPaths,omitempty"`
	HeadCommitSHA     string   `json:"headCommitSHA,omitempty"`
	UpstreamCommitSHA string   `json:"upstreamCommitSHA,omitempty"`
	UncommittedPaths  []string `json:"uncommittedPaths,omitempty"`
	PullRequestRef    string   `json:"pullRequestRef,omitempty"`
	PullRequestURL    string   `json:"pullRequestURL,omitempty"`
	AttachedProjects  []string `json:"attachedProjects,omitempty"`
}

func safeExternalURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return raw
}

func sourceWorkspaceViewOf(ctx context.Context, r client.Reader, cluster string, p *appsv1alpha1.Project) (string, *sourceWorkspaceView) {
	ref := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	_, sw, ok := sourceWorkspaceScope(ctx, r, cluster, p)
	if !ok || sw == nil {
		return ref, nil
	}
	if ref == "" {
		ref = sw.Name
	}
	syncedCond := apimeta.FindStatusCondition(sw.Status.Conditions, appsv1alpha1.SourceWorkspaceConditionSynced)
	conflictCond := apimeta.FindStatusCondition(sw.Status.Conditions, appsv1alpha1.SourceWorkspaceConditionSyncConflict)
	synced := syncedCond != nil && syncedCond.Status == metav1.ConditionTrue
	syncConflict := (conflictCond != nil && conflictCond.Status == metav1.ConditionTrue) || sw.Status.Phase == appsv1alpha1.SourceWorkspacePhaseConflict || len(sw.Status.ConflictPaths) > 0
	return ref, &sourceWorkspaceView{
		Name:              sw.Name,
		Branch:            sw.Spec.Branch,
		Phase:             sw.Status.Phase,
		Synced:            synced,
		SyncConflict:      syncConflict,
		ConflictPaths:     append([]string(nil), sw.Status.ConflictPaths...),
		HeadCommitSHA:     sw.Status.HeadCommitSHA,
		UpstreamCommitSHA: sw.Status.UpstreamCommitSHA,
		UncommittedPaths:  append([]string(nil), sw.Status.UncommittedPaths...),
		PullRequestRef:    sw.Status.PullRequestRef,
		PullRequestURL:    safeExternalURL(sw.Status.PullRequestURL),
		AttachedProjects:  append([]string(nil), sw.Status.AttachedProjects...),
	}
}

// projectView joins p with its Repository, its SourceWorkspace, its thumbnail
// and, when this replica has the working copy, its source state.
func (s *Server) projectView(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) projectView {
	swRef, swView := sourceWorkspaceViewOf(ctx, call.Workspace.Client, call.Cluster, p)
	view := projectView{
		Name:               p.Name,
		UID:                string(p.UID),
		Deleting:           p.DeletionTimestamp != nil,
		DisplayName:        p.Spec.DisplayName,
		Description:        p.Spec.Description,
		Phase:              p.Status.Phase,
		Repository:         projectRepositoryWithHistory(ctx, call.Workspace.Client, call.Cluster, s.opts.History, p),
		SourceWorkspaceRef: swRef,
		SourceWorkspace:    swView,
		Development:        p.Spec.Development.DeepCopy(),
		Memory:             p.Spec.Memory,
		Sharing:            effectiveSharing(p.Spec.Sharing),
		Environments:       environmentViews(p),
		CreatedAt:          p.CreationTimestamp.Time,
		Setup:              setupOf(p),
	}
	if ws := p.Status.Workspace; ws != nil && ws.PendingCommit != nil && ws.PendingCommit.BlockedReason != "" {
		view.CommitBlock = &workspace.CommitBlock{RequestID: ws.PendingCommit.RequestID, Reason: ws.PendingCommit.BlockedReason, Message: ws.PendingCommit.BlockedMessage}
	}
	if p.Spec.Template != nil {
		view.Template = strings.TrimSpace(p.Spec.Template.Name)
	}
	if p.Status.UpdatedAt != nil {
		t := p.Status.UpdatedAt.Time
		view.UpdatedAt = &t
	}
	if s.opts.Files != nil {
		ctx := withLedger(ctx, call.Workspace.Client)
		if state, err := s.opts.Files.SourceState(ctx, scopeOf(ctx, call, p)); err == nil {
			view.CommitBlock = state.CommitBlock
			view.SourceRevision = state.SourceRevision
			view.LastSourceChange = state.LastSourceChange
			view.LastPreviewCheckpoint = state.LastPreviewCheckpoint
		}
	}
	// Add-on projects serve native Console pages rather than a web preview,
	// so summarize the development AddonRequest and skip preview thumbnails.
	view.DevelopmentAddon = s.developmentAddonOf(ctx, call.Cluster, call.Workspace.Client, p)
	if view.DevelopmentAddon == nil {
		// A thumbnail older than the preview's checkpoint is taken again; the
		// stored one is reported meanwhile.
		view.Thumbnail = s.opts.Thumbnails.View(ctx, call, p, view.LastPreviewCheckpoint)
	}
	return view
}

func (s *Server) isAddonTemplate(ctx context.Context, cluster string, r client.Reader, templateName string) bool {
	key := cluster + "\x00" + templateName
	if s.addonTemplateCache != nil {
		if cached, ok := s.addonTemplateCache.Get(key); ok {
			return cached.(bool)
		}
	}
	info, err := templateinfo.Read(ctx, r, templateName)
	if err != nil {
		return false
	}
	if s.addonTemplateCache != nil && ctx.Err() == nil {
		s.addonTemplateCache.Add(key, info.Addon, addonTemplateCacheTTL)
	}
	return info.Addon
}

func (s *Server) developmentAddonOf(ctx context.Context, cluster string, r client.Reader, p *appsv1alpha1.Project) *developmentAddonView {
	if r == nil || p == nil || p.Spec.Template == nil {
		return nil
	}
	templateName := strings.TrimSpace(p.Spec.Template.Name)
	if templateName == "" || !s.isAddonTemplate(ctx, cluster, r, templateName) {
		return nil
	}
	reqName := addonrequests.DevelopmentName(p.Name)
	view := &developmentAddonView{
		Request:          reqName,
		DisplayName:      addonrequests.DevelopmentDisplayName(p),
		Problem:          strings.TrimSpace(p.GetAnnotations()[addonrequests.DevelopmentAnnotation]),
		KubeconfigSecret: bindings.DevelopmentSecretFile(p, addonrequests.KubeconfigSlot),
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(extensionsv1alpha1.SchemeGroupVersion.WithKind("AddonRequest"))
	if err := r.Get(ctx, client.ObjectKey{Name: reqName}, obj); err != nil {
		return view
	}
	ar, err := addonrequests.Decode(obj)
	if err != nil || ar.Labels[bindings.ProjectLabel] != p.Name || addonrequests.Stage(ar) != addonrequests.StageDevelopment {
		return view
	}
	if name := strings.TrimSpace(ar.Spec.DisplayName); name != "" {
		view.DisplayName = name
	}
	view.Addon = strings.TrimSpace(ar.Status.Addon)
	if ar.DeletionTimestamp != nil {
		view.Phase = "Deleting"
	} else {
		view.Phase = strings.TrimSpace(ar.Status.Phase)
	}
	view.Binding = strings.TrimSpace(ar.Status.Binding)
	view.Message = strings.TrimSpace(ar.Status.Message)
	if ar.DeletionTimestamp != nil || ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
		view.Problem = addonrequests.Problem(ar)
	} else if view.Addon != "" {
		expected := addonrequests.KubeconfigSecret(ar)
		if view.KubeconfigSecret == expected {
			view.Problem = ""
		} else {
			view.Problem = "The development add-on kubeconfig is not wired into this project's sandbox yet; have a workspace admin retry requesting the development add-on."
		}
	} else {
		view.Problem = ""
		if view.Phase == "" {
			view.Phase = "Pending"
		}
		if view.Message == "" {
			view.Message = "Waiting for the hub to take up the development add-on request…"
		}
	}
	return view
}

// effectiveSharing is the sharing policy as it applies: an empty mode is
// private, and the preview is never "shared".
func effectiveSharing(sharing appsv1alpha1.ProjectSharingSpec) appsv1alpha1.ProjectSharingSpec {
	sharing.Preview.Mode = bindings.NormalizePreviewSharingMode(sharing.Preview.Mode)
	if sharing.Publishing.Mode == "" {
		sharing.Publishing.Mode = appsv1alpha1.ProjectSharingModePrivate
	}
	return sharing
}

func environmentViews(p *appsv1alpha1.Project) []environmentView {
	statusByName := map[string]appsv1alpha1.ProjectEnvironmentStatus{}
	for _, st := range p.Status.Environments {
		statusByName[st.Name] = st
	}
	views := make([]environmentView, 0, len(p.Spec.Environments))
	modeOf := func(modes ...appsv1alpha1.ProjectEnvironmentMode) string {
		for _, mode := range modes {
			if mode != "" {
				return string(mode)
			}
		}
		return string(appsv1alpha1.ProjectEnvironmentModeArtifact)
	}
	for _, spec := range p.Spec.Environments {
		st := statusByName[spec.Name]
		views = append(views, environmentView{
			Name:     spec.Name,
			Mode:     modeOf(spec.Mode, st.Mode),
			Phase:    st.Phase,
			Bindings: bindingViews(spec.Bindings, st.Bindings),
		})
		delete(statusByName, spec.Name)
	}
	for _, st := range statusByName {
		views = append(views, environmentView{Name: st.Name, Mode: modeOf(st.Mode), Phase: st.Phase, Bindings: bindingViews(nil, st.Bindings)})
	}
	return views
}

func bindingViews(specs []appsv1alpha1.ProjectProviderBindingSpec, statuses []appsv1alpha1.ProjectProviderBindingStatus) []bindingView {
	statusByName := map[string]appsv1alpha1.ProjectProviderBindingStatus{}
	for _, st := range statuses {
		statusByName[st.Name] = st
	}
	views := make([]bindingView, 0, len(specs)+len(statuses))
	for _, spec := range specs {
		st := statusByName[spec.Name]
		provider := st.Provider
		if strings.TrimSpace(provider) == "" {
			provider = spec.Provider
		}
		views = append(views, bindingView{
			Name: spec.Name, Provider: provider, Kind: spec.Kind, ResourceRef: spec.ResourceRef,
			AllowedActions: append([]appsv1alpha1.ProjectProviderActionSpec(nil), spec.AllowedActions...),
			Phase:          st.Phase, URL: st.URL, PreviewURL: st.PreviewURL, Outputs: st.Outputs,
		})
		delete(statusByName, spec.Name)
	}
	for _, st := range statusByName {
		views = append(views, bindingView{Name: st.Name, Provider: st.Provider, Phase: st.Phase, URL: st.URL, PreviewURL: st.PreviewURL, Outputs: st.Outputs})
	}
	return views
}
