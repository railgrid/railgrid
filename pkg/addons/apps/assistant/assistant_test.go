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

package assistant

// The tests run the assistant through its mounted verbs: the apps verbs
// table served the way the add-on's server hands a request over, a fake
// workspace with a Project, its Studio and a Model the Project may use, the
// real engine on the memory store, the real adk runtime on a scripted eino
// model, and the real working copy.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	assistantruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/adk"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	sessioncontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/session"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	testCluster = "ws1"
	projectName = "shop"
	projectUID  = "uid-shop"
)

// step answers one model request.
type step func(input []*schema.Message, tools []*schema.ToolInfo) (*schema.Message, error)

// scripted is an eino chat model that answers each request with the next
// step, and records the tools each request offered.
type scripted struct {
	mu    sync.Mutex
	steps []step
	tools [][]string
	reqs  int
}

func (s *scripted) next(input []*schema.Message, opts []einomodel.Option) (*schema.Message, error) {
	s.mu.Lock()
	s.reqs++
	offered := einomodel.GetCommonOptions(nil, opts...).Tools
	var names []string
	for _, t := range offered {
		names = append(names, t.Name)
	}
	s.tools = append(s.tools, names)
	if len(s.steps) == 0 {
		s.mu.Unlock()
		return nil, errors.New("script exhausted")
	}
	st := s.steps[0]
	s.steps = s.steps[1:]
	s.mu.Unlock()
	out, err := st(input, offered)
	if err != nil {
		return nil, err
	}
	finish := "stop"
	if len(out.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	out.ResponseMeta = &schema.ResponseMeta{FinishReason: finish, Usage: &schema.TokenUsage{PromptTokens: 10, CompletionTokens: 1, TotalTokens: 11}}
	return out, nil
}

func (s *scripted) Generate(_ context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	return s.next(input, opts)
}

func (s *scripted) Stream(_ context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	out, err := s.next(input, opts)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{
		{Role: schema.Assistant, Content: out.Content},
		{Role: schema.Assistant, ToolCalls: out.ToolCalls, ResponseMeta: out.ResponseMeta},
	}), nil
}

func (s *scripted) script(steps ...step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, steps...)
}

func (s *scripted) offered(i int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools[i]
}

func say(text string) step {
	return func([]*schema.Message, []*schema.ToolInfo) (*schema.Message, error) {
		return schema.AssistantMessage(text, nil), nil
	}
}

func call(cs ...assistantruntime.ToolCall) step {
	return func([]*schema.Message, []*schema.ToolInfo) (*schema.Message, error) {
		var out []schema.ToolCall
		for i, c := range cs {
			index := i
			out = append(out, schema.ToolCall{Index: &index, ID: c.ID, Type: "function", Function: schema.FunctionCall{Name: c.Name, Arguments: c.Arguments}})
		}
		return schema.AssistantMessage("", out), nil
	}
}

// echo answers with the last message the model was sent.
func echo(prefix string) step {
	return func(input []*schema.Message, _ []*schema.ToolInfo) (*schema.Message, error) {
		return schema.AssistantMessage(prefix+input[len(input)-1].Content, nil), nil
	}
}

func tc(id, name, args string) assistantruntime.ToolCall {
	return assistantruntime.ToolCall{ID: id, Name: name, Arguments: args}
}

// identities is the Project's ServiceAccount: it may use every Model but
// the denied ones.
type identities struct {
	mu     sync.Mutex
	denied map[string]bool
}

func (i *identities) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	return "project-token", time.Now().Add(time.Hour), nil
}

func (i *identities) CanUse(_ context.Context, _ string, _ client.Object, resource k8sschema.GroupResource, name string) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return !i.denied[resource.Resource+"/"+name], nil
}

// fixture is one workspace with a Project, and the assistant serving it.
type fixture struct {
	t       *testing.T
	client  client.Client
	files   *workspace.FileStore
	store   assistantstore.Store
	model   *scripted
	ids     *identities
	a       *Assistant
	table   verbs.Table
	sandbox *sandbox
	uploads *attachments.Service
	// title is the chat model a session's title is asked of; nil has none,
	// and the first line titles the session.
	title einomodel.BaseChatModel
}

func (f *fixture) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return verbs.Workspace{Client: f.client, Config: &rest.Config{Host: "http://127.0.0.1:1"}}, nil
}

func testScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(aiv1alpha1.AddToScheme(s))
	utilruntime.Must(appsv1alpha1.AddToScheme(s))
	return s
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, store: memory.New(), model: &scripted{}, ids: &identities{denied: map[string]bool{}}}
	f.sandbox = &sandbox{f: f, runs: map[string]int{}}
	blobDir, err := blobs.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.uploads = &attachments.Service{Turns: f.store, Blobs: blobDir}
	f.client = fake.NewClientBuilder().
		WithScheme(testScheme()).
		WithStatusSubresource(&appsv1alpha1.Project{}, &appsv1alpha1.Session{}).
		WithObjects(
			&appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: projectName, UID: projectUID},
				Spec: appsv1alpha1.ProjectSpec{DisplayName: "Shop", Memory: appsv1alpha1.ProjectMemory{Goals: []string{"sell socks"}}},
				// The readiness reconciler assigned it the Studio's model and
				// found its identity may use it.
				Status: appsv1alpha1.ProjectStatus{Model: "gpt", Conditions: []metav1.Condition{{Type: appsv1alpha1.ProjectConditionReady,
					Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()}}}},
			&appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}, Spec: appsv1alpha1.StudioSpec{DefaultModel: "gpt"}},
			&aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "gateway"}, Spec: aiv1alpha1.ModelProviderSpec{
				Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: "http://127.0.0.1:1/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "gateway-key"}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: aiv1alpha1.SecretNamespace, Name: "gateway-key"}, Data: map[string][]byte{"apiKey": []byte("sk-test")}},
			&aiv1alpha1.Model{ObjectMeta: metav1.ObjectMeta{Name: "gpt", Generation: 1},
				Spec: aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "gateway"}, Model: "gpt-5"}},
		).
		Build()
	f.files = workspace.NewFileStore(t.TempDir())
	f.files.RequireContextLedger()
	if err := f.files.ApplyFiles(f.ledgerCtx(), f.scope(), []workspace.File{
		{Path: "index.html", Content: "<h1>hello</h1>\n"},
		{Path: "README.md", Content: "a shop\n"},
	}); err != nil {
		t.Fatal(err)
	}
	f.a = f.assistant("a")
	f.table = f.a.Table()
	f.runSessionReconciler()
	return f
}

// runSessionReconciler stands in for the leader's Session reconciler
// (controllers/session): every Session is reconciled again and again, as its
// events would wake it, until the test ends.
func (f *fixture) runSessionReconciler() {
	r := &sessioncontroller.Reconciler{Conversations: f.a.Conversations(), Clusters: sessionClusters{f}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	f.t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var sessions appsv1alpha1.SessionList
			if err := f.client.List(ctx, &sessions); err == nil {
				for _, s := range sessions.Items {
					_, _ = r.Reconcile(ctx, mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: client.ObjectKey{Name: s.Name}}})
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
}

// sessionClusters is the fixture's workspace as the reconciler reaches it.
type sessionClusters struct{ f *fixture }

func (c sessionClusters) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, errors.New("not bound")
	}
	return sessionCluster{client: c.f.client}, nil
}

type sessionCluster struct {
	cluster.Cluster
	client client.Client
}

func (c sessionCluster) GetClient() client.Client { return c.client }

// assistant is another replica of the assistant on the fixture's store.
func (f *fixture) assistant(worker string) *Assistant {
	f.t.Helper()
	a, err := New(Options{
		Store: f.store, Workspaces: f, Identities: f.ids, Files: f.files, Attachments: f.uploads,
		Runtime: adk.New(adk.Options{Backoff: time.Millisecond, NewModel: func(_ context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
			if s.ModelID != "gpt-5" {
				return nil, errors.New("unexpected model " + s.ModelID)
			}
			return f.model, nil
		}}),
		TitleModel: func(_ context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
			if f.title == nil || s.ModelID != "gpt-5" {
				return nil, errors.New("no title model")
			}
			return f.title, nil
		},
		Readers:  func(context.Context, string) (client.Reader, error) { return f.client, nil },
		Sandbox:  f.sandbox,
		Worker:   worker,
		LeaseTTL: 300 * time.Millisecond,
		// A test's stream ends with the turn it watches.
		Stream: stream.Options{Until: func(e assistant.Event) bool { return e.Type == assistant.EventTurnCompleted }},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(a.Close)
	return a
}

func (f *fixture) scope() workspace.Scope {
	return workspace.Scope{Cluster: testCluster, ProjectName: projectName, ProjectUID: projectUID}
}

func (f *fixture) ledgerCtx() context.Context {
	return workspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(f.client))
}

func (f *fixture) ctx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	f.t.Cleanup(cancel)
	return ctx
}

// serve serves one verb as caller.
func (f *fixture) serve(caller, method, resource, name, verb, query string, input any) *httptest.ResponseRecorder {
	f.t.Helper()
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/" + resource + "/" + name + "/" + verb
	if query != "" {
		target += "?" + query
	}
	body := ""
	if input != nil {
		raw, _ := json.Marshal(map[string]any{"input": input})
		body = string(raw)
	}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version, Resource: resource, Name: name, Verb: verb})
	r = r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller}))
	w := httptest.NewRecorder()
	f.table.Serve(w, r, f)
	return w
}

// result decodes the result of a 200 answer, of either wire.
func (f *fixture) result(w *httptest.ResponseRecorder, out any) {
	f.t.Helper()
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != http.StatusOK || len(env.Error) > 0 {
		f.t.Fatalf("answer %d %s", w.Code, w.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			f.t.Fatalf("result %s: %v", env.Result, err)
		}
	}
}

// createSession creates a session as caller, with settings.
func (f *fixture) createSession(caller string, settings map[string]any) assistant.Session {
	f.t.Helper()
	in := map[string]any{}
	if settings != nil {
		in["settings"] = settings
	}
	var s assistant.Session
	f.result(f.serve(caller, http.MethodPost, verbs.ProjectsResource, projectName, "create-session", "", in), &s)
	return s
}

// startTurn starts a turn through the sessions alias.
func (f *fixture) startTurn(caller, session string, in turnRequest) assistant.Turn {
	f.t.Helper()
	var out struct{ Turn assistant.Turn }
	f.result(f.serve(caller, http.MethodPost, verbs.SessionsResource, session, "turn", "", in), &out)
	return out.Turn
}

func (f *fixture) wait(a *Assistant, turn assistant.Turn, want assistant.TurnStatus) assistant.Turn {
	f.t.Helper()
	got, err := a.Engine().Wait(f.ctx(), testCluster, turn.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.Status != want {
		f.t.Fatalf("turn is %s (error %s), want %s", got.Status, got.Error, want)
	}
	return got
}

func (f *fixture) sessionObject(id string) *appsv1alpha1.Session {
	f.t.Helper()
	s := &appsv1alpha1.Session{}
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: id}, s); err != nil {
		f.t.Fatalf("Session %s: %v", id, err)
	}
	return s
}

// eventually waits for cond, which the engine's detached hooks make true.
func (f *fixture) eventually(what string, cond func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	f.t.Fatalf("never: %s", what)
}

func (f *fixture) read(path string) string {
	f.t.Helper()
	file, err := f.files.ReadFile(context.Background(), f.scope(), workspace.ReadOptions{Path: path})
	if err != nil {
		f.t.Fatal(err)
	}
	return file.Content
}

func (f *fixture) toolCall(turnID, callID string) assistant.ToolCall {
	f.t.Helper()
	call, err := f.store.GetToolCall(context.Background(), testCluster, turnID, callID)
	if err != nil {
		f.t.Fatalf("tool call %s of %s: %v", callID, turnID, err)
	}
	return call
}

// toolItem is the transcript item of a turn's call.
func (f *fixture) toolItem(turn assistant.Turn, callID string) assistant.Item {
	f.t.Helper()
	items, err := f.store.ListItems(context.Background(), testCluster, turn.SessionID, assistantstore.ListOptions{Limit: assistantstore.MaxLimit})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, it := range items {
		if it.Type == assistant.ItemToolCall && it.ID == "t-"+turn.ID+"-"+callID {
			return it
		}
	}
	f.t.Fatalf("no item of call %s", callID)
	return assistant.Item{}
}

func (f *fixture) project() *appsv1alpha1.Project {
	f.t.Helper()
	p := &appsv1alpha1.Project{}
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: projectName}, p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// A turn reads a file and replaces it, under always_ask: the replacement
// waits for the person, runs once on their yes with the version the read
// returned (not the model's), lands in the working copy and on the
// Project's ledger for the commit, and the Session follows the turn.
func TestReadThenWriteWaitsForApproval(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", map[string]any{"approvalMode": "always_ask"})
	if obj := f.sessionObject(s.ID); obj.Spec.ActorID != "alice" || obj.Spec.ProjectRef != projectName || obj.Spec.ThreadID != s.ID ||
		len(obj.OwnerReferences) != 1 || obj.OwnerReferences[0].UID != projectUID {
		t.Fatalf("Session object %+v", obj)
	}
	f.model.script(
		call(tc("r1", toolReadFile, `{"file_path":"index.html"}`)),
		call(tc("w1", toolReplace, `{"path":"index.html","content":"<h1>socks</h1>\n","expectedVersion":"sha256:made-up"}`)),
		echo("done: "),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "Sell socks\nplease", ClientUserMessageID: "m1"})
	turn = f.wait(f.a, turn, assistant.TurnWaiting)

	var status turnView
	f.result(f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "active-turn", "", nil), &status)
	if status.Turn == nil || status.Turn.ID != turn.ID || len(status.Requests) != 1 || status.Requests[0].Kind != assistant.RequestApproval || status.Requests[0].CallID != "w1" {
		t.Fatalf("active turn %+v", status)
	}
	if got := f.read("index.html"); got != "<h1>hello</h1>\n" {
		t.Fatalf("the file changed before approval: %q", got)
	}
	f.eventually("the Session shows the waiting turn", func() bool {
		obj := f.sessionObject(s.ID)
		return obj.Status.ActiveTurnID == turn.ID && obj.Status.ActiveTurnStatus == string(assistant.TurnWaiting) && obj.Status.TurnCount == 1
	})

	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "approval", "", approvalRequest{TurnID: turn.ID, Approved: true}), nil)
	done := f.wait(f.a, turn, assistant.TurnCompleted)
	var result struct{ Text string }
	_ = json.Unmarshal(done.Result, &result)
	if !strings.HasPrefix(result.Text, "done: ") || !strings.Contains(result.Text, `"changed":true`) {
		t.Fatalf("result %q", result.Text)
	}
	if got := f.read("index.html"); got != "<h1>socks</h1>\n" {
		t.Fatalf("index.html is %q", got)
	}
	if call := f.toolCall(turn.ID, "w1"); call.State != assistant.ToolCallSucceeded || call.Attempts != 1 {
		t.Fatalf("the ledger has %+v", call)
	}
	ws := f.project().Status.Workspace
	if ws == nil || !slices.Contains(ws.UncommittedPaths, "index.html") || ws.LastSourceChange == nil ||
		ws.LastSourceChange.RunID != turn.ID || ws.LastSourceChange.ThreadID != s.ID {
		t.Fatalf("the Project's ledger is %+v", ws)
	}
	f.eventually("the Session is idle and titled", func() bool {
		obj := f.sessionObject(s.ID)
		return obj.Status.ActiveTurnID == "" && obj.Status.TurnCount == 1 && obj.Status.Title == "Sell socks" &&
			obj.Status.Phase == PhaseActive
	})
}

// Under on_request a working-copy change runs without asking, as in v1; a
// whole-file replacement needs a complete read returned in an earlier
// response, and a read in the same response is not one.
func TestReadBeforeWrite(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.model.script(
		call(tc("w0", toolReplace, `{"path":"README.md","content":"x\n","expectedVersion":"v"}`)),
		call(tc("r1", toolReadFile, `{"file_path":"README.md"}`), tc("w1", toolReplace, `{"path":"README.md","content":"x\n","expectedVersion":"v"}`)),
		call(tc("w2", toolReplace, `{"path":"README.md","content":"a sock shop\n","expectedVersion":"v"}`)),
		call(tc("e1", toolEditFile, `{"path":"index.html","oldString":"hello","newString":"socks"}`)),
		call(tc("c1", toolCreateFile, `{"path":"src/app.js","content":"console.log(1)\n"}`)),
		say("ok"),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "fix it"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	// A refused mutation never reaches the ledger: it is a failed call in
	// the transcript, which the model reads.
	for id, want := range map[string]string{
		"w0": "requires a complete same-turn read", "w1": "earlier model response",
	} {
		if item := f.toolItem(turn, id); item.Status != assistant.ItemFailed || !strings.Contains(item.Content, want) {
			t.Errorf("call %s is %s %q, want failed with %q", id, item.Status, item.Content, want)
		}
	}
	for _, id := range []string{"w2", "e1", "c1"} {
		if call := f.toolCall(turn.ID, id); call.State != assistant.ToolCallSucceeded || call.Attempts != 1 {
			t.Errorf("call %s is %+v", id, call)
		}
	}
	if got := f.read("README.md"); got != "a sock shop\n" {
		t.Errorf("README.md is %q", got)
	}
	if got := f.read("index.html"); got != "<h1>socks</h1>\n" {
		t.Errorf("index.html is %q", got)
	}
	ws := f.project().Status.Workspace
	for _, p := range []string{"README.md", "index.html", "src/app.js"} {
		if ws == nil || !slices.Contains(ws.UncommittedPaths, p) {
			t.Errorf("%s is not uncommitted: %+v", p, ws)
		}
	}
}

// never refuses every effect without asking; a read still runs.
func TestApprovalModeNever(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	var mode approvalModeView
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "approval-mode", "", approvalModeView{Mode: ApprovalNever}), &mode)
	f.result(f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "approval-mode", "", nil), &mode)
	if mode.Mode != ApprovalNever {
		t.Fatalf("mode %q", mode.Mode)
	}
	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "approval-mode", "", approvalModeView{Mode: "auto"}); w.Code != http.StatusBadRequest {
		t.Fatalf("an unknown mode was answered %d", w.Code)
	}
	f.model.script(
		call(tc("e1", toolEditFile, `{"path":"index.html","oldString":"hello","newString":"socks"}`)),
		call(tc("r1", toolReadFile, `{"file_path":"index.html"}`)),
		say("ok"),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "fix it"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	if got := f.read("index.html"); got != "<h1>hello</h1>\n" {
		t.Fatalf("index.html is %q", got)
	}
	if call := f.toolCall(turn.ID, "r1"); call.State != assistant.ToolCallSucceeded {
		t.Fatalf("the read %+v", call)
	}
}

// Plan and review turns get no mutation tools.
func TestReadOnlyModes(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.model.script(say("a plan"))
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "plan it", CollaborationMode: "plan"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	f.model.script(say("findings"))
	var out struct{ Turn assistant.Turn }
	in := reviewRequest{}
	in.Target.Type = "current_workspace"
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "review", "", in), &out)
	if out.Turn.Mode != string(ModeReview) {
		t.Fatalf("review turn %+v", out.Turn)
	}
	f.wait(f.a, out.Turn, assistant.TurnCompleted)
	for i := range 2 {
		offered := f.model.offered(i)
		if !slices.Contains(offered, toolReadFile) || !slices.Contains(offered, toolGrep) || slices.Contains(offered, toolReplace) || slices.Contains(offered, toolEditFile) {
			t.Errorf("request %d offered %v", i, offered)
		}
	}
	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "turn", "", turnRequest{Content: "x", CollaborationMode: "yolo"}); w.Code != http.StatusBadRequest {
		t.Fatalf("an unknown mode was answered %d", w.Code)
	}
}

// A session is its creator's: another person who may use every verb on the
// Project and the Session neither sees it nor acts in it.
func TestSessionsArePrivate(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.model.script(say("hi alice"))
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "hello"})
	f.wait(f.a, turn, assistant.TurnCompleted)

	for _, verb := range []struct {
		method, verb, query string
		input               any
	}{
		{http.MethodPost, "turn", "", turnRequest{Content: "mine now"}},
		{http.MethodPost, "steer", "", steerRequest{Content: "x"}},
		{http.MethodPost, "interrupt", "", interruptRequest{}},
		{http.MethodPost, "continue", "", continueRequest{TurnID: turn.ID}},
		{http.MethodPost, "edit", "", editRequest{Title: ptr.To("bob's")}},
		{http.MethodPost, "discard", "", struct{}{}},
		{http.MethodGet, "items", "", nil},
		{http.MethodGet, "events", "", nil},
		{http.MethodGet, "turn-status", "turn=" + turn.ID, nil},
		{http.MethodGet, "approval-mode", "", nil},
	} {
		if w := f.serve("bob", verb.method, verbs.SessionsResource, s.ID, verb.verb, verb.query, verb.input); w.Code != http.StatusNotFound {
			t.Errorf("bob's %s on alice's session was answered %d %s", verb.verb, w.Code, w.Body.String())
		}
	}
	for verb, input := range map[string]any{
		"turn":        map[string]any{"sessionID": s.ID, "content": "mine now"},
		"items":       map[string]any{"sessionID": s.ID},
		"turn-status": map[string]any{"sessionID": s.ID, "turnID": turn.ID},
	} {
		if w := f.serve("bob", http.MethodPost, verbs.ProjectsResource, projectName, verb, "", input); w.Code != http.StatusNotFound {
			t.Errorf("bob's projects/%s on alice's session was answered %d %s", verb, w.Code, w.Body.String())
		}
	}
	var page struct{ Items []assistant.Session }
	f.result(f.serve("bob", http.MethodPost, verbs.ProjectsResource, projectName, "sessions", "", map[string]any{}), &page)
	if len(page.Items) != 0 {
		t.Fatalf("bob lists %+v", page.Items)
	}
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "sessions", "", map[string]any{}), &page)
	if len(page.Items) != 1 || page.Items[0].ID != s.ID {
		t.Fatalf("alice lists %+v", page.Items)
	}
	var items struct{ Items []assistant.Item }
	f.result(f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "items", "", nil), &items)
	if len(items.Items) < 2 {
		t.Fatalf("alice's transcript %+v", items.Items)
	}
	if w := f.serve("bob", http.MethodPost, verbs.ProjectsResource, projectName, "create-session", "", map[string]any{"visibility": "shared"}); w.Code != http.StatusBadRequest {
		t.Fatalf("a shared session was answered %d", w.Code)
	}
	if w := f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "edit-session", "", map[string]any{"sessionID": s.ID, "visibility": "shared"}); w.Code != http.StatusBadRequest {
		t.Fatalf("promoting an app studio session to shared was answered %d", w.Code)
	}
}

// The Session object is created and deleted with the session, through
// either surface, and follows an edit.
func TestSessionObjectLifecycle(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "edit-session", "", map[string]any{"sessionID": s.ID, "title": "Socks", "archived": true}), nil)
	f.eventually("the edit reaches the Session", func() bool {
		obj := f.sessionObject(s.ID)
		return obj.Status.Title == "Socks" && obj.Status.Phase == PhaseArchived
	})
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "discard-session", "", map[string]any{"sessionID": s.ID}), nil)
	// Its finalizer purges the conversation, and then lets it go.
	f.eventually("the Session object goes with its session", func() bool {
		return apierrors.IsNotFound(f.client.Get(context.Background(), client.ObjectKey{Name: s.ID}, &appsv1alpha1.Session{}))
	})

	s = f.createSession("alice", nil)
	var edited struct{ Session assistant.Session }
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "edit", "", editRequest{Title: ptr.To("Shoes")}), &edited)
	if edited.Session.Title != "Shoes" {
		t.Fatalf("edit answered %+v", edited.Session)
	}
	f.eventually("the edit reaches the Session", func() bool { return f.sessionObject(s.ID).Status.Title == "Shoes" })
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "discard", "", struct{}{}), nil)
	f.eventually("the Session object goes with its session", func() bool {
		return apierrors.IsNotFound(f.client.Get(context.Background(), client.ObjectKey{Name: s.ID}, &appsv1alpha1.Session{}))
	})
	if _, err := f.store.GetSession(context.Background(), assistant.Scope{Cluster: testCluster, OwnerKind: OwnerKind, Owner: projectName, OwnerUID: projectUID},
		assistant.Viewer{System: true}, s.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("the engine's session: %v", err)
	}
	if w := f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "create-session", "", map[string]any{"id": "Not_A_Label"}); w.Code != http.StatusBadRequest {
		t.Fatalf("an invalid id was answered %d", w.Code)
	}
}

// A Project that is not Ready takes no turn: the verb says why with a 409,
// before anything runs, on both surfaces.
func TestAProjectNotReadyRefusesTheTurn(t *testing.T) {
	f := newFixture(t)
	p := &appsv1alpha1.Project{}
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: projectName}, p); err != nil {
		t.Fatal(err)
	}
	p.Status.Conditions = []metav1.Condition{
		{Type: appsv1alpha1.ProjectConditionPermissionsReady, Status: metav1.ConditionFalse, Reason: "PermissionsPending",
			Message: "ClusterRole project-shop-1 is not written yet", LastTransitionTime: metav1.Now()},
		{Type: appsv1alpha1.ProjectConditionReady, Status: metav1.ConditionFalse, Reason: "NotReady", LastTransitionTime: metav1.Now()},
	}
	if err := f.client.Status().Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	s := f.createSession("alice", nil)
	for _, w := range []*httptest.ResponseRecorder{
		f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "turn", "", map[string]any{"sessionID": s.ID, "content": "hi"}),
		f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "turn", "", turnRequest{Content: "hi"}),
	} {
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "PermissionsReady: ClusterRole project-shop-1 is not written yet") {
			t.Errorf("a turn on a project not ready: %d %s", w.Code, w.Body.String())
		}
	}
}

// The Model a session runs on is on its Session object, where the Project's
// grants are read from: as created, as edited, and taken off when it names
// none again.
func TestSessionObjectNamesItsModel(t *testing.T) {
	f := newFixture(t)
	model := func(id string) string { return f.sessionObject(id).Annotations[appsv1alpha1.SessionModelAnnotation] }
	var s assistant.Session
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "create-session", "", map[string]any{"model": "smart"}), &s)
	if got := model(s.ID); got != "smart" {
		t.Fatalf("a session created on smart names %q", got)
	}
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "edit-session", "", map[string]any{"sessionID": s.ID, "model": "fast"}), nil)
	if got := model(s.ID); got != "fast" {
		t.Fatalf("a session edited to fast names %q", got)
	}
	f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, "edit-session", "", map[string]any{"sessionID": s.ID, "model": ""}), nil)
	if got := model(s.ID); got != "" {
		t.Fatalf("a session on the Studio's model names %q", got)
	}
}

// A replica that dies while the model answers leaves the turn to another,
// which resumes it from its checkpoint: the edit the first made is not made
// again.
func TestRecoveryMidTurn(t *testing.T) {
	f := newFixture(t)
	b := f.assistant("b")
	s := f.createSession("alice", nil)
	inSlow, gate := make(chan struct{}, 1), make(chan struct{})
	f.model.script(
		call(tc("e1", toolEditFile, `{"path":"index.html","oldString":"hello","newString":"hello socks"}`)),
		func([]*schema.Message, []*schema.ToolInfo) (*schema.Message, error) {
			inSlow <- struct{}{}
			<-gate
			return schema.AssistantMessage("too late", nil), nil
		},
		echo("after: "),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "edit"})
	select {
	case <-inSlow:
	case <-f.ctx().Done():
		t.Fatal("the second request never started")
	}
	f.a.Close()
	close(gate)
	f.eventually("b recovers the turn", func() bool {
		n, err := b.Engine().Recover(f.ctx(), 10)
		return err == nil && n > 0
	})
	done := f.wait(b, turn, assistant.TurnCompleted)
	var result struct{ Text string }
	_ = json.Unmarshal(done.Result, &result)
	if !strings.HasPrefix(result.Text, "after: ") {
		t.Fatalf("result %q", result.Text)
	}
	if got := f.read("index.html"); got != "<h1>hello socks</h1>\n" {
		t.Fatalf("index.html is %q", got)
	}
	if call := f.toolCall(turn.ID, "e1"); call.Attempts != 1 || call.State != assistant.ToolCallSucceeded {
		t.Fatalf("the edit %+v", call)
	}
}

// A turn runs on the session's Model, else the Studio's, and only one the
// Project's ServiceAccount may use.
func TestModelNeedsUse(t *testing.T) {
	f := newFixture(t)
	f.ids.denied["models/gpt"] = true
	s := f.createSession("alice", nil)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "hi"})
	done := f.wait(f.a, turn, assistant.TurnFailed)
	if !strings.Contains(string(done.Error), "use") {
		t.Fatalf("turn failed with %s", done.Error)
	}
}

// The system prompt is v1's: the project, its mode, its memory and its
// AGENTS.md.
func TestSystemPrompt(t *testing.T) {
	f := newFixture(t)
	if err := f.files.ApplyFiles(f.ledgerCtx(), f.scope(), []workspace.File{{Path: "AGENTS.md", Content: "Use tabs."}}); err != nil {
		t.Fatal(err)
	}
	parts := systemPrompt(context.Background(), f.project(), ModeReview, f.files, f.scope())
	joined := strings.Join(parts, "\n")
	for _, want := range []string{"You are the App Studio project assistant", "Collaboration mode: review", "Review mode is a separate read-only execution",
		"Goals:\n- sell socks", "Requirements:\n- none", "<INSTRUCTIONS>\nUse tabs.\n</INSTRUCTIONS>", "Hosted development/preview template: NONE"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
}

// The steer, interrupt, continue and input aliases reach the engine.
func TestTurnControlAliases(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.model.script(
		call(tc("q1", "ask_user", `{"question":"Which colour?"}`)),
		echo("colour: "),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "make socks"})
	f.wait(f.a, turn, assistant.TurnWaiting)
	var status turnView
	f.result(f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "turn-status", "turn="+turn.ID, nil), &status)
	if len(status.Requests) != 1 || status.Requests[0].Kind != assistant.RequestInput {
		t.Fatalf("turn status %+v", status)
	}
	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "approval", "", approvalRequest{Approved: true}); w.Code != http.StatusNotFound {
		t.Fatalf("an approval of a question was answered %d", w.Code)
	}
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "input", "", inputRequest{Answer: "red"}), nil)
	done := f.wait(f.a, turn, assistant.TurnCompleted)
	var result struct{ Text string }
	_ = json.Unmarshal(done.Result, &result)
	if result.Text != "colour: red" {
		t.Fatalf("result %q", result.Text)
	}

	// A turn stopped while it waits is continued by a new one.
	f.model.script(call(tc("q2", "ask_user", `{"question":"Size?"}`)))
	turn = f.startTurn("alice", s.ID, turnRequest{Content: "more socks"})
	f.wait(f.a, turn, assistant.TurnWaiting)
	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "steer", "", steerRequest{Content: "large"}); w.Code != http.StatusOK {
		t.Fatalf("steer was answered %d %s", w.Code, w.Body.String())
	}
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "interrupt", "", interruptRequest{TurnID: turn.ID}), nil)
	f.wait(f.a, turn, assistant.TurnInterrupted)
	f.model.script(say("continued"))
	var out struct{ Turn assistant.Turn }
	f.result(f.serve("alice", http.MethodPost, verbs.SessionsResource, s.ID, "continue", "", continueRequest{TurnID: turn.ID}), &out)
	if out.Turn.ParentTurnID != turn.ID {
		t.Fatalf("continue started %+v", out.Turn)
	}
	f.wait(f.a, out.Turn, assistant.TurnCompleted)
	f.eventually("the Session counts three turns", func() bool { return f.sessionObject(s.ID).Status.TurnCount == 3 })
}

// Verbs is the canonical surface, App Studio's attachments, and the
// aliases, nothing else.
func TestVerbs(t *testing.T) {
	got := Verbs()
	if want := []string{"annotation-capture", "attachments", "continue", "create-session", "discard-session", "edit-session", "events", "interrupt", "items", "respond", "sessions", "steer", "turn", "turn-status"}; !slices.Equal(got[verbs.ProjectsResource], want) {
		t.Errorf("projects: %v", got[verbs.ProjectsResource])
	}
	want := slices.Clone(SessionVerbs)
	slices.Sort(want)
	if !slices.Equal(got[verbs.SessionsResource], want) {
		t.Errorf("sessions: %v", got[verbs.SessionsResource])
	}
}

// The canonical surface, the shared verbs on projects, runs a session end to
// end: a turn that asks, the answer, its status, its transcript and its
// journal; steering, interrupting and continuing a turn.
func TestCanonicalVerbs(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	post := func(verb string, input map[string]any, out any) {
		t.Helper()
		input["sessionID"] = s.ID
		f.result(f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, verb, "", input), out)
	}
	f.model.script(
		call(tc("q1", "ask_user", `{"question":"Which colour?"}`)),
		echo("colour: "),
	)
	var started struct{ Turn assistant.Turn }
	post("turn", map[string]any{"content": "make socks", "clientRequestID": "c1"}, &started)
	f.wait(f.a, started.Turn, assistant.TurnWaiting)
	var status struct {
		Turn     assistant.Turn
		Requests []assistant.Request
	}
	post("turn-status", map[string]any{"turnID": started.Turn.ID}, &status)
	if len(status.Requests) != 1 || status.Requests[0].Kind != assistant.RequestInput {
		t.Fatalf("turn status %+v", status)
	}
	post("respond", map[string]any{"requestID": status.Requests[0].ID, "answer": "red"}, nil)
	f.wait(f.a, started.Turn, assistant.TurnCompleted)

	var items struct{ Items []assistant.Item }
	post("items", map[string]any{}, &items)
	if len(items.Items) < 3 {
		t.Fatalf("transcript %+v", items.Items)
	}
	for _, events := range []*httptest.ResponseRecorder{
		f.serve("alice", http.MethodGet, verbs.ProjectsResource, projectName, "events", "sessionID="+s.ID, nil),
		f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "events", "", nil),
	} {
		if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), "turn.completed") || !strings.Contains(events.Body.String(), "input.resolved") {
			t.Fatalf("events %d %s", events.Code, events.Body.String())
		}
	}

	f.model.script(call(tc("q2", "ask_user", `{"question":"Size?"}`)))
	post("turn", map[string]any{"content": "more socks"}, &started)
	f.wait(f.a, started.Turn, assistant.TurnWaiting)
	post("steer", map[string]any{"content": "large"}, nil)
	post("interrupt", map[string]any{"turnID": started.Turn.ID}, nil)
	f.wait(f.a, started.Turn, assistant.TurnInterrupted)
	f.model.script(say("continued"))
	var continued struct{ Turn assistant.Turn }
	post("continue", map[string]any{"turnID": started.Turn.ID}, &continued)
	f.wait(f.a, continued.Turn, assistant.TurnCompleted)
}

// The add-ons bound in the Project's workspace offer their tools to its
// turns, found and called with a token of the Project's ServiceAccount.
func TestAddonTools(t *testing.T) {
	f := newFixture(t)
	server := mcp.NewServer(&mcp.Implementation{Name: "infrastructure"}, nil)
	server.AddTool(&mcp.Tool{Name: "describe_template", InputSchema: json.RawMessage(`{"type":"object"}`), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "a node app"}}}, nil
		})
	endpoint := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer project-token" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/clusters/" + testCluster + "/apis/apis.kcp.io/v1alpha2/apibindings":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
				"metadata": map[string]any{"name": "infrastructure"},
				"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "infrastructure.providers.railgrid.ai"}}},
				"status": map[string]any{"phase": "Bound", "boundResources": []any{
					map[string]any{"group": "infrastructure.railgrid.ai", "resource": "mcp"},
				}},
			}}})
		case "/clusters/" + testCluster + "/apis/infrastructure.railgrid.ai":
			_ = json.NewEncoder(w).Encode(map[string]any{"preferredVersion": map[string]any{"version": "v1alpha1"}})
		case "/clusters/" + testCluster + "/apis/infrastructure.railgrid.ai/v1alpha1/mcp":
			endpoint.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(kcp.Close)
	a, err := New(Options{
		Store: f.store, Workspaces: f, Identities: f.ids, Files: f.files,
		Runtime: adk.New(adk.Options{Backoff: time.Millisecond, NewModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) { return f.model, nil }}),
		Readers: func(context.Context, string) (client.Reader, error) { return f.client, nil },
		KCP:     &rest.Config{Host: kcp.URL + "/clusters/root:addons:apps"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	f.a, f.table = a, a.Table()
	s := f.createSession("alice", nil)
	f.model.script(call(tc("d1", "infrastructure__describe_template", `{}`)), echo("template: "))
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "what runs this?"})
	done := f.wait(a, turn, assistant.TurnCompleted)
	var result struct{ Text string }
	_ = json.Unmarshal(done.Result, &result)
	if result.Text != "template: a node app" {
		t.Fatalf("result %q", result.Text)
	}
}
