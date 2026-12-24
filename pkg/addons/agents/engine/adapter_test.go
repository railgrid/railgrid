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

package engine_test

// The adapter end to end, on fakes of everything outside the process: kcp is
// a fake client (the workspace, as the add-on reads it) and a fake HTTP
// server (the other add-ons' mcp resources, as the agent reaches them), the
// model an OpenAI-compatible httptest server behind a real ModelProvider,
// Model and Secret that pkg/addons/ai/resolve follows, and Telegram an
// httptest server. The engine, the model runtime, the tools, the verbs and
// the stores are the real ones.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	runcontroller "github.com/railgrid/railgrid/pkg/addons/agents/controllers/run"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/inbound"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	storepostgres "github.com/railgrid/railgrid/pkg/addons/agents/store/postgres"
	agentsvw "github.com/railgrid/railgrid/pkg/addons/agents/virtual-workspaces/agents"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	assistantpostgres "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres/pgtest"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const agentToken = "agent-sa-token"

// testKey is the add-on's key in the tests: what signs a cancel.
var testKey = []byte("test-key")

// identities is the Agent's ServiceAccount: a rotatable token, and `use` on
// everything but what denied names ("models/<name>").
type identities struct {
	mu     sync.Mutex
	token  string
	denied map[string]bool
}

func (i *identities) setToken(tok string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.token = tok
}

func (i *identities) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	i.mu.Lock()
	tok := i.token
	i.mu.Unlock()
	if tok == "" {
		tok = agentToken
	}
	return tok, time.Now().Add(10 * time.Minute), nil
}

type captureBearerRT struct {
	auth string
}

func (c *captureBearerRT) RoundTrip(req *http.Request) (*http.Response, error) {
	c.auth = req.Header.Get("Authorization")
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("")),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func extractBearer(ctx context.Context, cfg *rest.Config) (string, error) {
	if cfg == nil {
		return "", errors.New("nil rest.Config")
	}
	if cfg.WrapTransport == nil {
		return cfg.BearerToken, nil
	}
	capture := &captureBearerRT{}
	rt := cfg.WrapTransport(capture)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Host, nil)
	if err != nil {
		return "", err
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	tok, ok := strings.CutPrefix(capture.auth, "Bearer ")
	if !ok {
		return "", fmt.Errorf("expected Bearer Authorization header, got %q", capture.auth)
	}
	return tok, nil
}

func bearerFromREST(t *testing.T, cfg *rest.Config) string {
	t.Helper()
	tok, err := extractBearer(context.Background(), cfg)
	if err != nil {
		t.Fatalf("extracting bearer from rest.Config: %v", err)
	}
	return tok
}

func (i *identities) CanUse(_ context.Context, _ string, _ client.Object, resource schema.GroupResource, name string) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return !i.denied[resource.Resource+"/"+name], nil
}

// modelServer is an OpenAI-compatible chat completions endpoint answering
// from a script, one reply per request.
type modelServer struct {
	mu       sync.Mutex
	replies  [][]string
	requests []map[string]any
}

func text(s string) []string {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": s}}}})
	return []string{string(chunk), `{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20}}`, `[DONE]`}
}

func toolCall(id, name, args string) []string {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": id, "function": map[string]any{"name": name, "arguments": args}},
	}}}}})
	return []string{string(chunk), `{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":10}}`, `[DONE]`}
}

func (m *modelServer) script(replies ...[]string) {
	m.mu.Lock()
	m.replies = append(m.replies, replies...)
	m.mu.Unlock()
}

func (m *modelServer) seen() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.requests...)
}

func (m *modelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	m.mu.Lock()
	m.requests = append(m.requests, body)
	if len(m.replies) == 0 {
		m.mu.Unlock()
		http.Error(w, `{"error":{"message":"script exhausted"}}`, http.StatusBadRequest)
		return
	}
	reply := m.replies[0]
	m.replies = m.replies[1:]
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range reply {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", e)
	}
}

// toolNames are the tools a model request offered.
func toolNames(req map[string]any) []string {
	var out []string
	list, _ := req["tools"].([]any)
	for _, t := range list {
		fn, _ := t.(map[string]any)["function"].(map[string]any)
		name, _ := fn["name"].(string)
		out = append(out, name)
	}
	return out
}

// systemText is a model request's system message.
func systemText(req map[string]any) string {
	messages, _ := req["messages"].([]any)
	for _, m := range messages {
		msg, _ := m.(map[string]any)
		if msg["role"] == "system" {
			s, _ := msg["content"].(string)
			return s
		}
	}
	return ""
}

// kcp is the fake of what a turn reaches as the Agent: the workspace's add-on
// bindings, API discovery, and the edges add-on's mcp resource.
type kcp struct {
	srv      *httptest.Server
	restarts atomic.Int32
	bearers  sync.Map
}

func newKCP(t *testing.T) *kcp {
	k := &kcp{}
	edges := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "edges", Version: "0"}, &mcpsdk.ServerOptions{Instructions: "Edges are the workspace's machines."})
	edges.AddTool(&mcpsdk.Tool{Name: "list_edges", Description: "lists edges", InputSchema: json.RawMessage(`{"type":"object"}`),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "edge-1 is up"}}}, nil
		})
	edges.AddTool(&mcpsdk.Tool{Name: "restart_edge", Description: "restarts an edge", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			k.restarts.Add(1)
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "edge-1 restarted"}}}, nil
		})
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return edges }, &mcpsdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	prefix := "/clusters/" + fakes.Cluster + "/"
	k.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.bearers.Store(r.Header.Get("Authorization"), true)
		if r.Header.Get("Authorization") != "Bearer "+agentToken {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		switch path := strings.TrimPrefix(r.URL.Path, prefix); {
		case path == "apis/apis.kcp.io/v1alpha2/apibindings" && r.URL.Query().Get("labelSelector") == extensionsv1alpha1.AddonLabel:
			_, _ = io.WriteString(w, `{"items":[
				{"metadata":{"name":"edges"},"spec":{"reference":{"export":{"name":"edges.providers.railgrid.ai"}}},
				 "status":{"phase":"Bound","boundResources":[{"group":"edges.railgrid.ai","resource":"linuxservers"},{"group":"edges.railgrid.ai","resource":"mcp"}]}},
				{"metadata":{"name":"agents"},"spec":{"reference":{"export":{"name":"agents.providers.railgrid.ai"}}},
				 "status":{"phase":"Bound","boundResources":[{"group":"agents.ai.railgrid.ai","resource":"mcp"}]}},
				{"metadata":{"name":"code"},"spec":{"reference":{"export":{"name":"code.providers.railgrid.ai"}}},
				 "status":{"phase":"Binding","boundResources":[{"group":"code.railgrid.ai","resource":"mcp"}]}}]}`)
		case path == "apis/edges.railgrid.ai":
			_, _ = io.WriteString(w, `{"preferredVersion":{"version":"v1alpha1"}}`)
		case path == "apis/edges.railgrid.ai/v1alpha1/mcp":
			mcpHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(k.srv.Close)
	return k
}

// fixture is one workspace with an Agent "helper" running on Model "gpt"
// (background: "mini"), the add-on's engine on it, and the add-on's
// virtual workspace serving its verbs.
type fixture struct {
	t        *testing.T
	client   client.Client
	own      store.Store
	turns    assistantstore.Store
	model    *modelServer
	kcp      *kcp
	ids      *identities
	adapter  *engine.Adapter
	vw       *httptest.Server
	runs     *runcontroller.Reconciler
	telegram *telegram
	// harnessConfigs are what the harness runtime was given.
	harnessConfigs chan harness.Config
	// hooks are the adapter's, for a test to give it more.
	hooks *engine.Hooks
	// runEvents is the watch on Runs: fired by every write of one.
	runEvents *fakes.RunEvents
}

// openStores are the add-on's store and the assistant store a test runs on;
// TestOnPostgres swaps them.
var openStores = func(*testing.T) (store.Store, assistantstore.Store) {
	return storememory.New(), assistantmemory.New()
}

// TestOnPostgres runs the unattended runs on Postgres, both stores on one
// database as the add-on runs them.
func TestOnPostgres(t *testing.T) {
	openStores = func(t *testing.T) (store.Store, assistantstore.Store) {
		dsn := pgtest.DSN(t)
		own, err := storepostgres.Open(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		turns, err := assistantpostgres.Open(context.Background(), dsn, assistantpostgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = own.Close(); _ = turns.Close() })
		return own, turns
	}
	defer func() {
		openStores = func(*testing.T) (store.Store, assistantstore.Store) { return storememory.New(), assistantmemory.New() }
	}()
	for name, test := range map[string]func(*testing.T){
		"ChatTurnThroughTheVerbs":             TestChatTurnThroughTheVerbs,
		"ApprovalThroughTheInboxAndRespond":   TestApprovalThroughTheInboxAndRespond,
		"AScheduledRunSucceeds":               TestAScheduledRunSucceeds,
		"AChannelMessageIsAnsweredOnce":       TestAChannelMessageIsAnsweredOnce,
		"AnUnattendedApprovalWaitsAndCancels": TestAnUnattendedApprovalWaitsAndCancels,
	} {
		t.Run(name, test)
	}
}

func agent(mutate func(*agentsv1alpha1.AgentSpec)) *agentsv1alpha1.Agent {
	a := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName:  "Helper",
			SystemPrompt: "You keep an eye on the edges.",
			Runtime: agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeModel, Model: &agentsv1alpha1.AgentModelRuntime{
				ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt"}, Background: &agentsv1alpha1.LocalObjectReference{Name: "mini"},
			}},
			Autonomy: agentsv1alpha1.AutonomyAsk,
			Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}, Primary: true}},
		},
		// The reconciler has found it able to run.
		Status: agentsv1alpha1.AgentStatus{Conditions: []metav1.Condition{{Type: agentsv1alpha1.ConditionReady, Status: metav1.ConditionTrue,
			Reason: agentsv1alpha1.ReasonReady, LastTransitionTime: metav1.Now()}}},
	}
	if mutate != nil {
		mutate(&a.Spec)
	}
	return a
}

func newFixture(t *testing.T, a *agentsv1alpha1.Agent) *fixture {
	t.Helper()
	f := &fixture{t: t, model: &modelServer{}, ids: &identities{denied: map[string]bool{}}, harnessConfigs: make(chan harness.Config, 8)}
	f.own, f.turns = openStores(t)
	modelSrv := httptest.NewServer(f.model)
	t.Cleanup(modelSrv.Close)
	f.kcp = newKCP(t)
	f.telegram = newTelegram(t)

	secret := func(name string, data map[string]string) *corev1.Secret {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: aiv1alpha1.SecretNamespace, Name: name,
			Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}}, Data: map[string][]byte{}}
		for k, v := range data {
			s.Data[k] = []byte(v)
		}
		return s
	}
	model := func(name, id string) *aiv1alpha1.Model {
		return &aiv1alpha1.Model{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 1},
			Spec: aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "gateway"}, Model: id}}
	}
	f.runEvents = &fakes.RunEvents{}
	f.client = fakes.ClientWithRunEvents(f.runEvents, a,
		&aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "gateway"}, Spec: aiv1alpha1.ModelProviderSpec{
			Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: modelSrv.URL + "/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "gateway-key"}}},
		secret("gateway-key", map[string]string{"apiKey": "sk-test"}),
		model("gpt", "gpt-5"), model("mini", "gpt-5-mini"),
		&agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
			Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg-bot"}}},
		secret("tg-bot", map[string]string{agentsv1alpha1.SecretKeyToken: "bot-token"}),
		&aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "claude"}, Spec: aiv1alpha1.ModelProviderSpec{
			Type: aiv1alpha1.ModelProviderClaudeCode, SecretRef: &aiv1alpha1.SecretKeyRef{Name: "claude-key", Key: "apiKey"}}},
		secret("claude-key", map[string]string{"apiKey": "sk-ant-test"}),
		&aiv1alpha1.Model{ObjectMeta: metav1.ObjectMeta{Name: "sonnet", Generation: 1},
			Spec: aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "claude"}, Model: "sonnet"}},
		&aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "gh"}, Spec: aiv1alpha1.ToolConnectionSpec{
			Type:      aiv1alpha1.ToolConnectionGitHub,
			Auth:      aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthBearer},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: "gh-token"}}},
		secret("gh-token", map[string]string{"token": "ghp-test"}),
	)
	mgr := fakes.Manager{C: f.client, Runs: f.runEvents}
	hooks := &engine.Hooks{Clusters: mgr, Identities: f.ids, Store: f.own}
	adapter, err := engine.New(engine.Options{
		Hooks: hooks, Store: f.turns, KCP: &rest.Config{Host: f.kcp.srv.URL + "/clusters/addon-workspace"},
		Runtimes: map[string]runtime.Runtime{
			modelruntime.Name: modelruntime.New(modelruntime.Options{}),
			harness.Name: harness.New(harness.Options{NewRunner: func(cfg harness.Config) (dispatch.Runner, error) {
				f.harnessConfigs <- cfg
				return nil, errors.New("the fake runner is not there")
			}}),
		},
		TitleModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) {
			return nil, errors.New("title model disabled in fixture")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	f.adapter, f.hooks = adapter, hooks
	f.runs = &runcontroller.Reconciler{Manager: mgr, Store: f.own, Turns: f.turns, Engine: adapter, Key: testKey}
	f.control(t)

	server := agentsvw.New(agentsvw.Options{Clusters: mgr, Store: f.own, Turns: f.turns, Engine: adapter, Key: testKey})
	f.vw = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>, as
		// the add-on's server hands it over after kcp and the framework
		// decided the caller may.
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 8 {
			http.NotFound(w, r)
			return
		}
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
		})
		userName := r.Header.Get("X-Test-User")
		if userName == "" {
			userName = "alice"
		}
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: userName})
		server.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(f.vw.Close)
	return f
}

func (f *fixture) url(resource, name, verb string) string {
	return fmt.Sprintf("%s/clusters/%s/apis/%s/%s/%s/%s/%s", f.vw.URL, fakes.Cluster, agentsv1alpha1.GroupName, agentsv1alpha1.Version, resource, name, verb)
}

// invoke posts a chat verb on the v2 wire and decodes its result.
func (f *fixture) invoke(verb string, input, out any) {
	f.invokeAs("", verb, input, out)
}

func (f *fixture) invokeAs(asUser, verb string, input, out any) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"input": input})
	req, err := http.NewRequest(http.MethodPost, f.url("agents", "helper", verb), bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if asUser != "" {
		req.Header.Set("X-Test-User", asUser)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct{ Code, Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		f.t.Fatalf("%s: %d: %v", verb, resp.StatusCode, err)
	}
	if env.Error != nil {
		f.t.Fatalf("%s: %d %s: %s", verb, resp.StatusCode, env.Error.Code, env.Error.Message)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			f.t.Fatalf("%s result %s: %v", verb, env.Result, err)
		}
	}
}

// call posts a verb and answers its status and body as they are.
func (f *fixture) call(verb string, input any) (int, string) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"input": input})
	resp, err := http.Post(f.url("agents", "helper", verb), "application/json", bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// events reads the session's journal from the events verb until an event of
// type until, and returns their types.
func (f *fixture) events(sessionID string, until assistant.EventType) []string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.url("agents", "helper", "events")+"?sessionID="+sessionID, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		f.t.Fatalf("events: %s", resp.Status)
	}
	var seen []string
	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			f.t.Fatalf("the stream ended before %s: %v; saw %v", until, err, seen)
		}
		if event, ok := strings.CutPrefix(strings.TrimSpace(line), "event: "); ok {
			seen = append(seen, event)
			if event == string(until) {
				return seen
			}
		}
	}
}

// waitTurn waits for the turn to reach status.
func (f *fixture) waitTurn(turnID string, status assistant.TurnStatus) assistant.Turn {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		turn, err := f.turns.GetTurn(ctx, fakes.Cluster, turnID)
		if err == nil && turn.Status == status {
			return turn
		}
		if err == nil && !turn.Status.Active() {
			f.t.Fatalf("turn is %s (error %s), want %s", turn.Status, turn.Error, status)
		}
		select {
		case <-ctx.Done():
			f.t.Fatalf("turn never got to %s: %+v %v", status, turn, err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// reconcileRun runs the Run reconciler until it stops asking to.
func (f *fixture) reconcileRun(name string) *agentsv1alpha1.Run {
	f.t.Helper()
	for range 5 {
		if _, err := f.runs.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
			Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}); err == nil {
			break
		}
	}
	return f.run(name)
}

func (f *fixture) run(name string) *agentsv1alpha1.Run {
	f.t.Helper()
	run := &agentsv1alpha1.Run{}
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, run); err != nil {
		f.t.Fatal(err)
	}
	return run
}

// control stands in for the Run controller on the leader: whenever a Run
// changes or the assistant store says a turn did, every Run is reconciled,
// one pass at a time, until the test ends.
func (f *fixture) control(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	turns, release, err := f.turns.WatchTurns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wake, stop, err := runs.InformerChanges(mustCache(t, f))(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		defer release()
		defer stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-turns:
			case <-wake:
			}
			var list agentsv1alpha1.RunList
			if err := f.client.List(ctx, &list); err != nil {
				continue
			}
			for _, run := range list.Items {
				_, _ = f.runs.Reconcile(ctx, mcreconcile.Request{ClusterName: fakes.Cluster,
					Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: run.Name}}})
			}
		}
	}()
}

func mustCache(t *testing.T, f *fixture) cache.Informers {
	t.Helper()
	cl, err := f.hooks.Clusters.GetCluster(context.Background(), fakes.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	return cl.GetCache()
}

// waitRun waits for the Run to reach phase, as the controller (control)
// brings it there.
func (f *fixture) waitRun(name, phase string) *agentsv1alpha1.Run {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		run := f.run(name)
		if run.Status.Phase == phase {
			return run
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("run is %s (%s), want %s; annotations %v, conditions %+v", run.Status.Phase, run.Status.Message, phase, run.Annotations, run.Status.Conditions)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// telegram is the Bot API: what was sent, by chat.
type telegram struct {
	mu   sync.Mutex
	sent []string
}

func newTelegram(t *testing.T) *telegram {
	tg := &telegram{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/botbot-token/sendMessage" {
			http.Error(w, "wrong bot", http.StatusUnauthorized)
			return
		}
		tg.mu.Lock()
		tg.sent = append(tg.sent, body.ChatID+": "+body.Text)
		tg.mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	previous := channels.TelegramAPI
	channels.TelegramAPI = srv.URL
	t.Cleanup(func() { channels.TelegramAPI = previous })
	return tg
}

func (tg *telegram) messages() []string {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return append([]string(nil), tg.sent...)
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// A chat with an Agent through the mounted verbs: a session, a turn that calls
// another add-on's read-only tool as the agent and answers, every change
// streamed on events, and the memory the agent keeps in its prompt.
func TestChatTurnThroughTheVerbs(t *testing.T) {
	f := newFixture(t, agent(nil))
	if _, err := f.own.PutMemory(context.Background(), fakes.Cluster, "agent-uid", store.Memory{Title: "standup", Body: "The team meets at 9."}); err != nil {
		t.Fatal(err)
	}
	f.model.script(toolCall("c1", "edges__list_edges", `{}`), text("edge-1 is up."))

	var session assistant.Session
	f.invoke("create-session", map[string]any{"title": "ops"}, &session)
	if session.Visibility != assistant.VisibilityPrivate || session.CreatedBy != "alice" {
		t.Fatalf("session = %+v", session)
	}
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": "how are the edges?", "clientRequestID": "c-1"}, &started)
	events := f.events(session.ID, assistant.EventTurnCompleted)
	for _, want := range []string{"turn.started", "item.started", "item.completed", "usage", "turn.completed"} {
		if !contains(events, want) {
			t.Errorf("the stream lacks %s: %v", want, events)
		}
	}
	turn := f.waitTurn(started.Turn.ID, assistant.TurnCompleted)
	if engine.Text(turn.Result) != "edge-1 is up." || turn.Usage.InputTokens != 150 {
		t.Errorf("turn = %+v", turn)
	}

	requests := f.model.seen()
	if len(requests) != 2 {
		t.Fatalf("%d model requests", len(requests))
	}
	first := requests[0]
	if first["model"] != "gpt-5" {
		t.Errorf("a chat ran on %v, want the agent's model", first["model"])
	}
	system := systemText(first)
	for _, want := range []string{"You keep an eye on the edges.", `Agent "helper"`, "The team meets at 9.", "Edges are the workspace's machines."} {
		if !strings.Contains(system, want) {
			t.Errorf("the system prompt lacks %q:\n%s", want, system)
		}
	}
	names := toolNames(first)
	for _, want := range []string{"memory_save", "memory_list", "memory_forget", "ask_user", "web_fetch", "edges__list_edges", "edges__restart_edge"} {
		if !contains(names, want) {
			t.Errorf("the turn is not offered %s: %v", want, names)
		}
	}
	for _, name := range names {
		if strings.HasPrefix(name, "agents__") || strings.HasPrefix(name, "code__") {
			t.Errorf("offered %s: the add-on's own tools and an unbound add-on's are not the turn's", name)
		}
	}
	if _, ok := f.kcp.bearers.Load("Bearer " + agentToken); !ok {
		t.Error("the add-on's tools were not reached with the agent's token")
	}
	if !strings.Contains(fmt.Sprint(requests[1]["messages"]), "edge-1 is up") {
		t.Errorf("the tool's result did not reach the model: %v", requests[1]["messages"])
	}

	var items struct{ Items []assistant.Item }
	f.invoke("items", map[string]any{"sessionID": session.ID}, &items)
	if len(items.Items) != 4 {
		t.Errorf("%d items in the transcript", len(items.Items))
	}
}

// A call the agent's grant gates waits on a person: the inbox shows it, the
// respond verb answers it, and the turn goes on to run the call once.
func TestApprovalThroughTheInboxAndRespond(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Tools.Interactive.RequireApproval = []string{"edges:restart_*"}
	}))
	f.model.script(toolCall("c1", "edges__restart_edge", `{"edge":"edge-1"}`), text("Restarted edge-1."))

	var session assistant.Session
	f.invoke("create-session", nil, &session)
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": "restart edge-1"}, &started)
	f.waitTurn(started.Turn.ID, assistant.TurnWaiting)
	if f.kcp.restarts.Load() != 0 {
		t.Fatal("the call ran before anyone approved it")
	}

	resp, err := http.Get(f.url("agents", "helper", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	var inbox struct {
		Items []struct{ ID, Kind, State, Prompt, SessionID string }
	}
	_ = json.NewDecoder(resp.Body).Decode(&inbox)
	_ = resp.Body.Close()
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != "approval" || inbox.Items[0].SessionID != session.ID ||
		!strings.Contains(inbox.Items[0].Prompt, "edges__restart_edge") {
		t.Fatalf("inbox = %+v", inbox.Items)
	}

	f.invoke("respond", map[string]any{"sessionID": session.ID, "requestID": inbox.Items[0].ID, "approved": true}, nil)
	turn := f.waitTurn(started.Turn.ID, assistant.TurnCompleted)
	if engine.Text(turn.Result) != "Restarted edge-1." || f.kcp.restarts.Load() != 1 {
		t.Errorf("turn %+v after %d restarts", turn, f.kcp.restarts.Load())
	}
}

// A Model the agent's ServiceAccount may not use refuses the turn before the
// model is asked anything.
func TestADeniedUseRefusesTheTurn(t *testing.T) {
	f := newFixture(t, agent(nil))
	f.ids.denied["models/gpt"] = true
	var session assistant.Session
	f.invoke("create-session", nil, &session)
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": "hello"}, &started)
	turn := f.waitTurn(started.Turn.ID, assistant.TurnFailed)
	if message := engine.Text(turn.Error); !strings.Contains(message, "may not use") || !strings.Contains(message, `"gpt"`) {
		t.Errorf("the turn failed with %q", message)
	}
	if n := len(f.model.seen()); n != 0 {
		t.Errorf("the model was asked %d times", n)
	}
}

// An Agent that is not Ready takes no chat turn: the verb says why, before
// anything runs.
func TestAnAgentNotReadyRefusesTheTurn(t *testing.T) {
	a := agent(nil)
	a.Status.Conditions = []metav1.Condition{
		{Type: agentsv1alpha1.ConditionPermissionsReady, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonPermissionsPending,
			Message: "ClusterRole agent-helper-1 is not written yet", LastTransitionTime: metav1.Now()},
		{Type: agentsv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonNotReady, LastTransitionTime: metav1.Now()},
	}
	f := newFixture(t, a)
	var session assistant.Session
	f.invoke("create-session", nil, &session)
	status, body := f.call("turn", map[string]any{"sessionID": session.ID, "content": "hello"})
	if status != http.StatusConflict || !strings.Contains(body, "not_ready") || !strings.Contains(body, "PermissionsReady: ClusterRole agent-helper-1 is not written yet") {
		t.Errorf("turn on an agent not ready: %d %s", status, body)
	}
	if n := len(f.model.seen()); n != 0 {
		t.Errorf("the model was asked %d times", n)
	}
}

// A Run a Schedule created runs unattended, on the background model, to
// Succeeded with its usage and output; the answer goes to the agent's
// channel once.
func TestAScheduledRunSucceeds(t *testing.T) {
	f := newFixture(t, agent(nil))
	f.model.script(text("Nothing failed overnight."))
	run := createRun(t, f, "helper-daily-1", agentsv1alpha1.RunTriggerSchedule, "Summarize what failed overnight.",
		&agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliverySchedule, SourceName: "daily"})

	f.reconcileRun(run.Name)
	done := f.waitRun(run.Name, agentsv1alpha1.RunPhaseSucceeded)
	if done.Status.Output != "Nothing failed overnight." || done.Status.Usage == nil || done.Status.Usage.InputTokens != 100 ||
		done.Status.Turn == nil || done.Status.StartedAt == nil || done.Status.FinishedAt == nil {
		t.Errorf("status = %+v", done.Status)
	}
	if requests := f.model.seen(); len(requests) != 1 || requests[0]["model"] != "gpt-5-mini" ||
		!strings.Contains(systemText(requests[0]), "unattended") || contains(toolNames(requests[0]), "ask_user") {
		t.Errorf("an unattended run asked %+v", requests)
	}
	waitFor(t, func() bool { return f.run(run.Name).Status.Delivered })
	f.reconcileRun(run.Name)
	if sent := f.telegram.messages(); len(sent) != 1 || sent[0] != "42: Nothing failed overnight." {
		t.Errorf("telegram got %q", sent)
	}
}

// A channel message becomes a Run, whose turn answers back in the chat,
// once, however often the Run is reconciled; the next message continues the
// chat's session.
func TestAChannelMessageIsAnsweredOnce(t *testing.T) {
	f := newFixture(t, agent(nil))
	f.model.script(text("Hi! The edges are fine."), text("Still fine."))
	key := []byte("inbound-key")
	listener := inbound.Handler(inbound.Options{Clusters: fakes.Manager{C: f.client}, Store: f.own, Key: key})
	secret := inboundtoken.Token(key, inboundtoken.TelegramSecret, fakes.Cluster, "tg")
	path := strings.TrimPrefix(inboundtoken.URL("https://x", key, inboundtoken.Channel, fakes.Cluster, "tg"), "https://x")
	seen := map[string]bool{}
	say := func(id int, text string) string {
		body := fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"text":%q,"chat":{"id":42},"from":{"is_bot":false}}}`, id, id, text)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
		w := httptest.NewRecorder()
		listener.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("update: %d %s", w.Code, w.Body)
		}
		var runs agentsv1alpha1.RunList
		_ = f.client.List(context.Background(), &runs)
		for _, run := range runs.Items {
			if !seen[run.Name] {
				seen[run.Name] = true
				return run.Name
			}
		}
		t.Fatal("the message made no Run")
		return ""
	}

	first := say(7, "hello")
	f.reconcileRun(first)
	f.waitRun(first, agentsv1alpha1.RunPhaseSucceeded)
	waitFor(t, func() bool { return f.run(first).Status.Delivered })
	for range 3 {
		f.reconcileRun(first)
	}
	if sent := f.telegram.messages(); len(sent) != 1 || sent[0] != "42: Hi! The edges are fine." {
		t.Fatalf("telegram got %q", sent)
	}

	second := say(8, "and now?")
	f.reconcileRun(second)
	f.waitRun(second, agentsv1alpha1.RunPhaseSucceeded)
	if f.run(second).Status.Turn.SessionID != f.run(first).Status.Turn.SessionID {
		t.Error("the second message did not continue the chat's session")
	}
	if requests := f.model.seen(); len(requests) != 2 || !strings.Contains(fmt.Sprint(requests[1]["messages"]), "Hi! The edges are fine.") {
		t.Errorf("the second turn did not see the first: %v", requests)
	}
	waitFor(t, func() bool { return len(f.telegram.messages()) == 2 })
}

// An unattended run whose call needs approval waits for it as v1 did: the
// Run is PendingApproval, its channel is told, and cancelling it ends it.
func TestAnUnattendedApprovalWaitsAndCancels(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) { s.Autonomy = agentsv1alpha1.AutonomySuggest }))
	f.model.script(toolCall("c1", "edges__list_edges", `{}`))
	run := createRun(t, f, "helper-api-1", agentsv1alpha1.RunTriggerAPI, "check the edges", nil)
	f.reconcileRun(run.Name)
	f.waitRun(run.Name, agentsv1alpha1.RunPhasePendingApproval)
	waitFor(t, func() bool { return len(f.telegram.messages()) == 1 })
	if sent := f.telegram.messages()[0]; !strings.Contains(sent, "waits for an approval") || !strings.Contains(sent, run.Name) {
		t.Errorf("the channel was told %q", sent)
	}

	resp, err := http.Post(f.url("runs", run.Name, "cancel"), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel: %s", resp.Status)
	}
	aborted := f.waitRun(run.Name, agentsv1alpha1.RunPhaseAborted)
	if aborted.Status.Message != "cancelled by alice" {
		t.Errorf("status = %+v", aborted.Status)
	}
}

// A Harness agent's turn runs on the harness runtime, reaching the edge's
// workspace as the agent, logged in with its claude-code Model, with its
// GitHub connection's token and the run's reasoning effort; it offers no
// tools of its own.
func TestAHarnessAgentRunsOnTheHarness(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:             agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:             agentsv1alpha1.HarnessClaude,
			ProviderRef:         &agentsv1alpha1.LocalObjectReference{Name: "claude"},
			DefaultModel:        "sonnet",
			Workspace:           agentsv1alpha1.HarnessWorkspaceEphemeral,
			GitHubConnectionRef: &agentsv1alpha1.LocalObjectReference{Name: "gh"},
		}}
	}))
	run := createRun(t, f, "helper-api-2", agentsv1alpha1.RunTriggerAPI, "fix the build", nil, func(r *agentsv1alpha1.Run) {
		r.Spec.HarnessSettings = &agentsv1alpha1.RunHarnessSettings{ReasoningEffort: "high"}
	})
	f.reconcileRun(run.Name)
	failed := f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	if !strings.Contains(failed.Status.Message, "the fake runner") {
		t.Fatalf("status = %+v", failed.Status)
	}
	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		t.Fatal("the harness runtime was never asked for the edge's runner")
	}
	if cfg.REST == nil {
		t.Fatalf("expected cfg.REST to be non-nil")
	}
	gotBearer := bearerFromREST(t, cfg.REST)
	if cfg.REST.Host != f.kcp.srv.URL+"/clusters/"+fakes.Cluster || cfg.REST.BearerToken != "" || cfg.REST.WrapTransport == nil || gotBearer != agentToken {
		t.Errorf("the harness reaches kcp with %+v (bearer=%q)", cfg.REST, gotBearer)
	}
	if cfg.Edge.Cluster != fakes.Cluster || cfg.Edge.Edge != "box" || cfg.ReasoningEffort != "high" || cfg.Workspace != harness.WorkspaceEphemeral {
		t.Errorf("config = %+v", cfg)
	}
	if len(cfg.Environment) != 2 || cfg.Environment[0].Name != "GH_TOKEN" || cfg.Environment[0].Value != "ghp-test" {
		t.Errorf("environment = %+v", cfg.Environment)
	}
	if cfg.PermissionMode != runner.PermissionModeAcceptEdits {
		t.Errorf("permissionMode = %q, want %q", cfg.PermissionMode, runner.PermissionModeAcceptEdits)
	}
}

func TestAHarnessTurnRefreshesBearerTokenPerRequest(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:     agentsv1alpha1.HarnessClaude,
			ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
		}}
	}))
	run := createRun(t, f, "helper-refresh-token", agentsv1alpha1.RunTriggerAPI, "long running turn", nil)
	f.reconcileRun(run.Name)
	f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		t.Fatal("the harness runtime was never asked for the edge's runner")
	}
	if got := bearerFromREST(t, cfg.REST); got != agentToken {
		t.Fatalf("initial bearer = %q, want %q", got, agentToken)
	}
	f.ids.setToken("rotated-agent-token")
	if got := bearerFromREST(t, cfg.REST); got != "rotated-agent-token" {
		t.Fatalf("rotated bearer = %q, want %q", got, "rotated-agent-token")
	}
}

func TestAHarnessTurnWiresRefreshMCPTokens(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:     agentsv1alpha1.HarnessClaude,
			ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
		}}
	}))
	configs := make(chan harness.Config, 1)
	mgr := fakes.Manager{C: f.client, Runs: f.runEvents}
	adapter, err := engine.New(engine.Options{
		Hooks:          &engine.Hooks{Clusters: mgr, Identities: f.ids, Store: f.own},
		Store:          f.turns,
		KCP:            &rest.Config{Host: f.kcp.srv.URL + "/clusters/addon-workspace"},
		HubExternalURL: "https://hub.example",
		Runtimes: map[string]runtime.Runtime{
			harness.Name: harness.New(harness.Options{NewRunner: func(cfg harness.Config) (dispatch.Runner, error) {
				configs <- cfg
				return nil, errors.New("fake runner unavailable")
			}}),
		},
		TitleModel: func(context.Context, resolve.Settings) (einomodel.BaseChatModel, error) {
			return nil, errors.New("title model disabled")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	f.runs = &runcontroller.Reconciler{Manager: mgr, Store: f.own, Turns: f.turns, Engine: adapter, Key: testKey}

	run := createRun(t, f, "helper-mcp-refresh", agentsv1alpha1.RunTriggerAPI, "use workspace tools", nil)
	f.reconcileRun(run.Name)
	f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	var cfg harness.Config
	select {
	case cfg = <-configs:
	default:
		t.Fatal("harness runtime was never invoked")
	}
	if len(cfg.MCPServers) == 0 {
		t.Fatalf("expected MCP servers to be attached")
	}
	if cfg.RefreshMCPTokens == nil || cfg.MCPTokenExpiresAt.IsZero() {
		t.Fatalf("expected RefreshMCPTokens and MCPTokenExpiresAt to be wired")
	}
	f.ids.setToken("rotated-mcp-token")
	got, exp, err := cfg.RefreshMCPTokens(t.Context())
	if err != nil || exp.IsZero() {
		t.Fatalf("RefreshMCPTokens = (%v, %s, %v)", got, exp, err)
	}
	for _, s := range cfg.MCPServers {
		if got[s.Name] != "rotated-mcp-token" {
			t.Fatalf("RefreshMCPTokens[%q] = %q, want rotated-mcp-token", s.Name, got[s.Name])
		}
	}
}

func TestHarnessAutonomyMapsToPermissionMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		autonomy string
		want     string
	}{
		{"auto", agentsv1alpha1.AutonomyAuto, runner.PermissionModeBypass},
		{"ask", agentsv1alpha1.AutonomyAsk, runner.PermissionModeAcceptEdits},
		{"unset", "", runner.PermissionModeAcceptEdits},
		{"suggest", agentsv1alpha1.AutonomySuggest, runner.PermissionModeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
				s.Autonomy = tc.autonomy
				s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					Harness:     agentsv1alpha1.HarnessClaude,
					ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
				}}
			}))
			run := createRun(t, f, "helper-pm-"+tc.name, agentsv1alpha1.RunTriggerAPI, "fix the build", nil)
			f.reconcileRun(run.Name)
			f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
			select {
			case cfg := <-f.harnessConfigs:
				if cfg.PermissionMode != tc.want {
					t.Errorf("autonomy %q -> PermissionMode %q, want %q", tc.autonomy, cfg.PermissionMode, tc.want)
				}
			default:
				t.Fatal("the harness runtime was never asked for the edge's runner")
			}
		})
	}
}

func TestHarnessWiresStoreOutputImage(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:     agentsv1alpha1.HarnessClaude,
			ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
		}}
	}))
	attSvc := &attachments.Service{Turns: f.turns, Blobs: objectstore.NewMemory()}
	f.hooks.Attachments = attSvc

	run := createRun(t, f, "helper-media-1", agentsv1alpha1.RunTriggerAPI, "generate a cat", nil)
	f.reconcileRun(run.Name)
	f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		t.Fatal("the harness runtime was never asked for the edge's runner")
	}
	if cfg.StoreOutputImage == nil {
		t.Fatal("expected StoreOutputImage to be wired for conversational harness turn")
	}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	id, err := cfg.StoreOutputImage(t.Context(), harness.OutputImage{
		Filename: "cat.png", MediaType: "image/png", Data: png,
	})
	if err != nil || !strings.HasPrefix(id, attachments.OutputIDPrefix) {
		t.Fatalf("StoreOutputImage = (%q, %v)", id, err)
	}
	var updated agentsv1alpha1.Run
	if err := f.client.Get(t.Context(), types.NamespacedName{Name: run.Name}, &updated); err != nil {
		t.Fatal(err)
	}
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	_, data, err := attSvc.Open(t.Context(), scope, "bob", updated.Status.Turn.SessionID, id)
	if err != nil || !bytes.Equal(data, png) {
		t.Fatalf("Open on shared run session: err=%v len=%d", err, len(data))
	}
}

// A Harness agent referencing a ModelProvider whose type does not match its harness fails, saying so.
func TestAHarnessAgentNeedsAHarnessCredential(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:     agentsv1alpha1.HarnessClaude,
			ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "gateway"},
		}}
	}))
	run := createRun(t, f, "helper-api-3", agentsv1alpha1.RunTriggerAPI, "fix the build", nil)
	f.reconcileRun(run.Name)
	failed := f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	if !strings.Contains(failed.Status.Message, "claude-code") {
		t.Errorf("status = %+v", failed.Status)
	}
}

func TestSideQuestionPromotionCascade(t *testing.T) {
	f := newFixture(t, agent(nil))
	var parent, activeSQ, archivedSQ, unrelated assistant.Session
	f.invoke("create-session", map[string]any{"title": "Parent"}, &parent)
	f.invoke("create-session", map[string]any{
		"title": "Active SQ",
		"settings": map[string]any{
			"kind":            "side-question",
			"parentSessionId": parent.ID,
			"parentItemSeq":   0,
		},
	}, &activeSQ)
	f.invoke("create-session", map[string]any{
		"title": "Archived SQ",
		"settings": map[string]any{
			"kind":            "side-question",
			"parentSessionId": parent.ID,
			"parentItemSeq":   0,
		},
	}, &archivedSQ)
	f.invoke("edit-session", map[string]any{"sessionID": archivedSQ.ID, "archived": true}, &archivedSQ)
	f.invoke("create-session", map[string]any{"title": "Other private"}, &unrelated)

	var promoted assistant.Session
	f.invoke("edit-session", map[string]any{"sessionID": parent.ID, "visibility": "shared"}, &promoted)
	if promoted.Visibility != assistant.VisibilityShared {
		t.Fatalf("parent visibility = %q, want shared", promoted.Visibility)
	}

	// Bob can now see the parent and both its active and archived side questions,
	// while alice's unrelated private thread stays hidden.
	var bobSessions struct{ Items []assistant.Session }
	f.invokeAs("bob", "sessions", map[string]any{}, &bobSessions)
	if len(bobSessions.Items) != 2 {
		t.Fatalf("bob active sessions = %+v, want parent + activeSQ", bobSessions.Items)
	}
	var bobArchived struct{ Items []assistant.Session }
	f.invokeAs("bob", "sessions", map[string]any{"archived": true}, &bobArchived)
	if len(bobArchived.Items) != 1 || bobArchived.Items[0].ID != archivedSQ.ID {
		t.Fatalf("bob archived sessions = %+v, want archivedSQ", bobArchived.Items)
	}

	// Retry cascade: if another private side question is attached later or was skipped,
	// creator re-sharing an already-shared parent promotes it idempotently, while
	// a non-creator rename does not fail.
	lateSQ, err := f.turns.CreateSession(context.Background(), assistant.Session{
		Scope:      assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"},
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(fmt.Sprintf(`{"kind":"side-question","parentSessionId":%q,"parentItemSeq":0}`, parent.ID)),
	})
	if err != nil {
		t.Fatal(err)
	}
	var retried assistant.Session
	f.invokeAs("alice", "edit-session", map[string]any{"sessionID": parent.ID, "visibility": "shared"}, &retried)
	if retried.Visibility != assistant.VisibilityShared {
		t.Fatalf("retried parent = %+v", retried)
	}
	if _, err := f.turns.GetSession(context.Background(), retried.Scope, assistant.Viewer{User: "bob"}, lateSQ.ID); err != nil {
		t.Fatalf("bob still cannot see retried side question: %v", err)
	}
	var renamed assistant.Session
	f.invokeAs("bob", "edit-session", map[string]any{"sessionID": parent.ID, "title": "Renamed by Bob"}, &renamed)
	if renamed.Title != "Renamed by Bob" {
		t.Fatalf("bob rename on shared parent = %+v", renamed)
	}
}

func TestRunsCannotContinuePrivateSessions(t *testing.T) {
	f := newFixture(t, agent(nil))
	var priv assistant.Session
	f.invokeAs("alice", "create-session", map[string]any{"title": "Alice secret"}, &priv)

	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	_, err := f.adapter.Start(context.Background(), engine.StartRequest{
		Scope:           scope,
		SessionID:       priv.ID,
		Actor:           "api",
		Trigger:         agentsv1alpha1.RunTriggerAPI,
		ClientRequestID: "run-priv-1",
		Input:           "exfiltrate",
	})
	if !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("Adapter.Start on private session = %v, want ErrInvalid", err)
	}

	run := createRun(t, f, "helper-priv-run", agentsv1alpha1.RunTriggerAPI, "exfiltrate", nil, func(r *agentsv1alpha1.Run) {
		r.Spec.SessionID = priv.ID
	})
	f.reconcileRun(run.Name)
	done := f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed)
	if done.Status.Turn != nil {
		t.Fatalf("failed private-session run should not start a turn: %+v", done.Status.Turn)
	}
	items, err := f.turns.ListItems(context.Background(), fakes.Cluster, priv.ID, assistantstore.ListOptions{Limit: 10})
	if err != nil || len(items) != 0 {
		t.Fatalf("private session was modified: items=%+v err=%v", items, err)
	}
}

func TestPerUserMemoryStrictBoundary(t *testing.T) {
	f := newFixture(t, agent(nil))
	ctx := context.Background()
	sharedNote, err := f.own.PutMemory(ctx, fakes.Cluster, "agent-uid", store.Memory{Title: "team", Body: "TEAM_STANDUP_AT_9"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.own.PutMemory(ctx, fakes.Cluster, "agent-uid", store.Memory{OwnerUser: "alice", Title: "alice-pref", Body: "ALICE_PRIVATE_SECRET"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.own.PutMemory(ctx, fakes.Cluster, "agent-uid", store.Memory{OwnerUser: "bob", Title: "bob-pref", Body: "BOB_PRIVATE_SECRET"}); err != nil {
		t.Fatal(err)
	}

	// 1. Alice's private thread recalls shared + Alice's private memory (never Bob's),
	//    saves to Alice's private memory, and refuses to delete the shared note.
	var alicePriv assistant.Session
	f.invokeAs("alice", "create-session", map[string]any{"title": "Alice private"}, &alicePriv)
	f.model.script(
		toolCall("m1", "memory_save", `{"title":"alice-new","body":"ALICE_NEW_NOTE"}`),
		toolCall("m2", "memory_list", `{}`),
		toolCall("m3", "memory_forget", fmt.Sprintf(`{"id":%q}`, sharedNote.ID)),
		text("done private"),
	)
	var started struct{ Turn assistant.Turn }
	f.invokeAs("alice", "turn", map[string]any{"sessionID": alicePriv.ID, "content": "hi", "clientRequestID": "ap-1"}, &started)
	f.waitTurn(started.Turn.ID, assistant.TurnCompleted)

	reqs := f.model.seen()
	privPrompt := systemText(reqs[0])
	if !strings.Contains(privPrompt, "TEAM_STANDUP_AT_9") || !strings.Contains(privPrompt, "ALICE_PRIVATE_SECRET") {
		t.Fatalf("alice private prompt missing expected memory:\n%s", privPrompt)
	}
	if strings.Contains(privPrompt, "BOB_PRIVATE_SECRET") {
		t.Fatalf("alice private prompt leaked bob memory:\n%s", privPrompt)
	}

	// Shared notes remain untouched; Alice's new note is stored under OwnerUser="alice".
	sharedAfter, _ := f.own.ListMemories(ctx, fakes.Cluster, "agent-uid", store.MemoryQuery{})
	if len(sharedAfter) != 1 || sharedAfter[0].ID != sharedNote.ID {
		t.Fatalf("shared notes mutated from private thread: %+v", sharedAfter)
	}
	aliceAfter, _ := f.own.ListMemories(ctx, fakes.Cluster, "agent-uid", store.MemoryQuery{OwnerUser: "alice"})
	if len(aliceAfter) != 2 {
		t.Fatalf("alice private notes = %+v, want 2", aliceAfter)
	}

	// 2. A shared thread recalls ONLY shared memory and writes to shared memory.
	var sharedSess assistant.Session
	f.invokeAs("alice", "create-session", map[string]any{"title": "Team thread", "visibility": "shared"}, &sharedSess)
	f.model.script(
		toolCall("s1", "memory_save", `{"title":"team-new","body":"TEAM_SHARED_NOTE"}`),
		text("done shared"),
	)
	f.invokeAs("alice", "turn", map[string]any{"sessionID": sharedSess.ID, "content": "team check", "clientRequestID": "sh-1"}, &started)
	f.waitTurn(started.Turn.ID, assistant.TurnCompleted)

	reqsAfter := f.model.seen()
	sharedPrompt := systemText(reqsAfter[len(reqsAfter)-2])
	if !strings.Contains(sharedPrompt, "TEAM_STANDUP_AT_9") {
		t.Fatalf("shared prompt missing shared memory:\n%s", sharedPrompt)
	}
	if strings.Contains(sharedPrompt, "ALICE_PRIVATE_SECRET") || strings.Contains(sharedPrompt, "ALICE_NEW_NOTE") || strings.Contains(sharedPrompt, "BOB_PRIVATE_SECRET") {
		t.Fatalf("shared prompt leaked private memory:\n%s", sharedPrompt)
	}
	sharedFinal, _ := f.own.ListMemories(ctx, fakes.Cluster, "agent-uid", store.MemoryQuery{})
	if len(sharedFinal) != 2 {
		t.Fatalf("shared notes after shared turn = %+v, want 2", sharedFinal)
	}

	// 3. System-started Run creates a shared session.
	run := createRun(t, f, "helper-shared-run", agentsv1alpha1.RunTriggerAPI, "check run", nil)
	f.model.script(text("run ok"))
	f.reconcileRun(run.Name)
	doneRun := f.waitRun(run.Name, agentsv1alpha1.RunPhaseSucceeded)
	runSess, err := f.turns.GetSession(ctx, assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}, assistant.Viewer{System: true}, doneRun.Status.Turn.SessionID)
	if err != nil || runSess.Visibility != assistant.VisibilityShared {
		t.Fatalf("run session = %+v, %v; want shared", runSess, err)
	}
}

func TestStartAppliesSessionTitleAndSettingsOnce(t *testing.T) {
	f := newFixture(t, agent(nil))
	ctx := context.Background()
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}

	longTitle := "Implement: " + strings.Repeat("x", 160) // > 120 chars, <= 200 chars
	f.model.script(text("first ok"))
	turn1, err := f.adapter.Start(ctx, engine.StartRequest{
		Scope:           scope,
		SessionID:       "sched-session-1",
		Title:           longTitle,
		Settings:        json.RawMessage(`{"folder":"Factory / Web"}`),
		Actor:           "schedule/daily",
		Trigger:         agentsv1alpha1.RunTriggerSchedule,
		ClientRequestID: "run/sched-1",
		Input:           "first run",
	})
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	f.waitTurn(turn1.ID, assistant.TurnCompleted)

	sess, err := f.turns.GetSession(ctx, scope, assistant.Viewer{System: true}, "sched-session-1")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Title != longTitle {
		t.Errorf("session title = %q (len=%d), want %q", sess.Title, len(sess.Title), longTitle)
	}
	var settings map[string]any
	if err := json.Unmarshal(sess.Settings, &settings); err != nil || settings["folder"] != "Factory / Web" {
		t.Errorf("session settings = %s, err=%v", sess.Settings, err)
	}

	// Continuing an existing deterministic session does not overwrite its title or settings.
	f.model.script(text("second ok"))
	turn2, err := f.adapter.Start(ctx, engine.StartRequest{
		Scope:           scope,
		SessionID:       "sched-session-1",
		Title:           "Overwrite attempt",
		Settings:        json.RawMessage(`{"folder":"Other"}`),
		Actor:           "schedule/daily",
		Trigger:         agentsv1alpha1.RunTriggerSchedule,
		ClientRequestID: "run/sched-2",
		Input:           "second run",
	})
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	f.waitTurn(turn2.ID, assistant.TurnCompleted)

	after, err := f.turns.GetSession(ctx, scope, assistant.Viewer{System: true}, "sched-session-1")
	if err != nil {
		t.Fatal(err)
	}
	var afterSettings map[string]any
	_ = json.Unmarshal(after.Settings, &afterSettings)
	if after.Title != longTitle || afterSettings["folder"] != "Factory / Web" {
		t.Errorf("continued session mutated: title=%q settings=%s", after.Title, after.Settings)
	}

	cjkTitle := strings.Repeat("漢", engine.MaxSessionTitleRunes) // 600 bytes, 200 runes
	f.model.script(text("cjk ok"))
	turnCJK, err := f.adapter.Start(ctx, engine.StartRequest{
		Scope:           scope,
		SessionID:       "sched-session-cjk",
		Title:           cjkTitle,
		Actor:           "schedule/daily",
		Trigger:         agentsv1alpha1.RunTriggerSchedule,
		ClientRequestID: "run/sched-cjk",
		Input:           "cjk run",
	})
	if err != nil {
		t.Fatalf("cjk Start: %v", err)
	}
	f.waitTurn(turnCJK.ID, assistant.TurnCompleted)
	cjkSess, err := f.turns.GetSession(ctx, scope, assistant.Viewer{System: true}, "sched-session-cjk")
	if err != nil {
		t.Fatal(err)
	}
	if cjkSess.Title != cjkTitle {
		t.Errorf("cjk session title len = %d bytes, want %d bytes (%d runes)", len(cjkSess.Title), len(cjkTitle), engine.MaxSessionTitleRunes)
	}
}

func TestSessionTitleClipsByRunes(t *testing.T) {
	cjk200 := strings.Repeat("漢", 200)
	cjk210 := strings.Repeat("漢", 210)
	cases := []struct {
		name     string
		in       string
		maxRunes int
		want     string
	}{
		{name: "200 CJK runes preserved", in: cjk200, maxRunes: 200, want: cjk200},
		{name: "210 CJK runes clipped to 200", in: cjk210, maxRunes: 200, want: cjk200},
		{name: "multiline CRLF trimmed first line", in: "  first line  \r\nsecond line", maxRunes: 200, want: "first line"},
		{name: "non-positive maxRunes", in: "hello", maxRunes: 0, want: ""},
		{name: "negative maxRunes", in: "hello", maxRunes: -5, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := engine.SessionTitle(tc.in, tc.maxRunes); got != tc.want {
				t.Errorf("SessionTitle(%q, %d) = %q (bytes=%d), want %q (bytes=%d)", tc.in, tc.maxRunes, got, len(got), tc.want, len(tc.want))
			}
		})
	}
}

func createRun(t *testing.T, f *fixture, name, trigger, input string, delivery *agentsv1alpha1.RunDelivery, mutate ...func(*agentsv1alpha1.Run)) *agentsv1alpha1.Run {
	t.Helper()
	var a agentsv1alpha1.Agent
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: "helper"}, &a); err != nil {
		t.Fatal(err)
	}
	if err := f.own.PutRunInput(context.Background(), fakes.Cluster, name, input); err != nil {
		t.Fatal(err)
	}
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: name, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: a.Name, UID: a.UID}},
			// As runs.Create makes it.
			Finalizers:  []string{agentsv1alpha1.RunFinalizer},
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: a.Name, Trigger: trigger, InputPreview: input, Delivery: delivery},
	}
	for _, fn := range mutate {
		fn(run)
	}
	if err := f.client.Create(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	return run
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
