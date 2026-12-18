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

// Package embed serves the projects/{name}/embed and
// studios/{name}/embeddable-projects verbs for embedding promoted Railgrid
// Projects in work-suite surfaces.
package embed

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/embedmanifest"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

const (
	instanceGroup     = "infrastructure.railgrid.ai"
	accessSubresource = "access"
)

// Reviewer asks kcp what a caller may do in a workspace (virtualworkspace.Reviewer).
type Reviewer interface {
	Allowed(ctx context.Context, cluster string, who user.Info, attr authorizationv1.ResourceAttributes) (bool, error)
}

// Options configures the embed verbs.
type Options struct {
	Reviewer Reviewer
}

// Server serves project embed resolution and workspace discovery verbs.
type Server struct {
	opts Options
}

// New constructs a Server for embed verbs.
func New(opts Options) *Server {
	return &Server{opts: opts}
}

// Table returns the embed verb routes on projects and studios.
func (s *Server) Table() verbs.Table {
	return verbs.Table{
		verbs.ProjectsResource: {
			"embed": verbs.Get(s.getProjectEmbed),
		},
		verbs.StudiosResource: {
			"embeddable-projects": verbs.Get(s.listEmbeddableProjects),
		},
	}
}

// ProjectEmbedResponse describes a Project's production embed target and
// caller-authorized manifest.
type ProjectEmbedResponse struct {
	ProjectName     string                 `json:"projectName"`
	ProjectUID      string                 `json:"projectUID"`
	DisplayName     string                 `json:"displayName"`
	Promoted        bool                   `json:"promoted"`
	Ready           bool                   `json:"ready"`
	AccessAllowed   bool                   `json:"accessAllowed"`
	AccessReason    string                 `json:"accessReason,omitempty"`
	URL             string                 `json:"url,omitempty"`
	Origin          string                 `json:"origin,omitempty"`
	PublishingMode  string                 `json:"publishingMode,omitempty"`
	ManifestVersion int                    `json:"manifestVersion,omitempty"`
	ManifestDigest  string                 `json:"manifestDigest,omitempty"`
	Widgets         []embedmanifest.Widget `json:"widgets,omitempty"`
}

// EmbeddableProjectItem summarizes one workspace Project for the embed picker.
type EmbeddableProjectItem struct {
	ProjectName     string                 `json:"projectName"`
	ProjectUID      string                 `json:"projectUID"`
	DisplayName     string                 `json:"displayName"`
	Promoted        bool                   `json:"promoted"`
	Ready           bool                   `json:"ready"`
	AccessAllowed   bool                   `json:"accessAllowed"`
	AccessReason    string                 `json:"accessReason,omitempty"`
	URL             string                 `json:"url,omitempty"`
	Origin          string                 `json:"origin,omitempty"`
	PublishingMode  string                 `json:"publishingMode,omitempty"`
	ManifestVersion int                    `json:"manifestVersion,omitempty"`
	WidgetCount     int                    `json:"widgetCount"`
	Widgets         []embedmanifest.Widget `json:"widgets,omitempty"`
}

// EmbeddableProjectsResponse lists caller-visible workspace Projects.
type EmbeddableProjectsResponse struct {
	Items []EmbeddableProjectItem `json:"items"`
}

func (s *Server) getProjectEmbed(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if expectedUID := strings.TrimSpace(r.URL.Query().Get("expectedUID")); expectedUID != "" && string(p.UID) != expectedUID {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "uid_mismatch", "project %q UID mismatch: got %q, want %q", p.Name, p.UID, expectedUID))
		return
	}
	resp, err := s.resolveProjectEmbed(ctx, call, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, resp)
}

func (s *Server) listEmbeddableProjects(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if s.opts.Reviewer == nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "authorization reviewer is not configured"))
		return
	}
	var list appsv1alpha1.ProjectList
	if err := call.Workspace.Client.List(ctx, &list); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	items := make([]EmbeddableProjectItem, 0, len(list.Items))
	for i := range list.Items {
		p := &list.Items[i]
		allowed, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
			Group:    appsv1alpha1.GroupName,
			Resource: "projects",
			Name:     p.Name,
			Verb:     "get",
		})
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if !allowed {
			continue
		}
		resolved, err := s.resolveProjectEmbed(ctx, call, p)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		items = append(items, EmbeddableProjectItem{
			ProjectName:     resolved.ProjectName,
			ProjectUID:      resolved.ProjectUID,
			DisplayName:     resolved.DisplayName,
			Promoted:        resolved.Promoted,
			Ready:           resolved.Ready,
			AccessAllowed:   resolved.AccessAllowed,
			AccessReason:    resolved.AccessReason,
			URL:             resolved.URL,
			Origin:          resolved.Origin,
			PublishingMode:  resolved.PublishingMode,
			ManifestVersion: resolved.ManifestVersion,
			WidgetCount:     len(resolved.Widgets),
			Widgets:         resolved.Widgets,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		di := strings.ToLower(items[i].DisplayName)
		dj := strings.ToLower(items[j].DisplayName)
		if di != dj {
			return di < dj
		}
		return items[i].ProjectName < items[j].ProjectName
	})
	verbs.WriteResult(w, r, call, EmbeddableProjectsResponse{Items: items})
}

func (s *Server) resolveProjectEmbed(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (ProjectEmbedResponse, error) {
	displayName := strings.TrimSpace(p.Spec.DisplayName)
	if displayName == "" {
		displayName = p.Name
	}
	resp := ProjectEmbedResponse{
		ProjectName: p.Name,
		ProjectUID:  string(p.UID),
		DisplayName: displayName,
	}
	prod := findProductionBinding(p)
	if prod == nil {
		resp.AccessReason = "not_promoted"
		return resp, nil
	}
	values, err := bindings.Values(*prod)
	if err != nil {
		return ProjectEmbedResponse{}, err
	}
	instanceName := bindings.ResourceName(p, *prod, values)
	if instanceName == "" {
		resp.AccessReason = "not_promoted"
		return resp, nil
	}
	resp.Promoted = true

	desiredAccess := productionDesiredAccess(p, values)
	allowed, reason := s.checkInstanceAccess(ctx, call, instanceName, desiredAccess)
	if !allowed {
		resp.AccessAllowed = false
		resp.AccessReason = reason
		// Fail closed: withhold ready/URL/origin/manifest when caller is not authorized.
		return resp, nil
	}

	instance := &unstructured.Unstructured{}
	instance.SetAPIVersion(prod.ResourceRef.APIVersion)
	instance.SetKind(prod.ResourceRef.Kind)
	err = call.Workspace.Client.Get(ctx, client.ObjectKey{Name: instanceName}, instance)
	if err != nil && !apierrors.IsNotFound(err) {
		return ProjectEmbedResponse{}, err
	}

	resp.AccessAllowed = true
	resp.PublishingMode = publishingModeLabel(p, desiredAccess)
	if err == nil {
		rawURL, _, _ := unstructured.NestedString(instance.Object, "status", "url")
		rawURL = strings.TrimRight(strings.TrimSpace(rawURL), "/")
		observedAccess, found, _ := unstructured.NestedString(instance.Object, "spec", "values", bindings.AccessField)
		if !found || observedAccess == "" {
			observedAccess = bindings.AccessPublic
		}
		if rawURL != "" && observedAccess == desiredAccess && instanceReady(instance) && !accessUnavailable(instance) {
			if origin := originOf(rawURL); origin != "" {
				resp.Ready = true
				resp.URL = rawURL
				resp.Origin = origin
			}
		}
	}

	if p.Spec.Embed != nil {
		m, digest, merr := embedmanifest.FromProjectEmbedSpec(p.Spec.Embed)
		if merr == nil && m != nil {
			resp.ManifestVersion = m.Version
			resp.ManifestDigest = digest
			resp.Widgets = m.Widgets
		}
	}
	return resp, nil
}

func (s *Server) checkInstanceAccess(ctx context.Context, call verbs.Call, instanceName, desiredAccess string) (bool, string) {
	if desiredAccess == bindings.AccessPublic {
		return true, ""
	}
	if s.opts.Reviewer == nil {
		return false, "access_check_failed"
	}
	allowed, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
		Group:       instanceGroup,
		Resource:    "instances",
		Subresource: accessSubresource,
		Name:        instanceName,
		Verb:        "get",
	})
	if err != nil {
		return false, "access_check_failed"
	}
	if !allowed {
		return false, "forbidden"
	}
	return true, ""
}

func findProductionBinding(p *appsv1alpha1.Project) *appsv1alpha1.ProjectProviderBindingSpec {
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != bindings.ProductionEnvironment {
			continue
		}
		for j := range env.Bindings {
			b := &env.Bindings[j]
			if strings.TrimSpace(b.Name) == bindings.ProductionBinding && b.Kind == appsv1alpha1.ProjectBindingKindProviderResource && b.ResourceRef != nil {
				return b
			}
		}
	}
	return nil
}

func productionDesiredAccess(p *appsv1alpha1.Project, values map[string]any) string {
	if access, ok := bindings.PublishingAccess(p); ok {
		return access
	}
	if access, _ := values[bindings.AccessField].(string); access == bindings.AccessPrivate {
		return bindings.AccessPrivate
	}
	return bindings.AccessPublic
}

func publishingModeLabel(p *appsv1alpha1.Project, desiredAccess string) string {
	if desiredAccess == bindings.AccessPublic {
		return "public"
	}
	switch p.Spec.Sharing.Publishing.Mode {
	case appsv1alpha1.ProjectSharingModeShared, appsv1alpha1.ProjectSharingModePublic:
		return "restricted"
	default:
		return "private"
	}
}

func instanceReady(instance *unstructured.Unstructured) bool {
	if instance == nil {
		return false
	}
	if status, ok := bindings.ConditionStatus(instance, "Ready"); ok {
		return strings.EqualFold(status, "True")
	}
	return strings.EqualFold(bindings.Phase(instance), "Ready")
}

func accessUnavailable(instance *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(instance.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != "AccessReady" {
			continue
		}
		if cond["status"] == "False" {
			return true
		}
	}
	return false
}

func originOf(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}
