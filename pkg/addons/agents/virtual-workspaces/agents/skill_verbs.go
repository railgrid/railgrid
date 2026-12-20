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
//	GET agents/{name}/skill-catalog                                  every skill of the workspace's catalog, pinned where the agent names it
//	GET agents/{name}/skill-detail?skillID=[&resource=&offset=&limit=]  one, whole, or a range of one of its resources
//
// Seeing the Agent is not seeing the workspace's skill library: the caller
// needs `list` on Skills, and `get` on the one a detail reads.

import (
	"context"
	"net/http"
	"strconv"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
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
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Tags        []string     `json:"tags"`
	Scope       skills.Scope `json:"scope"`
	PackagePath string       `json:"packagePath"`
	PackageName string       `json:"packageName"`
	Enabled     bool         `json:"enabled"`
	// Pinned says the Agent names the skill in spec.skills: its instructions
	// are part of every turn.
	Pinned        bool                `json:"pinned"`
	Editable      bool                `json:"editable"`
	Version       string              `json:"version"`
	Digest        string              `json:"digest"`
	ContentDigest string              `json:"contentDigest"`
	Resources     []skillResourceView `json:"resources,omitempty"`
}

func viewOfSkill(entry skills.Entry, agent *agentsv1alpha1.Agent) skillView {
	v := skillView{
		ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Scope: entry.Scope,
		Tags: append([]string{}, entry.Tags...), Pinned: pinned(entry, agent),
		PackagePath: entry.PackagePath, PackageName: entry.PackagePath, Enabled: entry.Enabled, Editable: entry.Editable,
		Version: entry.Version, Digest: entry.Digest, ContentDigest: entry.ContentDigest,
	}
	for _, r := range entry.Resources {
		v.Resources = append(v.Resources, skillResourceView{Path: r.Path, Size: r.Size, Digest: r.Digest})
	}
	return v
}

// pinned says agent names entry, a Skill of the workspace, in spec.skills.
func pinned(entry skills.Entry, agent *agentsv1alpha1.Agent) bool {
	if agent == nil || entry.Scope != skills.ScopeWorkspace {
		return false
	}
	for _, ref := range agent.Spec.Skills {
		if ref.Name == entry.PackagePath {
			return true
		}
	}
	return false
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
	out := skillCatalogResponse{Skills: make([]skillView, 0, len(snapshot.Entries)), CatalogDigest: snapshot.CatalogDigest, InputCapabilities: capabilitiesOf(r.Context(), c.client, &agent)}
	for _, entry := range snapshot.Entries {
		out.Skills = append(out.Skills, viewOfSkill(entry, &agent))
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
	view := viewOfSkill(entry, &agent)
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

// skillSnapshot is the workspace's catalog (skills.Resolve), read as the
// add-on: the platform's skills, the workspace's Skills and the bundled
// skills of the bound add-ons the agent and the caller reach, each on or off
// as the workspace's SkillSettings have it.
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
					Group: group, Resource: "mcp", Verb: "create",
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

func agentSkillSnapshotWithAddon(ctx context.Context, c *call, _ *agentsv1alpha1.Agent, addonSources ...skills.Source) (skills.Snapshot, error) {
	var reader client.Reader = c.client
	if c.directSharedSkills {
		var err error
		if reader, err = skills.WithDirectSharedSkills(c.client, c.config); err != nil {
			return skills.Snapshot{}, err
		}
	}
	return skills.Resolve(ctx, skills.ResolveOptions{Reader: reader, AddonSources: addonSources})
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
