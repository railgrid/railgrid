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

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const (
	base   = "1111111111111111111111111111111111111111"
	commit = "2222222222222222222222222222222222222222"
	tree   = "3333333333333333333333333333333333333333"
	other  = "4444444444444444444444444444444444444444"
)

// fakeCode is the code add-on's verbs, recording what was asked.
type fakeCode struct {
	mu        sync.Mutex
	minted    int
	staged    []Snapshot
	published []string
	created   []PullRequestInput
	found     int
	tokens    []string
	// head is the branch's head as the forge has it.
	head map[string]string
	// publishErr fails the next publishes; publishLands makes a failed one
	// land anyway (its answer lost).
	publishErr   []error
	publishLands bool
	pr           *PullRequest
}

func newFakeCode() *fakeCode { return &fakeCode{head: map[string]string{}} }

func (f *fakeCode) Resolve(_ context.Context, cfg *rest.Config, name string) (Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, cfg.BearerToken)
	return Target{Name: name, UID: "repo-uid", ConnectionUID: "conn-uid", Slug: "octo/app", DefaultBranch: "main"}, nil
}

func (f *fakeCode) MintCloneToken(context.Context, *rest.Config, Target) (CloneToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.minted++
	return CloneToken{RemoteURL: "https://github.com/octo/app.git", Username: "x-access-token", Token: "clone-" + string(rune('0'+f.minted))}, nil
}

func (f *fakeCode) StageSnapshot(_ context.Context, _ *rest.Config, _ Target, s Snapshot) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.staged = append(f.staged, s)
	return digest(s.Bundle), nil
}

func (f *fakeCode) BranchHead(_ context.Context, _ *rest.Config, _ Target, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.head[branch], nil
}

func (f *fakeCode) PublishSnapshot(_ context.Context, _ *rest.Config, _ Target, ref string, _ Snapshot, branch, expected string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if expected != f.head[branch] {
		return &verbcall.Error{Code: "upstream_outcome_unconfirmed"}
	}
	f.published = append(f.published, branch+"@"+ref)
	if len(f.publishErr) > 0 {
		err := f.publishErr[0]
		f.publishErr = f.publishErr[1:]
		if f.publishLands {
			f.head[branch] = commit
		}
		return err
	}
	f.head[branch] = commit
	return nil
}

func (f *fakeCode) FindPullRequest(context.Context, *rest.Config, Target, PullRequestInput) (*PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.found++
	return f.pr, nil
}

func (f *fakeCode) CreatePullRequest(_ context.Context, _ *rest.Config, _ Target, in PullRequestInput) (PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, in)
	f.pr = &PullRequest{Number: 7, URL: "https://github.com/octo/app/pull/7", Head: in.Head, Base: in.Base, Commit: in.Commit}
	return *f.pr, nil
}

// fakeRunner serves an attempt's artifacts.
type fakeRunner struct {
	files map[string][]byte
	// serve replaces what is served for an id.
	serve   map[string][]byte
	fetches int
}

func (r *fakeRunner) Artifact(_ context.Context, _, id string, w io.Writer) (runner.Artifact, error) {
	r.fetches++
	data, ok := r.serve[id]
	if !ok {
		data, ok = r.files[id]
	}
	if !ok {
		return runner.Artifact{}, errors.New("no such artifact")
	}
	if _, err := w.Write(data); err != nil {
		return runner.Artifact{}, err
	}
	return runner.Artifact{ID: id, Digest: "sha256:" + digest(data), Length: int64(len(data))}, nil
}

type minter struct{ n int }

func (m *minter) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	m.n++
	return "agent-token", time.Now().Add(time.Hour), nil
}

// attempt is a completed repository attempt: its receipt artifacts, the
// files behind them, and the turn that carries them.
func attempt(t *testing.T, noChanges bool, extra map[string][]byte) (harness.Result, map[string][]byte) {
	t.Helper()
	bundle := []byte("PACK the snapshot bundle")
	doc := map[string]any{"version": "git-result/v1", "taskID": "att-1", "attemptID": "att-1", "attemptEpoch": 1, "baseCommit": base, "noChanges": noChanges}
	if !noChanges {
		doc["commit"], doc["tree"], doc["bundleSHA256"] = commit, tree, digest(bundle)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"id-json": raw}
	out := harness.Result{TaskID: "att-1", AttemptID: "att-1", Epoch: 1, RepositoryID: "code-repo-uid", BaseCommit: base, Final: "done", Edge: "box", Harness: "claude"}
	out.Artifacts = append(out.Artifacts, runner.Artifact{ID: "id-json", Name: agentsv1alpha1.ArtifactGitResult, Digest: "sha256:" + digest(raw), Length: int64(len(raw)), MediaType: "application/json"})
	if !noChanges {
		files["id-bundle"] = bundle
		out.Artifacts = append(out.Artifacts, runner.Artifact{ID: "id-bundle", Name: agentsv1alpha1.ArtifactGitBundle, Digest: "sha256:" + digest(bundle), Length: int64(len(bundle))})
	}
	for name, data := range extra {
		files["id-"+name] = data
		out.Artifacts = append(out.Artifacts, runner.Artifact{ID: "id-" + name, Name: name, Digest: "sha256:" + digest(data), Length: int64(len(data)), MediaType: "text/plain"})
	}
	return out, files
}

func turnOf(t *testing.T, out harness.Result) assistant.Turn {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return assistant.Turn{Cluster: fakes.Cluster, ID: "turn-1", Status: assistant.TurnCompleted, Result: raw}
}

type world struct {
	results *Results
	code    *fakeCode
	runner  *fakeRunner
	blobs   *objectstore.Memory
	c       client.Client
	mint    *minter
}

func newWorld(t *testing.T, files map[string][]byte, repo *agentsv1alpha1.RunRepository) *world {
	t.Helper()
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "agent-uid"}}
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "coder-1", UID: "run-uid"},
		Spec:       agentsv1alpha1.RunSpec{AgentRef: "coder", Trigger: agentsv1alpha1.RunTriggerAPI, Repository: repo},
		Status:     agentsv1alpha1.RunStatus{Phase: agentsv1alpha1.RunPhaseRunning},
	}
	w := &world{code: newFakeCode(), runner: &fakeRunner{files: files, serve: map[string][]byte{}}, blobs: objectstore.NewMemory(), c: fakes.Client(agent, run), mint: &minter{}}
	w.results = &Results{
		Identities: w.mint,
		Config:     func(_, bearer string) *rest.Config { return &rest.Config{Host: "https://kcp", BearerToken: bearer} },
		Blobs:      w.blobs,
		Code:       w.code,
		Artifacts: func(cfg *rest.Config, edge runnerclient.EdgeRef) (harness.ArtifactReader, error) {
			if cfg.BearerToken != "agent-token" || edge.Edge != "box" || edge.Harness != "claude" || edge.Cluster != fakes.Cluster {
				t.Errorf("the runner was reached as %q at %+v", cfg.BearerToken, edge)
			}
			return w.runner, nil
		},
	}
	return w
}

func (w *world) run(t *testing.T) *agentsv1alpha1.Run {
	t.Helper()
	var run agentsv1alpha1.Run
	if err := w.c.Get(context.Background(), types.NamespacedName{Name: "coder-1"}, &run); err != nil {
		t.Fatal(err)
	}
	return &run
}

func repoSpec() *agentsv1alpha1.RunRepository {
	return &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: base, PullRequest: &agentsv1alpha1.RunPullRequestSpec{Title: "Do the thing"},
		Artifacts: []agentsv1alpha1.RunArtifactSpec{{Name: "report", Path: "artifacts/report.md"}}}
}

func TestPrepareMintsACloneTokenPerDispatch(t *testing.T) {
	w := newWorld(t, nil, repoSpec())
	cfg := &rest.Config{Host: "https://kcp/clusters/x", BearerToken: "agent-token"}
	first, err := w.results.Prepare(context.Background(), cfg, w.run(t))
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.results.Prepare(context.Background(), cfg, w.run(t))
	if err != nil {
		t.Fatal(err)
	}
	if w.code.minted != 2 || first.Source.Token == second.Source.Token {
		t.Fatalf("minted %d tokens (%q, %q); want one per dispatch", w.code.minted, first.Source.Token, second.Source.Token)
	}
	if first.RepositoryID != "code-repo-uid" || first.BaseCommit != base || first.Source.RemoteURL != "https://github.com/octo/app.git" {
		t.Fatalf("prepared %+v", first)
	}
	if len(first.Artifacts) != 1 || !first.Artifacts[0].CollectOnCompletion || first.Artifacts[0].Path != "artifacts/report.md" {
		t.Fatalf("artifacts %+v", first.Artifacts)
	}
	for _, token := range w.code.tokens {
		if token != "agent-token" {
			t.Fatalf("code was called with %q, not the agent's token", token)
		}
	}
	// Nothing of the token is on the Run.
	raw, _ := json.Marshal(w.run(t))
	if strings.Contains(string(raw), "clone-") {
		t.Fatal("the clone token reached the Run")
	}
}

func TestSettlePublishesOnceAndKeepsArtifacts(t *testing.T) {
	out, files := attempt(t, false, map[string][]byte{"report": []byte("# report\n")})
	w := newWorld(t, files, repoSpec())
	ctx := context.Background()
	s, err := w.results.Settle(ctx, w.c, fakes.Cluster, w.run(t), turnOf(t, out))
	if err != nil || s.Unusable != "" {
		t.Fatalf("settle: %v %q", err, s.Unusable)
	}
	r := s.Result
	if r.Commit != commit || r.Tree != tree || r.BaseCommit != base || r.Branch != "agents/coder-1" || r.PullRequest == nil || r.PullRequest.Number != 7 || r.PullRequest.Base != "main" {
		t.Fatalf("result %+v", r)
	}
	if r.BundleDigest != digest(files["id-bundle"]) || r.ResultDigest != digest(files["id-json"]) || r.SnapshotRef == "" {
		t.Fatalf("digests %+v", r)
	}
	if len(w.code.staged) != 1 || len(w.code.published) != 1 || len(w.code.created) != 1 {
		t.Fatalf("staged %d, published %d, opened %d", len(w.code.staged), len(w.code.published), len(w.code.created))
	}
	if got := w.code.staged[0]; got.Commit != commit || got.Tree != tree || got.BaseCommit != base || string(got.Bundle) != string(files["id-bundle"]) {
		t.Fatalf("staged %+v", got)
	}
	names := map[string]bool{}
	for _, a := range s.Artifacts {
		names[a.Name] = true
	}
	if !names[agentsv1alpha1.ArtifactGitResult] || !names[agentsv1alpha1.ArtifactGitBundle] || !names["report"] {
		t.Fatalf("kept %v", names)
	}
	run := w.run(t)
	if !controllerutil.ContainsFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer) {
		t.Fatal("the Run is not held for its artifacts")
	}

	// Served from what was kept, checked against the receipt.
	run.Status.Artifacts = s.Artifacts
	receipt, data, err := w.results.Read(ctx, fakes.Cluster, run, "report")
	if err != nil || string(data) != "# report\n" || receipt.Digest != digest(data) {
		t.Fatalf("read %v %q", err, data)
	}
	if _, _, err := w.results.Read(ctx, fakes.Cluster, run, "nope"); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("an artifact never kept: %v", err)
	}

	// Settled again (another replica, the reconciler after the hook): the
	// facts on the Run stop it from doing anything twice.
	run = w.run(t)
	fetches := w.runner.fetches
	if _, err := w.results.Settle(ctx, w.c, fakes.Cluster, run, turnOf(t, out)); err != nil {
		t.Fatal(err)
	}
	if len(w.code.staged) != 1 || len(w.code.published) != 1 || w.runner.fetches != fetches {
		t.Fatalf("settled twice: staged %d, published %d, fetched %d more", len(w.code.staged), len(w.code.published), w.runner.fetches-fetches)
	}
	// The pull request is looked for before one is opened.
	if len(w.code.created) != 1 || w.code.found < 2 {
		t.Fatalf("opened %d pull requests after %d lookups", len(w.code.created), w.code.found)
	}

	// Deleting the run deletes what it kept.
	if err := w.results.Forget(ctx, fakes.Cluster, run); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.results.Read(ctx, fakes.Cluster, run, "report"); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("after forgetting: %v", err)
	}
}

func TestSettleRetriesWithoutPublishingTwice(t *testing.T) {
	out, files := attempt(t, false, nil)
	w := newWorld(t, files, &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: base, Branch: "feature/x"})
	ctx := context.Background()
	// The first publish fails before it lands.
	w.code.publishErr = []error{&verbcall.Error{Code: "upstream_outcome_unconfirmed", Retryable: true}}
	if _, err := w.results.Settle(ctx, w.c, fakes.Cluster, w.run(t), turnOf(t, out)); err == nil {
		t.Fatal("a failed publish settled the run")
	}
	s, err := w.results.Settle(ctx, w.c, fakes.Cluster, w.run(t), turnOf(t, out))
	if err != nil || s.Result.Branch != "feature/x" {
		t.Fatalf("retry: %v %+v", err, s.Result)
	}
	if len(w.code.staged) != 1 {
		t.Fatalf("staged %d times; the staged snapshot is recorded on the Run", len(w.code.staged))
	}

	// One whose answer was lost, while it landed: the branch says so.
	out2, files2 := attempt(t, false, nil)
	w2 := newWorld(t, files2, &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: base})
	w2.code.publishErr, w2.code.publishLands = []error{errors.New("connection reset")}, true
	s2, err := w2.results.Settle(ctx, w2.c, fakes.Cluster, w2.run(t), turnOf(t, out2))
	if err != nil || s2.Result.Branch != "agents/coder-1" || len(w2.code.published) != 1 {
		t.Fatalf("lost answer: %v %+v, published %d", err, s2.Result, len(w2.code.published))
	}

	// Permanent push rejection/forbidden fails the Run immediately without retrying.
	out3, files3 := attempt(t, false, nil)
	w3 := newWorld(t, files3, &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: base})
	w3.code.publishErr = []error{&verbcall.Error{Code: "push_forbidden", Message: "connection credential cannot push to octo/app"}}
	s3, err := w3.results.Settle(ctx, w3.c, fakes.Cluster, w3.run(t), turnOf(t, out3))
	if err != nil || !strings.Contains(s3.Unusable, "cannot push to octo/app") {
		t.Fatalf("push_forbidden settle = (%+v, %v), want Unusable with reason", s3, err)
	}
}

func TestSettleRefusesWhatIsNotThisRunsResult(t *testing.T) {
	for name, tamper := range map[string]func(out *harness.Result, files map[string][]byte, r *fakeRunner){
		"bundle that is not the one described": func(_ *harness.Result, files map[string][]byte, _ *fakeRunner) {
			files["id-bundle"] = []byte("PACK something else")
		},
		"bytes that are not the receipt's": func(_ *harness.Result, _ map[string][]byte, r *fakeRunner) {
			r.serve["id-bundle"] = []byte("PACK swapped in transit")
		},
		"another attempt's result": func(out *harness.Result, _ map[string][]byte, _ *fakeRunner) {
			out.AttemptID, out.TaskID = "att-2", "att-2"
		},
		"another base": func(out *harness.Result, _ map[string][]byte, _ *fakeRunner) {
			out.BaseCommit = other
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, files := attempt(t, false, nil)
			w := newWorld(t, files, repoSpec())
			tamper(&out, files, w.runner)
			if name == "bundle that is not the one described" {
				// The receipt agrees with the swapped bytes; the document
				// does not.
				for i := range out.Artifacts {
					if out.Artifacts[i].ID == "id-bundle" {
						out.Artifacts[i].Digest, out.Artifacts[i].Length = "sha256:"+digest(files["id-bundle"]), int64(len(files["id-bundle"]))
					}
				}
			}
			s, err := w.results.Settle(context.Background(), w.c, fakes.Cluster, w.run(t), turnOf(t, out))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(s.Unusable, ErrUnusable.Error()) {
				t.Fatalf("settled as %+v", s)
			}
			if len(w.code.staged)+len(w.code.published) != 0 {
				t.Fatal("an unusable result reached the code add-on")
			}
		})
	}
}

func TestSettleNoChangesPublishesNothing(t *testing.T) {
	out, files := attempt(t, true, nil)
	w := newWorld(t, files, repoSpec())
	s, err := w.results.Settle(context.Background(), w.c, fakes.Cluster, w.run(t), turnOf(t, out))
	if err != nil || s.Unusable != "" || !s.Result.NoChanges || s.Result.Commit != "" {
		t.Fatalf("settle: %v %+v", err, s)
	}
	if len(w.code.staged)+len(w.code.published)+len(w.code.created) != 0 {
		t.Fatal("nothing changed, and something was published")
	}
}

func TestSettleRefusesABranchSomebodyElsesCommitIsOn(t *testing.T) {
	out, files := attempt(t, false, nil)
	w := newWorld(t, files, repoSpec())
	w.code.head["agents/coder-1"] = other
	s, err := w.results.Settle(context.Background(), w.c, fakes.Cluster, w.run(t), turnOf(t, out))
	if err != nil || !strings.Contains(s.Unusable, "branch agents/coder-1 is at "+other) {
		t.Fatalf("settle: %v %+v", err, s)
	}
	if len(w.code.published) != 0 {
		t.Fatal("published over somebody else's branch")
	}
}

func TestReadRefusesBytesThatChanged(t *testing.T) {
	out, files := attempt(t, false, map[string][]byte{"report": []byte("fine")})
	w := newWorld(t, files, repoSpec())
	ctx := context.Background()
	s, err := w.results.Settle(ctx, w.c, fakes.Cluster, w.run(t), turnOf(t, out))
	if err != nil {
		t.Fatal(err)
	}
	run := w.run(t)
	run.Status.Artifacts = s.Artifacts
	if err := w.blobs.Put(ctx, Key(fakes.Cluster, run, "report"), []byte("evil")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.results.Read(ctx, fakes.Cluster, run, "report"); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("changed bytes were served: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	ok := func(r agentsv1alpha1.RunRepository) *agentsv1alpha1.RunRepository { return &r }
	good := agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: strings.ToUpper(base)}
	got, err := Normalize(ok(good))
	if err != nil || got.BaseCommit != base {
		t.Fatalf("normalize: %v %+v", err, got)
	}
	for name, r := range map[string]agentsv1alpha1.RunRepository{
		"short commit":          {RepositoryRef: "app", BaseCommit: "abc"},
		"no repository":         {BaseCommit: base},
		"two-line message":      {RepositoryRef: "app", BaseCommit: base, CommitMessage: "a\nb"},
		"bad branch":            {RepositoryRef: "app", BaseCommit: base, Branch: "a..b"},
		"reserved artifact":     {RepositoryRef: "app", BaseCommit: base, Artifacts: []agentsv1alpha1.RunArtifactSpec{{Name: "git-result.bundle", Path: "artifacts/x"}}},
		"artifact outside":      {RepositoryRef: "app", BaseCommit: base, Artifacts: []agentsv1alpha1.RunArtifactSpec{{Name: "x", Path: "src/x"}}},
		"artifact traversal":    {RepositoryRef: "app", BaseCommit: base, Artifacts: []agentsv1alpha1.RunArtifactSpec{{Name: "x", Path: "artifacts/../x"}}},
		"hidden artifact":       {RepositoryRef: "app", BaseCommit: base, Artifacts: []agentsv1alpha1.RunArtifactSpec{{Name: "x", Path: "artifacts/.env"}}},
		"pull request no title": {RepositoryRef: "app", BaseCommit: base, PullRequest: &agentsv1alpha1.RunPullRequestSpec{}},
	} {
		if _, err := Normalize(ok(r)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
