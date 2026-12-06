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

// Package repository runs an Agent's turn as a repository attempt and makes
// its result a commit: the harness on the Agent's edge works in a fresh
// clone of a code.railgrid.ai Repository at an approved commit, and what it
// changed comes back as one snapshot commit in a git bundle, which the code
// add-on publishes to a branch (and proposes as a pull request).
//
// Everything is done as the Agent, with a token of its ServiceAccount: the
// clone token is minted for each start and each resume and handed to the
// runner as dispatch data, never kept; the bundle and the run's declared
// files are fetched from the runner through the edges harness verb; and the
// code add-on's verbs on the Repository stage, publish and propose it. What
// the agent may do there is what people granted it (README, Repository
// runs), and kcp decides each call.
//
// Nothing the runner exports is believed because the runner said so: the
// receipt's digests and lengths are checked as the bytes arrive, and
// git-result.json has to describe this attempt, at the base commit the Run
// asked for, and hash the bundle that came. A result that does not is
// Unusable and fails the run.
//
// Settling is a sequence of facts recorded on the Run's status as each is
// established (the verified result and the artifacts' receipts, the staged
// snapshot, the branch, the pull request), so a settle repeated by another
// replica, or after a crash, picks up where the last one stopped and never
// publishes twice: a branch already at the commit is published, and a pull
// request is looked for before one is opened.
package repository

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// Bounds on what is fetched from a runner. The bundle's is the code
// add-on's: a larger one could not be staged.
const (
	maxResultJSONBytes  = 64 << 10
	maxBundleBytes      = 25 << 20
	maxScreenshotsBytes = 12 << 20
	maxArtifactsBytes   = 32 << 20
	gitResultVersion    = "git-result/v1"
)

// ErrUnusable is a result that is not a result of this run.
var ErrUnusable = errors.New("git result unusable")

// unusable is an ErrUnusable that says why.
func unusable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnusable, fmt.Sprintf(format, args...))
}

// Minter mints a token of an Agent's ServiceAccount
// (sdk/workloadidentity.Identities).
type Minter interface {
	Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error)
}

// Results prepares and settles repository runs.
type Results struct {
	// Identities mints the Agent's tokens.
	Identities Minter
	// Config addresses a workspace as whoever bearer is.
	Config func(cluster, bearer string) *rest.Config
	// Blobs keeps the artifacts.
	Blobs blobs.Store
	// Code is the code add-on; nil is CodeVerbs.
	Code Code
	// Artifacts reaches the runner that holds an attempt; nil is the runner
	// client through the harness verb.
	Artifacts func(cfg *rest.Config, edge runnerclient.EdgeRef) (harness.ArtifactReader, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (r *Results) code() Code {
	if r.Code != nil {
		return r.Code
	}
	return CodeVerbs{}
}

func (r *Results) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Results) artifacts(cfg *rest.Config, edge runnerclient.EdgeRef) (harness.ArtifactReader, error) {
	if r.Artifacts != nil {
		return r.Artifacts(cfg, edge)
	}
	return harness.NewRemote(harness.Config{REST: cfg, Edge: edge})
}

// Check resolves the run's Repository as the Agent, which is what the run
// verb asks before it accepts a repository run: a Repository the agent
// cannot read is refused there, with what to grant.
func (r *Results) Check(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, repositoryRef string) (Target, error) {
	cfg, err := r.agentConfig(ctx, cluster, agent)
	if err != nil {
		return Target{}, err
	}
	return r.code().Resolve(ctx, cfg, repositoryRef)
}

// Prepare is the harness runtime's Repository for a start or a resume of
// run's turn: the Repository resolved and a clone token minted, as the
// Agent whose token cfg carries. The token is for this dispatch only.
func (r *Results) Prepare(ctx context.Context, cfg *rest.Config, run *agentsv1alpha1.Run) (*harness.Repository, error) {
	spec := run.Spec.Repository
	if spec == nil {
		return nil, nil
	}
	code := r.code()
	target, err := code.Resolve(ctx, cfg, spec.RepositoryRef)
	if err != nil {
		return nil, err
	}
	token, err := code.MintCloneToken(ctx, cfg, target)
	if err != nil {
		return nil, fmt.Errorf("minting a clone token for Repository %s as the agent: %w", spec.RepositoryRef, err)
	}
	repo := &harness.Repository{
		RepositoryID:       RunnerRepositoryID(target.UID),
		BaseCommit:         spec.BaseCommit,
		EnvironmentID:      spec.EnvironmentID,
		CommitMessage:      spec.CommitMessage,
		Source:             &runner.RepositorySource{RemoteURL: token.RemoteURL, Username: token.Username, Token: token.Token},
		RequiredToolchains: append([]string(nil), spec.RequiredToolchains...),
	}
	if v := spec.Verification; v != nil {
		repo.Verification = runner.VerificationRequirements{Names: append([]string(nil), v.Names...), Commands: append([]string(nil), v.Commands...)}
	}
	for _, a := range spec.Artifacts {
		repo.Artifacts = append(repo.Artifacts, runner.ArtifactSpec{Name: a.Name, Path: a.Path, MediaType: a.MediaType, CollectOnCompletion: true})
	}
	return repo, nil
}

// RunnerRepositoryID is the id the runner keeps a Repository's clone cache
// under: its UID, so a Repository deleted and created again under its name
// starts a cache of its own.
func RunnerRepositoryID(uid string) string { return "code-" + uid }

// Settlement is what a completed repository run came to.
type Settlement struct {
	// Result and Artifacts go on the Run's status.
	Result    *agentsv1alpha1.RunResult
	Artifacts []agentsv1alpha1.RunArtifact
	// Unusable says why the result is not one; the run fails.
	Unusable string
}

// Settle brings the result of run, whose turn completed, to its commit,
// branch and pull request, and keeps its artifacts. c is the add-on's
// client in the run's workspace. An error is one to try again; a result
// that will never do is Settlement.Unusable.
func (r *Results) Settle(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, turn assistant.Turn) (Settlement, error) {
	spec := run.Spec.Repository
	if spec == nil {
		return Settlement{}, errors.New("not a repository run")
	}
	var out harness.Result
	if len(turn.Result) == 0 || json.Unmarshal(turn.Result, &out) != nil || out.AttemptID == "" {
		return Settlement{Unusable: "the turn completed without a repository result"}, nil
	}
	var agent agentsv1alpha1.Agent
	if err := c.Get(ctx, types.NamespacedName{Name: run.Spec.AgentRef}, &agent); err != nil {
		return Settlement{}, fmt.Errorf("reading agent %s: %w", run.Spec.AgentRef, err)
	}
	cfg, err := r.agentConfig(ctx, cluster, &agent)
	if err != nil {
		return Settlement{}, err
	}
	edge := runnerclient.EdgeRef{Cluster: cluster, Kind: out.EdgeKind, Edge: out.Edge, Harness: out.Harness, RunnerID: out.RunnerID}
	if edge.Edge == "" || edge.Harness == "" {
		return Settlement{Unusable: "the repository result names no runner"}, nil
	}

	s := Settlement{Result: run.Status.Result.DeepCopy(), Artifacts: append([]agentsv1alpha1.RunArtifact(nil), run.Status.Artifacts...)}
	var bundle []byte
	if s.Result == nil || s.Result.ResultDigest == "" {
		fetched, err := r.fetch(ctx, cfg, edge, cluster, run, out)
		if errors.Is(err, ErrUnusable) {
			return Settlement{Unusable: err.Error()}, nil
		}
		if err != nil {
			return Settlement{}, err
		}
		if err := r.keep(ctx, c, cluster, run, fetched); err != nil {
			return Settlement{}, err
		}
		s.Result, s.Artifacts, bundle = fetched.result, fetched.receipts, fetched.bundle
		if err := r.record(ctx, c, run.Name, s, "the result is verified and kept"); err != nil {
			return Settlement{}, err
		}
	}
	if s.Result.NoChanges {
		return s, nil
	}

	code := r.code()
	target, err := code.Resolve(ctx, cfg, spec.RepositoryRef)
	if err != nil {
		return Settlement{}, err
	}
	snapshot := Snapshot{BaseCommit: s.Result.BaseCommit, Commit: s.Result.Commit, Tree: s.Result.Tree, Message: spec.CommitMessage}
	if s.Result.SnapshotRef == "" {
		if bundle == nil {
			if bundle, err = r.bundle(ctx, cfg, edge, cluster, run, out, s); err != nil {
				return Settlement{}, err
			}
		}
		snapshot.Bundle = bundle
		ref, err := code.StageSnapshot(ctx, cfg, target, snapshot)
		if Permanent(err) {
			return Settlement{Unusable: "the code add-on refused the snapshot: " + err.Error()}, nil
		}
		if err != nil {
			return Settlement{}, fmt.Errorf("staging the snapshot: %w", err)
		}
		s.Result.SnapshotRef = ref
		if err := r.record(ctx, c, run.Name, s, "the snapshot is staged"); err != nil {
			return Settlement{}, err
		}
	}

	branch := run.ResultBranch()
	if s.Result.Branch == "" {
		if err := publish(ctx, code, cfg, target, s.Result, snapshot, branch); err != nil {
			var conflict *branchConflict
			if errors.As(err, &conflict) || Permanent(err) {
				return Settlement{Unusable: err.Error()}, nil
			}
			return Settlement{}, err
		}
		s.Result.Branch = branch
		if err := r.record(ctx, c, run.Name, s, "published to "+branch); err != nil {
			return Settlement{}, err
		}
	}

	if pr := spec.PullRequest; pr != nil && s.Result.PullRequest == nil {
		in := PullRequestInput{Head: branch, Base: firstNonEmpty(pr.Base, target.DefaultBranch), Commit: s.Result.Commit, Title: pr.Title, Body: pr.Body, Draft: pr.Draft}
		found, err := code.FindPullRequest(ctx, cfg, target, in)
		if err != nil {
			return Settlement{}, fmt.Errorf("looking for the run's pull request: %w", err)
		}
		if found == nil {
			created, err := code.CreatePullRequest(ctx, cfg, target, in)
			if Permanent(err) {
				return Settlement{Unusable: "the code add-on refused the pull request: " + err.Error()}, nil
			}
			if err != nil {
				return Settlement{}, fmt.Errorf("opening the run's pull request: %w", err)
			}
			found = &created
		}
		s.Result.PullRequest = &agentsv1alpha1.RunPullRequest{Number: found.Number, URL: found.URL, Base: in.Base}
	}
	return s, nil
}

// branchConflict is a branch somebody else's commit is on.
type branchConflict struct{ branch, head string }

func (e *branchConflict) Error() string {
	return fmt.Sprintf("branch %s is at %s, not at the run's commit; name another branch", e.branch, e.head)
}

// publish puts the snapshot's commit on branch, which must not exist yet or
// already be there: a publish repeated after a lost answer, or by another
// replica, finds it there and is done.
func publish(ctx context.Context, code Code, cfg *rest.Config, target Target, result *agentsv1alpha1.RunResult, snapshot Snapshot, branch string) error {
	head, err := code.BranchHead(ctx, cfg, target, branch)
	if err != nil {
		return fmt.Errorf("reading branch %s: %w", branch, err)
	}
	switch head {
	case result.Commit:
		return nil
	case "":
	default:
		return &branchConflict{branch: branch, head: head}
	}
	perr := code.PublishSnapshot(ctx, cfg, target, result.SnapshotRef, snapshot, branch, "")
	if perr == nil {
		return nil
	}
	// The push may have landed with its answer lost, or another replica's
	// may have: the branch says.
	if head, err := code.BranchHead(ctx, cfg, target, branch); err == nil {
		switch head {
		case result.Commit:
			return nil
		case "":
		default:
			return &branchConflict{branch: branch, head: head}
		}
	}
	return fmt.Errorf("publishing to %s: %w", branch, perr)
}

// fetched is a verified result, its bytes and receipts.
type fetched struct {
	result   *agentsv1alpha1.RunResult
	receipts []agentsv1alpha1.RunArtifact
	data     map[string][]byte
	bundle   []byte
}

// fetch reads the attempt's artifacts from the runner and verifies them.
func (r *Results) fetch(ctx context.Context, cfg *rest.Config, edge runnerclient.EdgeRef, cluster string, run *agentsv1alpha1.Run, out harness.Result) (*fetched, error) {
	reader, err := r.artifacts(cfg, edge)
	if err != nil {
		return nil, fmt.Errorf("reaching the runner on %s: %w", edge.Edge, err)
	}
	refs := map[string]runner.Artifact{}
	for _, a := range out.Artifacts {
		if _, seen := refs[a.Name]; !seen {
			refs[a.Name] = a
		}
	}
	jsonRef, ok := refs[agentsv1alpha1.ArtifactGitResult]
	if !ok {
		return nil, unusable("the attempt exported no %s", agentsv1alpha1.ArtifactGitResult)
	}
	f := &fetched{data: map[string][]byte{}}
	get := func(ref runner.Artifact, limit int64) ([]byte, error) {
		return fetchArtifact(ctx, reader, out.AttemptID, ref, limit)
	}
	doc, err := get(jsonRef, maxResultJSONBytes)
	if err != nil {
		return nil, err
	}
	var bundle []byte
	bundleRef, hasBundle := refs[agentsv1alpha1.ArtifactGitBundle]
	if hasBundle {
		if bundle, err = get(bundleRef, maxBundleBytes); err != nil {
			return nil, err
		}
	}
	result, err := Verify(out, run.Spec.Repository.BaseCommit, doc, bundle, hasBundle)
	if err != nil {
		return nil, err
	}
	f.result, f.bundle = &result, bundle
	f.add(agentsv1alpha1.ArtifactGitResult, firstNonEmpty(jsonRef.MediaType, "application/json"), doc)
	if hasBundle {
		f.add(agentsv1alpha1.ArtifactGitBundle, firstNonEmpty(bundleRef.MediaType, "application/x-git-bundle"), bundle)
	}
	if ref, ok := refs[agentsv1alpha1.ArtifactScreenshots]; ok {
		data, err := get(ref, maxScreenshotsBytes)
		if err != nil {
			return nil, err
		}
		f.add(agentsv1alpha1.ArtifactScreenshots, "application/json", data)
	}
	var total int64
	for _, spec := range run.Spec.Repository.Artifacts {
		ref, ok := refs[spec.Name]
		if !ok {
			continue // optional: a file the attempt did not write
		}
		if total+ref.Length > maxArtifactsBytes {
			return nil, unusable("the declared artifacts exceed %d bytes together", maxArtifactsBytes)
		}
		data, err := get(ref, maxArtifactsBytes-total)
		if err != nil {
			return nil, err
		}
		total += int64(len(data))
		f.add(spec.Name, firstNonEmpty(ref.MediaType, spec.MediaType, "application/octet-stream"), data)
	}
	return f, nil
}

func (f *fetched) add(name, mediaType string, data []byte) {
	sum := sha256.Sum256(data)
	f.data[name] = data
	f.receipts = append(f.receipts, agentsv1alpha1.RunArtifact{Name: name, MediaType: mediaType, Digest: hex.EncodeToString(sum[:]), Size: int64(len(data))})
}

// bundle is the run's bundle, from the blob store, or from the runner
// again when the store lost it; either way it must hash to the result.
func (r *Results) bundle(ctx context.Context, cfg *rest.Config, edge runnerclient.EdgeRef, cluster string, run *agentsv1alpha1.Run, out harness.Result, s Settlement) ([]byte, error) {
	data, err := r.Blobs.Get(ctx, Key(cluster, run, agentsv1alpha1.ArtifactGitBundle))
	if err == nil && digest(data) == s.Result.BundleDigest {
		return data, nil
	}
	if err != nil && !objectstore.IsNotFound(err) {
		return nil, fmt.Errorf("reading the kept bundle: %w", err)
	}
	reader, err := r.artifacts(cfg, edge)
	if err != nil {
		return nil, fmt.Errorf("reaching the runner on %s: %w", edge.Edge, err)
	}
	for _, a := range out.Artifacts {
		if a.Name != agentsv1alpha1.ArtifactGitBundle {
			continue
		}
		data, err := fetchArtifact(ctx, reader, out.AttemptID, a, maxBundleBytes)
		if err != nil {
			return nil, err
		}
		if digest(data) != s.Result.BundleDigest {
			return nil, unusable("the bundle the runner serves now is not the one verified")
		}
		return data, nil
	}
	return nil, unusable("the bundle is gone from the runner and from the add-on")
}

// keep puts the artifacts in the blob store, after the Run holds a
// finalizer that deletes them with it.
func (r *Results) keep(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, f *fetched) error {
	if r.Blobs == nil {
		return errors.New("the add-on has no blob store to keep a run's artifacts in")
	}
	if !controllerutil.ContainsFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer) {
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var now agentsv1alpha1.Run
			if err := c.Get(ctx, types.NamespacedName{Name: run.Name}, &now); err != nil {
				return err
			}
			if !controllerutil.AddFinalizer(&now, agentsv1alpha1.RunArtifactsFinalizer) {
				return nil
			}
			return c.Update(ctx, &now)
		}); err != nil {
			return fmt.Errorf("holding run %s for its artifacts: %w", run.Name, err)
		}
	}
	at := metav1.NewTime(r.now().UTC().Truncate(time.Second))
	for i := range f.receipts {
		receipt := &f.receipts[i]
		if err := r.Blobs.Put(ctx, Key(cluster, run, receipt.Name), f.data[receipt.Name]); err != nil {
			return fmt.Errorf("keeping artifact %s: %w", receipt.Name, err)
		}
		receipt.CreatedAt = &at
	}
	return nil
}

// record writes the facts established so far onto the Run, under
// ResultPublished, so the next settle starts from them.
func (r *Results) record(ctx context.Context, c client.Client, name string, s Settlement, message string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var run agentsv1alpha1.Run
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
			return err
		}
		if agentsv1alpha1.RunFinished(run.Status.Phase) {
			return nil
		}
		run.Status.Result = s.Result.DeepCopy()
		run.Status.Artifacts = append([]agentsv1alpha1.RunArtifact(nil), s.Artifacts...)
		apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
			Type: agentsv1alpha1.ConditionResultPublished, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonPublishing,
			Message: message, ObservedGeneration: run.Generation,
		})
		return c.Status().Update(ctx, &run)
	})
}

// agentConfig is the workspace, as the Agent.
func (r *Results) agentConfig(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) (*rest.Config, error) {
	if r.Identities == nil || r.Config == nil {
		return nil, errors.New("the add-on cannot act as its agents here")
	}
	token, _, err := r.Identities.Mint(ctx, cluster, agent)
	if err != nil {
		return nil, fmt.Errorf("minting agent %s's token: %w", agent.Name, err)
	}
	return r.Config(cluster, token), nil
}

// gitResult is the runner's git-result.json.
type gitResult struct {
	Version      string `json:"version"`
	TaskID       string `json:"taskID"`
	AttemptID    string `json:"attemptID"`
	AttemptEpoch uint64 `json:"attemptEpoch"`
	BaseCommit   string `json:"baseCommit"`
	Commit       string `json:"commit,omitempty"`
	Tree         string `json:"tree,omitempty"`
	BundleSHA256 string `json:"bundleSHA256,omitempty"`
	NoChanges    bool   `json:"noChanges"`
}

// Verify holds git-result.json to the attempt it must describe (out's), the
// base the run asked for, and the bundle that came with it.
func Verify(out harness.Result, baseCommit string, doc, bundle []byte, hasBundle bool) (agentsv1alpha1.RunResult, error) {
	var g gitResult
	if err := json.Unmarshal(doc, &g); err != nil {
		return agentsv1alpha1.RunResult{}, unusable("%s does not decode: %v", agentsv1alpha1.ArtifactGitResult, err)
	}
	switch {
	case g.Version != gitResultVersion:
		return agentsv1alpha1.RunResult{}, unusable("version %q, not %s", g.Version, gitResultVersion)
	case g.TaskID != out.TaskID || g.AttemptID != out.AttemptID:
		return agentsv1alpha1.RunResult{}, unusable("it describes task %q attempt %q, not this run's %q", g.TaskID, g.AttemptID, out.AttemptID)
	case g.AttemptEpoch != out.Epoch:
		return agentsv1alpha1.RunResult{}, unusable("attempt epoch %d, not %d", g.AttemptEpoch, out.Epoch)
	case strings.ToLower(g.BaseCommit) != baseCommit || strings.ToLower(out.BaseCommit) != baseCommit:
		return agentsv1alpha1.RunResult{}, unusable("base commit %s, not the approved %s", g.BaseCommit, baseCommit)
	}
	result := agentsv1alpha1.RunResult{BaseCommit: baseCommit, NoChanges: g.NoChanges, ResultDigest: digest(doc)}
	if g.NoChanges {
		if hasBundle || g.Commit != "" || g.Tree != "" || g.BundleSHA256 != "" {
			return agentsv1alpha1.RunResult{}, unusable("it reports no changes and exports a snapshot")
		}
		return result, nil
	}
	commit, tree := strings.ToLower(g.Commit), strings.ToLower(g.Tree)
	switch {
	case !fullCommit.MatchString(commit):
		return agentsv1alpha1.RunResult{}, unusable("commit %q is not a full object id", g.Commit)
	case !fullCommit.MatchString(tree):
		return agentsv1alpha1.RunResult{}, unusable("tree %q is not a full object id", g.Tree)
	case commit == baseCommit:
		return agentsv1alpha1.RunResult{}, unusable("the commit is the base commit")
	case !hasBundle:
		return agentsv1alpha1.RunResult{}, unusable("%s is missing", agentsv1alpha1.ArtifactGitBundle)
	}
	got := digest(bundle)
	if want := stripSHA256(g.BundleSHA256); want != got {
		return agentsv1alpha1.RunResult{}, unusable("the bundle hashes to %s, and the result says %s", got, g.BundleSHA256)
	}
	result.Commit, result.Tree, result.BundleDigest, result.BundleSize = commit, tree, got, int64(len(bundle))
	return result, nil
}

// fetchArtifact reads one artifact, bounded, and holds it to the receipt:
// its length and digest. The client checks the runner's Digest header on
// the way; this checks the receipt too, so a body that matches neither is
// refused either way.
func fetchArtifact(ctx context.Context, reader harness.ArtifactReader, attemptID string, ref runner.Artifact, limit int64) ([]byte, error) {
	if ref.Length > limit {
		return nil, unusable("%s is %d bytes, over its %d-byte bound", ref.Name, ref.Length, limit)
	}
	var buf bytes.Buffer
	served, err := reader.Artifact(ctx, attemptID, ref.ID, &boundedWriter{w: &buf, remaining: limit})
	if errors.Is(err, errTooLarge) {
		return nil, unusable("%s exceeds its %d-byte bound", ref.Name, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("fetching %s from the runner: %w", ref.Name, err)
	}
	data := buf.Bytes()
	got := digest(data)
	switch {
	case ref.Length > 0 && int64(len(data)) != ref.Length:
		return nil, unusable("%s is %d bytes, and the receipt says %d", ref.Name, len(data), ref.Length)
	case stripSHA256(ref.Digest) != "" && stripSHA256(ref.Digest) != got:
		return nil, unusable("%s hashes to %s, and the receipt says %s", ref.Name, got, ref.Digest)
	case stripSHA256(served.Digest) != "" && stripSHA256(served.Digest) != got:
		return nil, unusable("%s hashes to %s, and the runner served %s", ref.Name, got, served.Digest)
	}
	return data, nil
}

var errTooLarge = errors.New("artifact exceeds its bound")

// boundedWriter refuses bytes past a limit, so a runner that announced one
// length and streams another cannot fill memory.
type boundedWriter struct {
	w         io.Writer
	remaining int64
}

func (b *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > b.remaining {
		return 0, errTooLarge
	}
	n, err := b.w.Write(p)
	b.remaining -= int64(n)
	return n, err
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func stripSHA256(d string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "sha256:"))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
