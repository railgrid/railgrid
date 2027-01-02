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

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

// repos admits Repositories the agent can read, and serves files.
type repos struct {
	readable map[string]bool
	files    map[string][]byte
	tampered bool
}

func (r *repos) Check(_ context.Context, _ string, _ *agentsv1alpha1.Agent, ref string) (repository.Target, error) {
	if !r.readable[ref] {
		return repository.Target{}, errors.New("forbidden")
	}
	return repository.Target{Name: ref}, nil
}

func (r *repos) Read(_ context.Context, _ string, run *agentsv1alpha1.Run, name string) (agentsv1alpha1.RunArtifact, []byte, error) {
	receipt, ok := repository.Receipt(run, name)
	if !ok {
		return receipt, nil, repository.ErrNoArtifact
	}
	if r.tampered {
		return receipt, nil, repository.ErrIntegrity
	}
	return receipt, r.files[name], nil
}

func harnessAgent() *agentsv1alpha1.Agent {
	a := agent()
	a.Spec.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{}}
	return a
}

func repositoryFixture(r *repos, objects ...client.Object) fixture {
	c := fakes.Client(objects...)
	turns := assistantmemory.New()
	return fixture{server: New(Options{Clusters: fakes.Manager{C: c}, Store: memory.New(), Turns: turns, Repositories: r}), client: c, turns: turns}
}

func TestRunTakesARepository(t *testing.T) {
	f := repositoryFixture(&repos{readable: map[string]bool{"app": true}}, harnessAgent())
	upper := strings.Repeat("A", 40)
	w := f.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"fix it","repository":{"repositoryRef":"app","baseCommit":"`+upper+`","pullRequest":{"title":"Fix it"},"artifacts":[{"name":"report","path":"artifacts/report.md"}]}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	var out runResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	var run agentsv1alpha1.Run
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: out.RunID}, &run); err != nil {
		t.Fatal(err)
	}
	if r := run.Spec.Repository; r == nil || r.BaseCommit != strings.ToLower(upper) || r.PullRequest.Title != "Fix it" || len(r.Artifacts) != 1 {
		t.Fatalf("repository %+v", run.Spec.Repository)
	}

	for body, code := range map[string]int{
		// a Repository the agent cannot read
		`{"task":"x","repository":{"repositoryRef":"secret","baseCommit":"` + strings.Repeat("a", 40) + `"}}`: http.StatusConflict,
		// not a commit
		`{"task":"x","repository":{"repositoryRef":"app","baseCommit":"main"}}`: http.StatusBadRequest,
		// a runner's own name
		`{"task":"x","repository":{"repositoryRef":"app","baseCommit":"` + strings.Repeat("a", 40) + `","artifacts":[{"name":"git-result.json","path":"artifacts/x"}]}}`: http.StatusBadRequest,
	} {
		if w := f.call(t, http.MethodPost, "agents", "helper", "run", "", body); w.Code != code {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, code)
		}
	}

	// A Model agent takes none.
	g := repositoryFixture(&repos{readable: map[string]bool{"app": true}}, agent())
	if w := g.call(t, http.MethodPost, "agents", "helper", "run", "", `{"task":"x","repository":{"repositoryRef":"app","baseCommit":"`+strings.Repeat("a", 40)+`"}}`); w.Code != http.StatusBadRequest {
		t.Errorf("a Model agent took a repository run: %d", w.Code)
	}
}

func TestRunArtifacts(t *testing.T) {
	data := []byte("# report\n")
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "helper-1"},
		Spec:       agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: agentsv1alpha1.RunTriggerAPI},
		Status: agentsv1alpha1.RunStatus{Phase: agentsv1alpha1.RunPhaseSucceeded, Artifacts: []agentsv1alpha1.RunArtifact{
			{Name: "report", Digest: "d1", Size: int64(len(data)), MediaType: "text/markdown"},
		}},
	}
	r := &repos{files: map[string][]byte{"report": data}}
	f := repositoryFixture(r, harnessAgent(), run)

	w := f.call(t, http.MethodGet, "runs", "helper-1", "artifact-list", "", "")
	var list struct {
		Items []artifactReceipt `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != http.StatusOK || err != nil || len(list.Items) != 1 || list.Items[0].Name != "report" || list.Items[0].Digest != "d1" {
		t.Fatalf("artifacts: %d %s", w.Code, w.Body)
	}

	w = f.call(t, http.MethodPost, "runs", "helper-1", "artifact", "", `{"name":"report"}`)
	var one artifactResponse
	if err := json.Unmarshal(w.Body.Bytes(), &one); w.Code != http.StatusOK || err != nil {
		t.Fatalf("artifact: %d %s", w.Code, w.Body)
	}
	if got, _ := base64.StdEncoding.DecodeString(one.Data); string(got) != string(data) || one.Digest != "d1" || one.MediaType != "text/markdown" {
		t.Fatalf("artifact %+v", one)
	}
	if w := f.call(t, http.MethodPost, "runs", "helper-1", "artifact", "", `{"name":"other"}`); w.Code != http.StatusNotFound {
		t.Errorf("a name never kept: %d", w.Code)
	}
	if w := f.call(t, http.MethodPost, "runs", "helper-1", "artifact", "", `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("no name: %d", w.Code)
	}
	if w := f.call(t, http.MethodGet, "runs", "helper-1", "artifact", "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET artifact: %d", w.Code)
	}
	r.tampered = true
	if w := f.call(t, http.MethodPost, "runs", "helper-1", "artifact", "", `{"name":"report"}`); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "report\\n") {
		t.Errorf("bytes that no longer match were served: %d %s", w.Code, w.Body)
	}
	if w := f.call(t, http.MethodGet, "runs", "nobody", "artifact-list", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("a missing run: %d", w.Code)
	}
}
