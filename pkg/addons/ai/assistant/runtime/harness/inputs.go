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

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

// What a start asks of the runner besides the attempt: files staged for a
// conversational turn before it starts, and, for a repository attempt that
// declares artifacts, a runner that collects them on completion. Both are
// the runner client's, which dispatch.Runner leaves out; a runner that does
// not have them refuses what needs them before anything is dispatched.

// InputFile is a file a conversational turn reads: staged on the runner,
// under Reference, before the start that names it. Its bytes are dispatch
// data, never in the start request, the checkpoint or the session state.
type InputFile struct {
	Reference runner.InputFile
	Data      []byte
}

// Capabilities reads what the runner can do now.
type Capabilities interface {
	Capabilities(ctx context.Context) (runner.Capabilities, error)
}

// InputStager stages a turn's files, checking the runner's input-files-v1
// once for the batch.
type InputStager interface {
	StageInputs(ctx context.Context, attemptID string, uploads []client.InputUpload) error
}

// ArtifactReader copies one artifact of an attempt, verifying its digest
// as it goes (client.Client.Artifact).
type ArtifactReader interface {
	Artifact(ctx context.Context, attemptID, artifactID string, w io.Writer) (runner.Artifact, error)
}

// Remote is the runner as the default Options.NewRunner reaches it: the
// lifecycle's dispatch.Runner, and the rest of the client.
type Remote struct {
	dispatch.Runner
	client *client.Client
}

// NewRemote reaches the runner of cfg's edge with cfg's credential.
func NewRemote(cfg Config) (*Remote, error) {
	if cfg.REST == nil {
		return nil, errors.New("a harness turn needs a credential for the edge's workspace")
	}
	c, err := client.New(cfg.REST, cfg.Edge)
	if err != nil {
		return nil, err
	}
	return &Remote{Runner: dispatch.Wrap(c), client: c}, nil
}

func (r *Remote) Capabilities(ctx context.Context) (runner.Capabilities, error) {
	return r.client.Capabilities(ctx)
}

func (r *Remote) StageInputs(ctx context.Context, attemptID string, uploads []client.InputUpload) error {
	return r.client.StageInputs(ctx, attemptID, uploads)
}

func (r *Remote) Artifact(ctx context.Context, attemptID, artifactID string, w io.Writer) (runner.Artifact, error) {
	return r.client.Artifact(ctx, attemptID, artifactID, w)
}

func (r *Remote) Steer(ctx context.Context, req runner.SteerRequest) (runner.Receipt, error) {
	return r.client.Steer(ctx, req)
}

func (r *Remote) RefreshMCPTokens(ctx context.Context, req runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
	return r.client.RefreshMCPTokens(ctx, req)
}

var (
	_ Capabilities      = (*Remote)(nil)
	_ InputStager       = (*Remote)(nil)
	_ ArtifactReader    = (*Remote)(nil)
	_ Steerer           = (*Remote)(nil)
	_ MCPTokenRefresher = (*Remote)(nil)
)

// preflightOutage bounds how long a start waits for a runner that cannot be
// reached. It covers a dropped connection or a hub replica going away, and is
// short because a person is waiting and nothing has been dispatched yet.
const preflightOutage = 10 * time.Second

// preflightCapabilities is capabilities for a check a start cannot do
// without: a transient failure to reach the runner is retried rather than
// failing the turn.
func (t *run) preflightCapabilities(ctx context.Context) (runner.Capabilities, bool, error) {
	ok := true
	got, err := dispatch.RetryRead(ctx, preflightOutage, func() (runner.Capabilities, error) {
		var got runner.Capabilities
		var err error
		got, ok, err = t.capabilities(ctx)
		return got, err
	})
	return got, ok, err
}

// preflight readies a start before it is dispatched: a repository attempt
// that declares artifacts needs a runner that collects them, and a turn
// with files has them staged under its attempt and named in req.
func (t *run) preflight(ctx context.Context, req *runner.StartRequest) error {
	if repo := t.cfg.Repository; repo != nil && len(repo.Artifacts) > 0 {
		got, ok, err := t.preflightCapabilities(ctx)
		if !ok {
			return errors.New("this runner connection cannot say whether the runner collects artifacts; the repository attempt declares some")
		}
		if err != nil {
			return dispatch.Describe("asking the runner whether it collects artifacts", err)
		}
		if !slices.Contains(got.Verification, CompletionArtifactsCapability) {
			return fmt.Errorf("the runner on %s does not collect artifacts on completion (%s); update it, or ask for none", t.address, CompletionArtifactsCapability)
		}
	}
	if t.cfg.FolderWorkspace != nil {
		got, ok, err := t.preflightCapabilities(ctx)
		if !ok {
			return errors.New("this runner connection cannot verify local folder workspace support")
		}
		if err != nil {
			return dispatch.Describe("asking the runner whether it supports local folder workspaces", err)
		}
		if !slices.Contains(got.Verification, runner.EnrolledFoldersCapability) {
			return fmt.Errorf("the runner on %s does not support local folder workspaces (%s); upgrade railgrid-agent on this edge", t.address, runner.EnrolledFoldersCapability)
		}
	}
	if len(t.cfg.InputFiles) == 0 {
		return nil
	}
	if t.cfg.Repository != nil {
		return errors.New("a repository attempt takes no input files: the runner stages them in a workspace")
	}
	stager, ok := t.runner.(InputStager)
	if !ok {
		return errors.New("this runner connection cannot stage input files")
	}
	refs := make([]runner.InputFile, len(t.cfg.InputFiles))
	uploads := make([]client.InputUpload, len(t.cfg.InputFiles))
	for i, f := range t.cfg.InputFiles {
		sum := sha256.Sum256(f.Data)
		if int64(len(f.Data)) != f.Reference.Size || f.Reference.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
			return fmt.Errorf("input file %q does not match its size and digest", f.Reference.ID)
		}
		refs[i] = f.Reference
		uploads[i] = client.InputUpload{File: f.Reference, Data: f.Data}
	}
	if err := runner.ValidateInputFiles(refs); err != nil {
		return fmt.Errorf("the turn's input files: %w", err)
	}
	if err := stager.StageInputs(ctx, req.AttemptID, uploads); err != nil {
		return dispatch.Describe("staging the turn's input files", err)
	}
	req.InputFiles = refs
	return nil
}

// CompletionArtifactsCapability is what a runner that collects declared
// artifacts on completion advertises among its verification capabilities.
const CompletionArtifactsCapability = "completion-artifacts-v1"
