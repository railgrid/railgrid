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

// What a repository run handed back:
//
//	GET  runs/{name}/artifact-list  the receipts
//	POST runs/{name}/artifact   one file, {"name": ...}: base64 in JSON
//
// The bytes are served only from what the add-on kept and checked again
// against their receipt on the Run, never from the runner, and never as
// themselves: a file a harness wrote is JSON-wrapped data here, so nothing
// of it is rendered by a browser on the add-on's origin. A reader checks
// the digest against what it decodes.

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Repositories is what the verbs need of repository runs
// (repository.Results).
type Repositories interface {
	// Check resolves a Repository as the Agent.
	Check(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, repositoryRef string) (repository.Target, error)
	// Read is a kept artifact, checked against its receipt.
	Read(ctx context.Context, cluster string, run *agentsv1alpha1.Run, name string) (agentsv1alpha1.RunArtifact, []byte, error)
}

// artifactReceipt is one file a run handed back, in the artifacts list.
type artifactReceipt struct {
	Name      string     `json:"name"`
	Digest    string     `json:"digest"`
	Size      int64      `json:"size"`
	MediaType string     `json:"mediaType"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// artifactRequest is the body of runs/{name}/artifact.
type artifactRequest struct {
	Name string `json:"name"`
}

// artifactResponse is one kept artifact, its bytes base64-encoded: the
// bundle is binary and the verb answers JSON like every other.
type artifactResponse struct {
	Name      string `json:"name"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType"`
	Data      string `json:"data"`
}

func (s *Server) runArtifacts(w http.ResponseWriter, r *http.Request, c *call) {
	var run agentsv1alpha1.Run
	if !read(r.Context(), w, c, &run) {
		return
	}
	items := make([]artifactReceipt, 0, len(run.Status.Artifacts))
	for _, a := range run.Status.Artifacts {
		item := artifactReceipt{Name: a.Name, Digest: a.Digest, Size: a.Size, MediaType: a.MediaType}
		if a.CreatedAt != nil {
			at := a.CreatedAt.UTC()
			item.CreatedAt = &at
		}
		items = append(items, item)
	}
	writeList(w, items, nil)
}

func (s *Server) runArtifact(w http.ResponseWriter, r *http.Request, c *call) {
	var in artifactRequest
	if !decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "name is required")
		return
	}
	var run agentsv1alpha1.Run
	if !read(r.Context(), w, c, &run) {
		return
	}
	if s.opts.Repositories == nil {
		writeStatus(w, http.StatusNotFound, "NotFound", "run "+run.Name+" kept no artifact "+name)
		return
	}
	receipt, data, err := s.opts.Repositories.Read(r.Context(), c.Cluster, &run, name)
	switch {
	case errors.Is(err, repository.ErrNoArtifact):
		writeStatus(w, http.StatusNotFound, "NotFound", "run "+run.Name+" kept no artifact "+name)
		return
	case errors.Is(err, repository.ErrIntegrity):
		writeStatus(w, http.StatusInternalServerError, "InternalError", "artifact "+name+" no longer matches its receipt; it is not served")
		return
	case err != nil:
		writeStatus(w, http.StatusServiceUnavailable, "ServiceUnavailable", "the artifact could not be read; retry later")
		return
	}
	writeJSON(w, http.StatusOK, artifactResponse{
		Name: receipt.Name, Digest: receipt.Digest, Size: receipt.Size, MediaType: receipt.MediaType,
		Data: base64.StdEncoding.EncodeToString(data),
	})
}

// admitRepository holds a repository run to what makes it one this caller
// may start on this agent: the block well formed, the caller allowed to
// read the Repository it names, and the agent's ServiceAccount able to
// read it and its Connection (what else it needs is asked by kcp when the
// run calls it). It answers the refusal itself.
func (s *Server) admitRepository(w http.ResponseWriter, r *http.Request, c *call, agent *agentsv1alpha1.Agent, in *agentsv1alpha1.RunRepository) (*agentsv1alpha1.RunRepository, bool) {
	repo, err := repository.Normalize(in)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return nil, false
	}
	if s.opts.Repositories == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without repository runs")
		return nil, false
	}
	if s.opts.Reviewer != nil {
		who, ok := virtualworkspace.CallerFrom(r.Context())
		if !ok {
			writeStatus(w, http.StatusForbidden, "Forbidden", "the caller is not known")
			return nil, false
		}
		allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
			Verb: "get", Group: repository.RepositoriesGVR.Group, Resource: repository.RepositoriesGVR.Resource, Name: repo.RepositoryRef,
		})
		if err != nil {
			writeError(w, err)
			return nil, false
		}
		if !allowed {
			writeStatus(w, http.StatusForbidden, "Forbidden", "you may not get Repository "+repo.RepositoryRef)
			return nil, false
		}
	}
	if _, err := s.opts.Repositories.Check(r.Context(), c.Cluster, agent, repo.RepositoryRef); err != nil {
		writeStatus(w, http.StatusConflict, "Conflict", "agent "+agent.Name+" cannot work on Repository "+repo.RepositoryRef+": "+err.Error()+
			" (its ServiceAccount needs get on the Repository and its Connection, and create on repositories/{"+strings.Join(repository.Verbs, ",")+"} of it)")
		return nil, false
	}
	return repo, true
}
