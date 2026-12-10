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

package agents

// The skills an Agent's chat offers, from the workspace's ai.railgrid.ai
// Skills:
//
//	GET agents/{name}/skill-catalog                                  every Skill, enabled where the agent names it
//	GET agents/{name}/skill-detail?skillID=[&resource=&offset=&limit=]  one, whole, or a range of one of its resources
//
// Seeing the Agent is not seeing the workspace's skill library: the caller
// needs `list` on Skills, and `get` on the one a detail reads.

import (
	"context"
	"net/http"
	"strconv"

	authorizationv1 "k8s.io/api/authorization/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/builtinskills"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type skillResourceView struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Digest  string `json:"digest,omitempty"`
	Content string `json:"content,omitempty"`
}

// skillView is a catalog entry as the console reads it.
type skillView struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Description   string              `json:"description"`
	Scope         skills.Scope        `json:"scope"`
	PackagePath   string              `json:"packagePath"`
	PackageName   string              `json:"packageName"`
	Enabled       bool                `json:"enabled"`
	Editable      bool                `json:"editable"`
	Version       string              `json:"version"`
	Digest        string              `json:"digest"`
	ContentDigest string              `json:"contentDigest"`
	Resources     []skillResourceView `json:"resources,omitempty"`
}

func viewOfSkill(entry skills.Entry) skillView {
	v := skillView{
		ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Scope: entry.Scope,
		PackagePath: entry.PackagePath, PackageName: entry.PackagePath, Enabled: entry.Enabled, Editable: entry.Editable,
		Version: entry.Version, Digest: entry.Digest, ContentDigest: entry.ContentDigest,
	}
	for _, r := range entry.Resources {
		v.Resources = append(v.Resources, skillResourceView{Path: r.Path, Size: r.Size, Digest: r.Digest})
	}
	return v
}

type skillCatalogResponse struct {
	Skills            []skillView        `json:"skills"`
	CatalogDigest     string             `json:"catalogDigest"`
	Warnings          []string           `json:"warnings,omitempty"`
	InputCapabilities *inputCapabilities `json:"inputCapabilities"`
}

func (s *Server) skillCatalog(w http.ResponseWriter, r *http.Request, c *call) {
	if !s.mayReadSkills(w, r, c, "list", "") {
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	snapshot, ok := s.skillSnapshot(w, r, c, &agent)
	if !ok {
		return
	}
	out := skillCatalogResponse{Skills: make([]skillView, 0, len(snapshot.Entries)), CatalogDigest: snapshot.CatalogDigest, InputCapabilities: capabilitiesOf(&agent)}
	for _, entry := range snapshot.Entries {
		out.Skills = append(out.Skills, viewOfSkill(entry))
	}
	for _, warning := range snapshot.Warnings {
		out.Warnings = append(out.Warnings, warning.Message)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) skillDetail(w http.ResponseWriter, r *http.Request, c *call) {
	if !s.mayReadSkills(w, r, c, "list", "") {
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	snapshot, ok := s.skillSnapshot(w, r, c, &agent)
	if !ok {
		return
	}
	query := r.URL.Query()
	entry, err := snapshot.Get(query.Get("skillID"))
	if err != nil {
		writeStatus(w, http.StatusNotFound, "NotFound", "skill not found")
		return
	}
	if entry.Scope == skills.ScopeWorkspace && !s.mayReadSkills(w, r, c, "get", entry.PackagePath) {
		return
	}
	if resource := query.Get("resource"); resource != "" {
		var opts skills.ResourceReadOptions
		var err error
		if raw := query.Get("offset"); raw != "" {
			opts.Offset, err = strconv.ParseInt(raw, 10, 64)
		}
		if raw := query.Get("limit"); raw != "" && err == nil {
			opts.Limit, err = strconv.Atoi(raw)
		}
		if err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid resource range")
			return
		}
		read, err := snapshot.ReadResource(r.Context(), entry.QualifiedName, resource, opts)
		if err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "skill resource is unavailable or range is invalid")
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Path       string `json:"path"`
			Content    string `json:"content"`
			Size       int64  `json:"size"`
			NextOffset int64  `json:"nextOffset,omitempty"`
			Truncated  bool   `json:"truncated"`
		}{read.Path, string(read.Content), read.Size, read.NextOffset, read.Truncated})
		return
	}
	view := viewOfSkill(entry)
	for i, resource := range view.Resources {
		read, err := snapshot.ReadResource(r.Context(), entry.QualifiedName, resource.Path, skills.ResourceReadOptions{})
		if err != nil {
			writeStatus(w, http.StatusConflict, "Conflict", "skill resource changed or is unavailable")
			return
		}
		view.Resources[i].Content = string(read.Content)
	}
	writeJSON(w, http.StatusOK, struct {
		skillView
		Instructions string `json:"instructions"`
	}{view, entry.Content})
}

// skillSnapshot is the catalog of built-in platform skills, the workspace's
// Skills (read as the add-on), and any bundled add-on skills reachable by the
// agent, with bundled system skills enabled by default and workspace skills
// enabled where the agent names them.
func (s *Server) skillSnapshot(w http.ResponseWriter, r *http.Request, c *call, agent *agentsv1alpha1.Agent) (skills.Snapshot, bool) {
	var addonSources []skills.Source
	if s.opts.AddonSkills != nil {
		var allowGroup func(context.Context, string) (bool, error)
		if s.opts.Reviewer != nil {
			who, ok := virtualworkspace.CallerFrom(r.Context())
			if !ok {
				writeStatus(w, http.StatusUnauthorized, "Unauthorized", "the caller is not known")
				return skills.Snapshot{}, false
			}
			allowGroup = func(ctx context.Context, group string) (bool, error) {
				return s.opts.Reviewer.Allowed(ctx, c.Cluster, who, authorizationv1.ResourceAttributes{
					Group: group, Resource: "mcp", Verb: "get",
				})
			}
		}
		srcs, err := s.opts.AddonSkills(r.Context(), c.Cluster, agent, allowGroup)
		if err != nil {
			writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "could not ask kcp about the caller")
			return skills.Snapshot{}, false
		}
		addonSources = srcs
	}
	snapshot, err := agentSkillSnapshotWithAddon(r.Context(), c, agent, addonSources...)
	if err != nil {
		writeError(w, err)
		return skills.Snapshot{}, false
	}
	return snapshot, true
}

func agentSkillSnapshot(ctx context.Context, c *call, agent *agentsv1alpha1.Agent) (skills.Snapshot, error) {
	return agentSkillSnapshotWithAddon(ctx, c, agent)
}

func agentSkillSnapshotWithAddon(ctx context.Context, c *call, agent *agentsv1alpha1.Agent, addonSources ...skills.Source) (skills.Snapshot, error) {
	systemSource, err := skills.NewBundledSource(builtinskills.FS)
	if err != nil {
		return skills.Snapshot{}, err
	}
	var list aiv1alpha1.SkillList
	if err := c.client.List(ctx, &list); err != nil {
		return skills.Snapshot{}, err
	}
	activations := map[string]skills.Activation{}
	for _, ref := range agent.Spec.Skills {
		activations[ref.Name] = skills.Activation{Enabled: true}
	}
	source, err := skills.NewOptInSource(skills.NewSkillSource(list.Items), activations, false)
	if err != nil {
		return skills.Snapshot{}, err
	}
	sources := []skills.Source{systemSource, source}
	for _, addonSource := range addonSources {
		if addonSource != nil {
			sources = append(sources, addonSource)
		}
	}
	return skills.Build(ctx, skills.CatalogOptions{Sources: sources})
}

// mayReadSkills asks kcp whether the caller may verb Skills (one, by name),
// and answers 403 itself when they may not.
func (s *Server) mayReadSkills(w http.ResponseWriter, r *http.Request, c *call, verb, name string) bool {
	if s.opts.Reviewer == nil {
		return true
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "the caller is not known")
		return false
	}
	allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
		Group: aiv1alpha1.SchemeGroupVersion.Group, Version: aiv1alpha1.SchemeGroupVersion.Version, Resource: "skills", Verb: verb, Name: name,
	})
	if err != nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "could not ask kcp about the caller")
		return false
	}
	if !allowed {
		writeStatus(w, http.StatusForbidden, "Forbidden", "the caller may not "+verb+" the workspace's skills")
		return false
	}
	return true
}
