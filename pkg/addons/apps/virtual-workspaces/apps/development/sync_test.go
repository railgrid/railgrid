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

package development

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"

	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// tree is a working copy in memory.
type tree struct {
	mu          sync.Mutex
	revision    uint64
	files       map[string]string
	binaries    map[string][]byte
	deletions   []string
	change      *SourceChange
	checkpoints []SourceChange
}

func (t *tree) SourceRevision(context.Context, Scope) (uint64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.revision, nil
}

func (t *tree) Read(_ context.Context, _ Scope, maxText int64) (Tree, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := Tree{SourceRevision: t.revision}
	for p, content := range t.files {
		out.Files = append(out.Files, TreeFile{Path: p, Content: content, Size: int64(len(content)), Truncated: int64(len(content)) > maxText})
	}
	for p, data := range t.binaries {
		out.Files = append(out.Files, TreeFile{Path: p, Binary: true, Size: int64(len(data))})
	}
	return out, nil
}

func (t *tree) ReadBinary(_ context.Context, _ Scope, revision uint64, paths []string, _ int64) (map[string][]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if revision != t.revision {
		return nil, ErrRevisionChanged
	}
	out := map[string][]byte{}
	for _, p := range paths {
		out[p] = t.binaries[p]
	}
	return out, nil
}

func (t *tree) SourceDeletions(_ context.Context, _ Scope, revision uint64) ([]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if revision != t.revision {
		return nil, ErrRevisionChanged
	}
	return t.deletions, nil
}

func (t *tree) LastSourceChange(context.Context, Scope) (*SourceChange, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.change, nil
}

func (t *tree) RecordPreviewCheckpoint(_ context.Context, _ Scope, change SourceChange) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.checkpoints = append(t.checkpoints, change)
	return nil
}

type sentSync struct {
	Files                []syncFile `json:"files"`
	DeletedPaths         []string   `json:"deletePaths"`
	SourceRevision       uint64     `json:"sourceRevision"`
	SourceDigest         string     `json:"sourceDigest"`
	ExplicitSourceDigest string     `json:"explicitSourceDigest"`
	Restart              string     `json:"restart"`
}

func sentSyncs(t *testing.T, calls []call) map[string]sentSync {
	t.Helper()
	out := map[string]sentSync{}
	for _, c := range calls {
		if c.Verb != verbSync {
			continue
		}
		var s sentSync
		if err := json.Unmarshal(c.Body, &s); err != nil {
			t.Fatal(err)
		}
		out[c.Component] = s
	}
	return out
}

// The working copy is routed by component directory, the prefix stripped;
// a file outside every component goes nowhere, and a removed path is a hint
// to its component. Every component synced, the checkpoint is recorded with
// the change that wrote the revision.
func TestSyncRoutesTheWorkingCopy(t *testing.T) {
	wc := &tree{
		revision: 7,
		files: map[string]string{
			"api/go.mod": "module api", "api/main.go": "package main",
			"web/package.json": "{}", "web/src/app.js": "x", "README.md": "# shop",
		},
		deletions: []string{"web/old.js", "api/main.go"},
		change:    &SourceChange{ThreadID: "t1", RunID: "r1", SourceRevision: 7},
	}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) {
		return http.StatusOK, `{"phase":"Synced","sourceRevision":7}`
	}

	var got syncAnswer
	result(t, e.syncNow(), &got)
	sent := sentSyncs(t, e.runtime.recorded())
	paths := func(s sentSync) []string {
		var out []string
		for _, f := range s.Files {
			out = append(out, f.Path)
		}
		return out
	}
	if got, want := paths(sent["api"]), []string{"go.mod", "main.go"}; !sameSet(got, want) {
		t.Errorf("api got %v, want %v", got, want)
	}
	if got, want := paths(sent["web"]), []string{"package.json", "src/app.js"}; !sameSet(got, want) {
		t.Errorf("web got %v, want %v", got, want)
	}
	// api/main.go is present, so its deletion is history, not a hint.
	if !reflect.DeepEqual(sent["web"].DeletedPaths, []string{"old.js"}) || len(sent["api"].DeletedPaths) != 0 {
		t.Errorf("deletions api %v web %v", sent["api"].DeletedPaths, sent["web"].DeletedPaths)
	}
	if sent["api"].SourceRevision != 7 || sent["api"].Restart != "auto" || sent["api"].SourceDigest != syncDigest(sent["api"].Files) || sent["api"].ExplicitSourceDigest != "" {
		t.Errorf("api sync %+v", sent["api"])
	}
	if got.Target.ResourceName != "shop-dev" || !strings.Contains(string(got.Result), `"api"`) {
		t.Errorf("answer %+v", got)
	}
	if !reflect.DeepEqual(wc.checkpoints, []SourceChange{{ThreadID: "t1", RunID: "r1", SourceRevision: 7}}) {
		t.Errorf("checkpoints %+v", wc.checkpoints)
	}
	// Regression check: 300 KiB text files sync through, while files above
	// maxTextBytes (2 MiB) are skipped and fall back to explicitSourceDigest.
	wc.revision = 8
	wc.change.SourceRevision = 8
	wc.files["web/templates.json"] = strings.Repeat("t", 300<<10)
	wc.files["web/big.txt"] = strings.Repeat("x", maxTextBytes+1)
	var skippedResp syncAnswer
	result(t, e.syncNow(), &skippedResp)
	resMap := map[string]json.RawMessage{}
	_ = json.Unmarshal(skippedResp.Result, &resMap)
	if strings.Contains(string(resMap["web"]), `"templates.json"`) {
		t.Errorf("expected 300 KiB templates.json to sync, got skipped %s", resMap["web"])
	}
	if !strings.Contains(string(resMap["web"]), `"big.txt"`) {
		t.Errorf("expected big.txt in web skipped list, got %s", resMap["web"])
	}
	afterSkip := sentSyncs(t, e.runtime.recorded())
	if !sameSet(paths(afterSkip["web"]), []string{"package.json", "src/app.js", "templates.json"}) {
		t.Errorf("web synced files = %v, want templates.json included", paths(afterSkip["web"]))
	}
	if afterSkip["web"].ExplicitSourceDigest == "" || afterSkip["web"].SourceDigest != "" {
		t.Errorf("expected explicitSourceDigest when files are skipped, got %+v", afterSkip["web"])
	}
}

// A component whose toolchain's manifest is missing is refused before the
// sandbox is reached, as is a working copy with nothing under a component.
func TestSyncPreconditions(t *testing.T) {
	wc := &tree{revision: 1, files: map[string]string{"api/main.go": "package main", "web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	if verr := failure(t, e.syncNow(), http.StatusUnprocessableEntity); !strings.Contains(verr.Message, `component "api" has no go.mod`) {
		t.Errorf("error %q", verr.Message)
	}

	wc.files = map[string]string{"README.md": "# shop"}
	if verr := failure(t, e.syncNow(), http.StatusUnprocessableEntity); !strings.Contains(verr.Message, "api → api/, web → web/") {
		t.Errorf("error %q", verr.Message)
	}
	if calls := e.runtime.recorded(); len(calls) != 0 {
		t.Errorf("the sandbox was reached: %+v", calls)
	}
}

// A sync that outlasts one request through kcp (a dependency install past
// its one-minute deadline, answered 504) is sent again, the same revision
// and digest, until the agent answers it.
func TestSyncOutlivesARequest(t *testing.T) {
	syncResendPause = time.Millisecond
	t.Cleanup(func() { syncResendPause = time.Second })
	wc := &tree{revision: 5, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	cut := 2
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbSync && c.Component == "web" && cut > 0 {
			cut--
			return http.StatusGatewayTimeout, `{"kind":"Status","status":"Failure","message":"Timeout: request did not complete within the allotted timeout","reason":"Timeout","code":504}`
		}
		return http.StatusOK, `{"phase":"Synced","sourceRevision":5}`
	}
	result(t, e.syncNow(), nil)
	var webSyncs []string
	for _, c := range e.runtime.recorded() {
		if c.Verb == verbSync && c.Component == "web" {
			webSyncs = append(webSyncs, string(c.Body))
		}
	}
	if len(webSyncs) != 3 || webSyncs[0] != webSyncs[2] {
		t.Fatalf("web was sent %d syncs, want the same one 3 times: %v", len(webSyncs), webSyncs)
	}
	if len(wc.checkpoints) != 1 || wc.checkpoints[0].SourceRevision != 5 {
		t.Errorf("checkpoints %+v", wc.checkpoints)
	}
}

// An agent that applied a newer revision from elsewhere refuses the sync;
// numbering continues after its applied revision, once, and is kept.
func TestSyncRenumbersAfterARevisionConflict(t *testing.T) {
	wc := &tree{revision: 3, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) {
		switch {
		case c.Verb == verbProcess:
			return http.StatusOK, `{"sourceRevision":9}`
		case c.Component == "api" && strings.Contains(string(c.Body), `"sourceRevision":3`):
			return http.StatusConflict, "revision 3 is older than the applied revision 9"
		}
		return http.StatusOK, `{"phase":"Synced"}`
	}
	result(t, e.syncNow(), nil)
	if sent := sentSyncs(t, e.runtime.recorded()); sent["api"].SourceRevision != 10 || sent["web"].SourceRevision != 3 {
		t.Errorf("revisions api %d web %d, want 10 and 3", sent["api"].SourceRevision, sent["web"].SourceRevision)
	}

	// The offset is the development reconciler's to record
	// (status.development); once it is, the next revision of the working
	// copy is sent past the agent's.
	p := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, p); err != nil {
		t.Fatal(err)
	}
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Components: []appsv1alpha1.ProjectDevelopmentComponentStatus{{Name: "api", RevisionOffset: 7}}}
	if err := e.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	wc.mu.Lock()
	wc.revision = 4
	wc.mu.Unlock()
	result(t, e.syncNow(), nil)
	if sent := sentSyncs(t, e.runtime.recorded()); sent["api"].SourceRevision != 11 {
		t.Errorf("api revision %d, want 11", sent["api"].SourceRevision)
	}
}

// A binary goes base64 to an agent that takes it, and is reported skipped to
// one that does not.
func TestSyncBinaries(t *testing.T) {
	wc := &tree{
		revision: 1,
		files:    map[string]string{"api/go.mod": "m", "web/package.json": "{}"},
		binaries: map[string][]byte{"web/logo.png": {0x89, 'P', 'N', 'G'}, "api/data.bin": {0, 1}},
	}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbProcess {
			if c.Component == "web" {
				return http.StatusOK, `{"syncEncodings":["utf-8","base64"]}`
			}
			return http.StatusOK, `{}`
		}
		return http.StatusOK, `{"phase":"Synced"}`
	}
	var got syncAnswer
	result(t, e.syncNow(), &got)
	sent := sentSyncs(t, e.runtime.recorded())
	var logo *syncFile
	for i, f := range sent["web"].Files {
		if f.Path == "logo.png" {
			logo = &sent["web"].Files[i]
		}
	}
	if logo == nil || logo.Encoding != encodingBase64 || logo.Content != base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G'}) {
		t.Errorf("web files %+v, want logo.png in base64", sent["web"].Files)
	}
	for _, f := range sent["api"].Files {
		if f.Path == "data.bin" {
			t.Errorf("api got the binary its agent does not take")
		}
	}
	var results map[string]struct {
		Skipped []skippedFile `json:"skipped"`
	}
	if err := json.Unmarshal(got.Result, &results); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(results["api"].Skipped, []skippedFile{{Path: "data.bin", Reason: skipBinaryUnsupported}}) || len(results["web"].Skipped) != 0 {
		t.Errorf("skipped %+v", results)
	}
}

// One component accepting the sync before another fails is a partial sync,
// never retried as if nothing happened.
func TestSyncPartial(t *testing.T) {
	wc := &tree{revision: 1, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{SourceTree: wc}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) {
		if c.Component == "web" {
			return http.StatusInternalServerError, "disk full"
		}
		return http.StatusOK, `{"phase":"Synced"}`
	}
	if verr := failure(t, e.syncNow(), http.StatusBadGateway); !strings.Contains(verr.Message, "components api accepted the workspace") {
		t.Errorf("error %q", verr.Message)
	}
	if len(wc.checkpoints) != 0 {
		t.Errorf("a partial sync recorded a checkpoint")
	}
}

func TestRouteAndSelect(t *testing.T) {
	components := map[string]templateinfo.Component{"app": {WorkspacePath: "."}}
	files := []syncFile{{Path: "a"}, {Path: "b/c"}}
	if got := routeFiles(files, components)["app"]; len(got) != 2 {
		t.Errorf("a root component got %v", got)
	}
	text := []syncFile{{Path: "t", Content: strings.Repeat("x", bundleMaxBytes-10)}}
	selected, dropped := selectBinaryPaths(text, []binaryCandidate{{Path: "small", DecodedSize: 5}, {Path: "big", DecodedSize: 100}, {Path: "tiny", DecodedSize: 4}})
	if !reflect.DeepEqual(selected, []string{"small", "tiny"}) || !reflect.DeepEqual(dropped, []string{"big"}) {
		t.Errorf("selected %v dropped %v", selected, dropped)
	}
	if !startCommandHandlesMissingManifest("if [ -f package.json ]; then npm run dev; else npx vite; fi", []string{"package.json"}) {
		t.Error("a start command that checks for the manifest is not recognized")
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, v := range a {
		seen[v] = true
	}
	for _, v := range b {
		if !seen[v] {
			return false
		}
	}
	return true
}

// syncAnswer is what one sync answered: the target and each component's
// answer.
type syncAnswer struct {
	Target Target          `json:"target"`
	Result json.RawMessage `json:"result,omitempty"`
}

// syncNow runs one sync of the project shop, as the development reconciler's
// Syncer does, and answers with it in the verbs' envelope.
func (e *env) syncNow() *httptest.ResponseRecorder {
	e.t.Helper()
	call := verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster, Resource: verbs.ProjectsResource, Name: "shop", Verb: "sync"}, Workspace: e.ws.ws}
	r := httptest.NewRequest(http.MethodPost, "/sync", nil)
	w := httptest.NewRecorder()
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return w
	}
	target, err := resolveTarget(r.Context(), e.client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return w
	}
	s := newServer(e.opts)
	result, _, err := s.sync(r.Context(), e.client, sandbox{config: e.ws.ws.Config}, scopeOf(testCluster, p), p, target, offsetsOf(p))
	if err != nil {
		verbs.WriteError(w, r, call, syncError(err))
		return w
	}
	verbs.WriteResult(w, r, call, syncAnswer{Target: target, Result: result})
	return w
}
