//go:build e2e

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

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// agentsBinaryEnv names the agents add-on binary under test.
	agentsBinaryEnv     = "RAILGRID_AGENTS_BIN"
	defaultAgentsBinary = "../../bin/railgrid-agents"
	agentsExport        = "agents.providers.railgrid.ai"

	// agentsAddon is the core add-on the hub under test is started with, and
	// agentsWorkspace where the hub keeps it.
	agentsAddon     = "agents"
	agentsWorkspace = "root:railgrid:system:addons:" + agentsAddon
	agentsAPI       = "/apis/agents.ai.railgrid.ai/v1alpha1"
)

var (
	agentsGVR    = schema.GroupVersionResource{Group: "agents.ai.railgrid.ai", Version: "v1alpha1", Resource: "agents"}
	agentRunsGVR = schema.GroupVersionResource{Group: "agents.ai.railgrid.ai", Version: "v1alpha1", Resource: "runs"}
	schedulesGVR = schema.GroupVersionResource{Group: "agents.ai.railgrid.ai", Version: "v1alpha1", Resource: "schedules"}
	webhooksGVR  = schema.GroupVersionResource{Group: "agents.ai.railgrid.ai", Version: "v1alpha1", Resource: "webhooks"}
	triggersGVR  = schema.GroupVersionResource{Group: "agents.ai.railgrid.ai", Version: "v1alpha1", Resource: "triggers"}
	saGVR        = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
)

// fakeChat is an OpenAI-compatible chat completions endpoint that answers
// every request with reply, streamed.
func fakeChat(reply string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			// The ai add-on's probe: the model it serves.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5"}]}`))
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		// A stream that ends without a finish reason is an incomplete one.
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": reply}}}})
		done, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk, done)
	})
}

// TestAgentsAddon installs agents as a core add-on on top of ai and edges,
// which it requires: `init` binds ai and edges in the add-on's workspace and
// names their exports' identities in its claims; a workspace binds agents
// only next to them; an Agent gets a ServiceAccount of its own and
// conditions saying its Model is not there yet; the add-on grants that
// ServiceAccount `use` on the Model it names in a role of its own; a
// Schedule's fire is a Run, whose turn fails on the Model not being there,
// not on a grant; a delivery posted to a Webhook's URL on the public listener
// fires the Trigger routing from it, and is read back with the deliveries
// verb through kcp; a chat turn is refused while the Agent is not Ready; and,
// once the Model is there, with no grant written by anyone, a chat turn
// through the chat verbs answers from a fake model.
func TestAgentsAddon(t *testing.T) {
	alice := as(t, "e2e-alice")
	ctx := t.Context()

	org := createOrganization(t, alice, "Agents")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if slices.Contains(catalog(t, alice, scope), "Agents") {
		t.Fatal("the catalog offers Agents before init")
	}

	// The add-ons agents requires are installed first: its init binds them.
	ai := appsInstall(t, aiAddon, aiBinaryEnv, defaultAIBinary)
	appsInstall(t, edgesAddon, edgesBinaryEnv, defaultEdgesBinary)
	agents := appsInstall(t, agentsAddon, agentsBinaryEnv, defaultAgentsBinary)

	export, err := kcpAdmin(t, agentsWorkspace).Resource(apiExportsGVR).Get(ctx, agentsExport, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the agents APIExport: %v", err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	for _, raw := range claims {
		claim := raw.(map[string]any)
		group, _ := claim["group"].(string)
		if identity, _ := claim["identityHash"].(string); (group == "ai.railgrid.ai" || group == "edges.railgrid.ai") && identity == "" {
			t.Errorf("the claim on %s/%s names no identity", group, claim["resource"])
		}
	}

	// A workspace binds agents only where ai and edges are bound.
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", agentsAddon, nil), metav1.CreateOptions{}); err == nil {
		t.Fatal("agents was bound in a workspace that binds none of the add-ons it requires")
	}
	appsBind(t, alice, scope, teamCluster, aiAddon, "ai.providers.railgrid.ai")
	appsBind(t, alice, scope, teamCluster, edgesAddon, edgesExport)
	appsBind(t, alice, scope, teamCluster, agentsAddon, agentsExport)
	entry(t, alice, agentsWorkspace, false)

	// The server, with its public listener on a port of its own and its
	// stores in memory. There is no turn engine yet.
	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	public := fmt.Sprintf("http://127.0.0.1:%d", ports[0])
	agents.serve(t, agentsAddon,
		fmt.Sprintf("AGENTS_PUBLIC_ADDR=127.0.0.1:%d", ports[0]), "AGENTS_PUBLIC_URL="+public, "AGENTS_INBOUND_KEY=e2e")
	// The ai add-on finds a Model Ready (its probe), which the Agent waits on.
	ai.serve(t, aiAddon, "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=true")

	ws := alice.cluster(t, teamCluster)

	// An Agent gets its own ServiceAccount, recorded on its status, and says
	// it cannot run: its Model is not there.
	if _, err := ws.Resource(agentsGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Agent", "helper", map[string]any{
		"displayName": "Helper",
		"runtime":     map[string]any{"type": "Model", "model": map[string]any{"modelRef": map[string]any{"name": "smart"}}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating an Agent: %v", err)
	}
	var account string
	wait(t, "the Agent's ServiceAccount and conditions", func(ctx context.Context) (bool, error) {
		agent, err := ws.Resource(agentsGVR).Get(ctx, "helper", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		account, _, _ = unstructured.NestedString(agent.Object, "status", "serviceAccount", "name")
		got := conditions(agent)
		return account != "" && conditionTrue(agent, "IdentityReady") &&
			slices.Contains(got, "ModelUsable=False/NotFound") && slices.Contains(got, "Ready=False/NotReady"), fmt.Errorf("%q %v", account, got)
	})
	sa, err := kcpAdmin(t, teamCluster).Resource(saGVR).Namespace("default").Get(ctx, account, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Agent's ServiceAccount: %v", err)
	}
	if sa.GetLabels()["railgrid.ai/owner"] != "agents" || len(sa.GetOwnerReferences()) != 1 {
		t.Errorf("the ServiceAccount carries %v, owned by %v", sa.GetLabels(), sa.GetOwnerReferences())
	}

	// The add-on grants the ServiceAccount `use` on the Model the Agent
	// names, by name, in a role and binding named like it and owned by the
	// Agent, before the Model is even there.
	kube := alice.kube(t, teamCluster)
	wait(t, "the Agent's role and binding", func(ctx context.Context) (bool, error) {
		role, err := kube.RbacV1().ClusterRoles().Get(ctx, account, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		binding, err := kube.RbacV1().ClusterRoleBindings().Get(ctx, account, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		granted := false
		for _, rule := range role.Rules {
			granted = granted || (slices.Contains(rule.Resources, "models") && slices.Equal(rule.ResourceNames, []string{"smart"}) && slices.Equal(rule.Verbs, []string{"use"}))
		}
		owned := len(role.OwnerReferences) == 1 && role.OwnerReferences[0].Kind == "Agent" && role.Labels["railgrid.ai/owner"] == "agents"
		bound := len(binding.Subjects) == 1 && binding.Subjects[0].Name == account && binding.RoleRef.Name == account
		return granted && owned && bound, fmt.Errorf("role %v %v, binding %v", role.Rules, role.OwnerReferences, binding.Subjects)
	})

	// A wakeup Schedule fires once: a Run of the Agent, whose turn fails on
	// the Model not being there, and not on a missing grant. Nobody waits
	// for an unattended run, and nothing ran, so it is not failed: it goes
	// back to Pending for its next attempt, saying what refused this one.
	runAt := time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339)
	if _, err := ws.Resource(schedulesGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Schedule", "nudge", map[string]any{
		"agentRef": "helper", "type": "wakeup", "runAt": runAt, "task": "check the deploy",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Schedule: %v", err)
	}
	var fired string
	wait(t, "the Schedule's Run", func(ctx context.Context) (bool, error) {
		sched, err := ws.Resource(schedulesGVR).Get(ctx, "nudge", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		fired, _, _ = unstructured.NestedString(sched.Object, "status", "lastRunName")
		if fired == "" {
			return false, fmt.Errorf("status %v", sched.Object["status"])
		}
		run, err := ws.Resource(agentRunsGVR).Get(ctx, fired, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		trigger, _, _ := unstructured.NestedString(run.Object, "spec", "trigger")
		phase, _, _ := unstructured.NestedString(run.Object, "status", "phase")
		message, _, _ := unstructured.NestedString(run.Object, "status", "message")
		return trigger == "wakeup" && phase == "Pending" && strings.Contains(message, "failed before anything ran") && strings.Contains(message, "smart") && !strings.Contains(message, "may not use"),
			fmt.Errorf("%s %s %q", trigger, phase, message)
	})

	// A Webhook and a Trigger routing from it: a push posted to its URL fires
	// the Trigger, a pull request does not.
	if _, err := ws.Resource(webhooksGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Webhook", "github", map[string]any{
		"source": "github",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Webhook: %v", err)
	}
	if _, err := ws.Resource(triggersGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Trigger", "on-push", map[string]any{
		"agentRef": "helper", "webhookRef": "github", "task": "look at the push", "filter": map[string]any{"eventType": "push"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Trigger: %v", err)
	}
	var url string
	wait(t, "the Webhook's URL and route", func(ctx context.Context) (bool, error) {
		wh, err := ws.Resource(webhooksGVR).Get(ctx, "github", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		url, _, _ = unstructured.NestedString(wh.Object, "status", "url")
		routes, _, _ := unstructured.NestedSlice(wh.Object, "status", "routes")
		return strings.HasPrefix(url, public+"/webhooks/"+teamCluster+"/github/") && len(routes) == 1, fmt.Errorf("%v", wh.Object["status"])
	})
	deliver := func(event, id string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"ref":"refs/heads/main","repository":{"full_name":"acme/app"}}`))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("posting to the webhook: %v", err)
		}
		defer resp.Body.Close() //nolint:errcheck
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	// What arrived, through kcp: the deliveries verb.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	verb := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, hub.url+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+alice.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	deliveries := "/clusters/" + teamCluster + agentsAPI + "/webhooks/github/deliveries"
	// A post is recorded and answered at once; the add-on fans it out to the
	// Triggers after, and the delivery says what each made of it.
	posted := func(event, id string) string {
		t.Helper()
		code, out := deliver(event, id)
		deliveryID, _ := out["deliveryID"].(string)
		if code != http.StatusAccepted || out["status"] != "pending" || deliveryID == "" {
			t.Fatalf("a %s: %d %v", event, code, out)
		}
		return deliveryID
	}
	settled := func(what, deliveryID string) map[string]any {
		t.Helper()
		var d map[string]any
		wait(t, what+" to be fanned out", func(context.Context) (bool, error) {
			code, raw := verb(http.MethodGet, deliveries+"/"+deliveryID, nil)
			d = nil
			_ = json.Unmarshal(raw, &d)
			return code == http.StatusOK && d["outcome"] != "pending", fmt.Errorf("%d %s", code, raw)
		})
		return d
	}
	if d := settled("a pull request", posted("pull_request", "d-0")); d["outcome"] != "filtered" {
		t.Errorf("a pull request: %v", d)
	}
	d := settled("a push", posted("push", "d-1"))
	routes, _ := d["routes"].([]any)
	if d["outcome"] != "fired" || len(routes) != 1 {
		t.Fatalf("a push: %v", d)
	}
	runName, _ := routes[0].(map[string]any)["runName"].(string)
	run, err := ws.Resource(agentRunsGVR).Get(ctx, runName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Trigger's Run: %v", err)
	}
	if trigger, _, _ := unstructured.NestedString(run.Object, "spec", "trigger"); trigger != "event" {
		t.Errorf("the Trigger's Run has trigger %q", trigger)
	}
	wait(t, "the Trigger's status to name the Run", func(ctx context.Context) (bool, error) {
		trig, err := ws.Resource(triggersGVR).Get(ctx, "on-push", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		last, _, _ := unstructured.NestedString(trig.Object, "status", "lastRunName")
		return last == runName, fmt.Errorf("%v", trig.Object["status"])
	})
	// A redelivery is recorded too, and fans out to the Run already there.
	settled("a redelivery", posted("push", "d-1"))
	if list, err := ws.Resource(agentRunsGVR).List(ctx, metav1.ListOptions{LabelSelector: "agents.ai.railgrid.ai/agent=helper"}); err != nil || len(list.Items) != 2 {
		t.Errorf("runs after a redelivery: %d, %v; want the Schedule's and the Trigger's", len(list.Items), err)
	}
	wait(t, "kcp to forward the deliveries verb", func(context.Context) (bool, error) {
		code, raw := verb(http.MethodGet, deliveries, nil)
		var list struct {
			Items []map[string]any `json:"items"`
		}
		_ = json.Unmarshal(raw, &list)
		return code == http.StatusOK && len(list.Items) == 3, fmt.Errorf("%d %s", code, raw)
	})

	// The run verb starts a Run, as the caller asked, once per key.
	code, raw := verb(http.MethodPost, "/clusters/"+teamCluster+agentsAPI+"/agents/helper/run", map[string]any{"task": "hello", "idempotencyKey": "k"})
	if code != http.StatusAccepted || !strings.Contains(string(raw), `"runId"`) {
		t.Errorf("the run verb: %d %s", code, raw)
	}

	// A chat turn is refused, with a 409 that says why, while the Agent is
	// not Ready: its Model is not there.
	if code, raw := verb(http.MethodPost, "/clusters/"+teamCluster+agentsAPI+"/agents/helper/turn", map[string]any{"input": map[string]any{"sessionID": "none", "content": "hi"}}); code != http.StatusConflict || !strings.Contains(string(raw), "not_ready") {
		t.Errorf("a turn on an agent not ready: %d %s", code, raw)
	}

	// A chat with the Agent, through kcp, on a fake model: its Model and the
	// provider's key. Nobody grants the Agent anything: the add-on did.
	model := httptest.NewServer(fakeChat("pong"))
	t.Cleanup(model.Close)
	if _, err := ws.Resource(modelProvidersGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "ModelProvider", "gateway", map[string]any{
		"type": "openai-compatible", "baseURL": model.URL + "/v1", "secretRef": map[string]any{"name": "gateway-key"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a ModelProvider: %v", err)
	}
	if _, err := kube.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway-key", Labels: map[string]string{"railgrid.ai/owner": "ai"}},
		StringData: map[string]string{"apiKey": "sk-e2e"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the provider's Secret: %v", err)
	}
	if _, err := ws.Resource(modelsGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "Model", "smart", map[string]any{
		"providerRef": map[string]any{"name": "gateway"}, "model": "gpt-5",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Model: %v", err)
	}
	wait(t, "the Agent to be Ready", func(ctx context.Context) (bool, error) {
		agent, err := ws.Resource(agentsGVR).Get(ctx, "helper", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return conditionTrue(agent, "PermissionsReady") && conditionTrue(agent, "Ready"), fmt.Errorf("%v", conditions(agent))
	})
	chat := func(name string, input any, out any) {
		t.Helper()
		code, raw := verb(http.MethodPost, "/clusters/"+teamCluster+agentsAPI+"/agents/helper/"+name, map[string]any{"input": input})
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || code != http.StatusOK {
			t.Fatalf("the %s verb: %d %s", name, code, raw)
		}
		if out != nil {
			if err := json.Unmarshal(env.Result, out); err != nil {
				t.Fatalf("the %s verb's result %s: %v", name, env.Result, err)
			}
		}
	}
	var session struct {
		ID string `json:"id"`
	}
	chat("create-session", map[string]any{"title": "e2e"}, &session)
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	chat("turn", map[string]any{"sessionID": session.ID, "content": "ping"}, &started)
	wait(t, "the chat turn to complete", func(context.Context) (bool, error) {
		var status struct {
			Turn struct {
				Status string          `json:"status"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			} `json:"turn"`
		}
		chat("turn-status", map[string]any{"sessionID": session.ID, "turnID": started.Turn.ID}, &status)
		return status.Turn.Status == "completed" && strings.Contains(string(status.Turn.Result), "pong"),
			fmt.Errorf("%s %s %s", status.Turn.Status, status.Turn.Result, status.Turn.Error)
	})

	// Deleting the Webhook purges its deliveries and lets it go.
	if err := ws.Resource(webhooksGVR).Delete(ctx, "github", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the Webhook to go", func(ctx context.Context) (bool, error) {
		_, err := ws.Resource(webhooksGVR).Get(ctx, "github", metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
}
