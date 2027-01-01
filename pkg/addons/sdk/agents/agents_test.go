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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

func TestIsTerminalRunPhase(t *testing.T) {
	terminal := []string{RunPhaseSucceeded, RunPhaseFailed, RunPhaseAborted}
	for _, p := range terminal {
		if !IsTerminalRunPhase(p) {
			t.Errorf("IsTerminalRunPhase(%q) = false, want true", p)
		}
	}
	nonTerminal := []string{"", RunPhasePending, RunPhaseRunning, RunPhasePendingApproval}
	for _, p := range nonTerminal {
		if IsTerminalRunPhase(p) {
			t.Errorf("IsTerminalRunPhase(%q) = true, want false", p)
		}
	}
}

const testConsumerCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.consumer.example.dev
spec:
  group: consumer.example.dev
  names: {kind: Widget, listKind: WidgetList, plural: widgets, singular: widget}
  scope: Cluster
  versions:
  - name: v1alpha1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

func TestUseHelpersValidateWithAddon(t *testing.T) {
	cases := []struct {
		name string
		use  addon.Use
	}{
		{"agents-read", UseAgentsRead()},
		{"agents-run", UseAgentsRun()},
		{"run-traces", UseRunTraces()},
		{"webhook-deliveries", UseWebhookDeliveries()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.use.Addon != Addon || tc.use.Group != Group {
				t.Fatalf("unexpected coordinates: %+v", tc.use)
			}
			read := map[string]bool{}
			for _, res := range tc.use.Resources {
				if !strings.Contains(res.Resource, "/") && slices.Contains(res.Verbs, "get") {
					read[res.Resource] = true
				}
			}
			for _, res := range tc.use.Resources {
				if kind, _, ok := strings.Cut(res.Resource, "/"); ok && !read[kind] {
					t.Errorf("verb %s missing get on %s", res.Resource, kind)
				}
			}
			a := addon.Addon{
				Name:    "test-consumer",
				Group:   "consumer.example.dev",
				Version: "v1alpha1",
				CRDs:    fstest.MapFS{"consumer.example.dev_widgets.yaml": {Data: []byte(testConsumerCRD)}},
				Uses:    []addon.Use{tc.use},
			}
			if _, err := a.Generate(); err != nil {
				t.Fatalf("addon.Generate() rejected %s: %v", tc.name, err)
			}
		})
	}
}

func TestResourceReaders(t *testing.T) {
	scheme := runtime.NewScheme()
	ts := "2026-12-31T20:00:00Z"
	agent := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "agents.ai.railgrid.ai/v1alpha1",
			"kind":       "Agent",
			"metadata": map[string]any{
				"name": "coder",
				"uid":  "agent-uid-1",
			},
			"spec": map[string]any{
				"displayName":          "Coder",
				"description":          "Coding agent",
				"autonomy":             "auto",
				"workspacePermissions": "Write",
				"runtime": map[string]any{
					"type": "Harness",
					"harness": map[string]any{
						"harness": "claude",
						"edgeRef": map[string]any{
							"kind": "LinuxServer",
							"name": "edge-1",
						},
					},
				},
			},
			"status": map[string]any{
				"observedGeneration": int64(2),
				"serviceAccount": map[string]any{
					"namespace": "default",
					"name":      "agent-coder",
				},
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "reason": "Ready", "message": "OK"},
				},
			},
		},
	}
	run := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "agents.ai.railgrid.ai/v1alpha1",
			"kind":       "Run",
			"metadata": map[string]any{
				"name": "run-1",
				"uid":  "run-uid-1",
			},
			"spec": map[string]any{
				"agentRef":       "coder",
				"trigger":        "api",
				"sessionID":      "sess-1",
				"idempotencyKey": "idem-1",
				"inputPreview":   "Fix bug",
			},
			"status": map[string]any{
				"phase":      RunPhaseSucceeded,
				"message":    "done",
				"output":     "fixed it",
				"startedAt":  ts,
				"finishedAt": ts,
				"delivered":  true,
				"turn": map[string]any{
					"sessionID":    "sess-1",
					"turnID":       "turn-1",
					"workspaceKey": "ws-key",
					"branch":       "feat/fix",
				},
				"usage": map[string]any{
					"inputTokens":  int64(100),
					"outputTokens": int64(50),
					"usdMicros":    int64(250),
					"completeness": "complete",
					"costBasis":    "provider_reported",
				},
				"result": map[string]any{
					"baseCommit":   strings.Repeat("a", 40),
					"commit":       strings.Repeat("b", 40),
					"resultDigest": strings.Repeat("c", 64),
					"branch":       "agents/run-1",
					"pullRequest": map[string]any{
						"number": int64(7),
						"url":    "https://github.com/acme/repo/pull/7",
						"base":   "main",
					},
				},
				"conditions": []any{
					map[string]any{"type": "TurnStarted", "status": "True", "reason": "Started"},
					map[string]any{"type": "Working", "status": "False", "reason": "Succeeded"},
				},
			},
		},
	}
	webhook := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "agents.ai.railgrid.ai/v1alpha1",
			"kind":       "Webhook",
			"metadata": map[string]any{
				"name": "gh-hook",
				"uid":  "wh-uid-1",
			},
			"spec": map[string]any{
				"source":            "github",
				"displayName":       "GitHub Hook",
				"deliveryRetention": int64(100),
				"recordBodies":      false,
			},
			"status": map[string]any{
				"url":          "https://agents.example/wh/tok",
				"lastReceived": ts,
				"lastDelivery": map[string]any{
					"time":       ts,
					"outcome":    "fired",
					"deliveryID": "del-1",
					"routed":     int64(1),
					"fired":      int64(1),
				},
				"routes": []any{
					map[string]any{"name": "trig-pr"},
				},
				"conditions": []any{
					map[string]any{"type": "Validated", "status": "True", "reason": "Valid", "message": "OK"},
				},
			},
		},
	}

	dyn := dynamicfake.NewSimpleDynamicClient(scheme, agent, run, webhook)
	client, err := NewWithDynamic(&rest.Config{Host: "http://example.invalid"}, dyn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	gotAgent, err := client.GetAgent(ctx, "coder")
	if err != nil {
		t.Fatal(err)
	}
	if !gotAgent.Ready || gotAgent.Harness != "claude" || gotAgent.EdgeName != "edge-1" || gotAgent.ServiceAccountName != "agent-coder" {
		t.Fatalf("unexpected agent: %+v", gotAgent)
	}
	if list, err := client.ListAgents(ctx, metav1.ListOptions{}); err != nil || len(list) != 1 {
		t.Fatalf("ListAgents = %d, %v", len(list), err)
	}

	gotRun, err := client.GetRun(ctx, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.Phase != RunPhaseSucceeded || !gotRun.TurnStarted || gotRun.Working || gotRun.Reason != "Succeeded" || gotRun.TurnID != "turn-1" || gotRun.Usage == nil || gotRun.Usage.InputTokens != 100 || gotRun.Result == nil || gotRun.Result.PullRequest == nil || gotRun.Result.PullRequest.Number != 7 {
		t.Fatalf("unexpected run: %+v", gotRun)
	}
	if list, err := client.ListRuns(ctx, metav1.ListOptions{}); err != nil || len(list) != 1 {
		t.Fatalf("ListRuns = %d, %v", len(list), err)
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a?x=1", "a\nb"} {
		if _, err := client.GetAgent(ctx, bad); err == nil {
			t.Errorf("GetAgent accepted bad name %q", bad)
		}
		if _, err := client.GetRun(ctx, bad); err == nil {
			t.Errorf("GetRun accepted bad name %q", bad)
		}
		if _, err := client.GetWebhook(ctx, bad); err == nil {
			t.Errorf("GetWebhook accepted bad name %q", bad)
		}
	}

	gotWH, err := client.GetWebhook(ctx, "gh-hook")
	if err != nil {
		t.Fatal(err)
	}
	if !gotWH.Validated || !gotWH.Ready || gotWH.DeliveryRetention == nil || *gotWH.DeliveryRetention != 100 || gotWH.RecordBodies == nil || *gotWH.RecordBodies || len(gotWH.Routes) != 1 || gotWH.LastDelivery == nil || gotWH.LastDelivery.Outcome != "fired" {
		t.Fatalf("unexpected webhook: %+v", gotWH)
	}
	if list, err := client.ListWebhooks(ctx, metav1.ListOptions{}); err != nil || len(list) != 1 {
		t.Fatalf("ListWebhooks = %d, %v", len(list), err)
	}
}

func TestVerbsPlainJSONWireContract(t *testing.T) {
	type reqRecord struct {
		method string
		path   string
		query  string
		auth   string
		body   string
	}
	var got []reqRecord

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = append(got, reqRecord{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			auth:   r.Header.Get("Authorization"),
			body:   string(raw),
		})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/agents.ai.railgrid.ai/v1alpha1/agents/coder/run":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"runId":"run-1","sessionId":"sess-1","phase":"Pending","reused":false}`))
		case "/apis/agents.ai.railgrid.ai/v1alpha1/runs/run-1/cancel":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"runId":"run-1","phase":"Running","cancelRequested":true}`))
		case "/apis/agents.ai.railgrid.ai/v1alpha1/runs/run-1/trace":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"runId":"run-1","sessionID":"sess-1","turnID":"turn-1","turn":{"cluster":"c1","id":"turn-1","sessionID":"sess-1","actor":"alice","status":"completed","revision":2,"usage":{"inputTokens":10,"outputTokens":5,"usdMicros":1},"createdAt":"2026-12-31T20:00:00Z"},"items":[{"cluster":"c1","sessionID":"sess-1","seq":1,"id":"i1","turnID":"turn-1","type":"agent_message","status":"completed","content":"hi","createdAt":"2026-12-31T20:00:00Z","updatedAt":"2026-12-31T20:00:00Z"}],"events":[{"cluster":"c1","sessionID":"sess-1","seq":5,"turnID":"turn-1","type":"turn.completed","createdAt":"2026-12-31T20:00:00Z"}],"next":5}`))
		case "/apis/agents.ai.railgrid.ai/v1alpha1/webhooks/gh-hook/deliveries":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"items":[{"id":"d1","webhookName":"gh-hook","webhookUID":"u1","deliveryID":"gh-1","receivedAt":"2026-12-31T20:00:00Z","outcome":"fired","bodySize":12,"routes":[{"trigger":"t1","outcome":"fired","runName":"run-1"}]}],"retention":200}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	client, err := New(&rest.Config{Host: server.URL, BearerToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	model := "claude-sonnet-4"
	started, err := client.StartRun(ctx, "coder", StartRunRequest{
		Task:           "Refactor parser",
		IdempotencyKey: "k1",
		Model:          &model,
		Wait:           5,
	})
	if err != nil || started.RunID != "run-1" || started.SessionID != "sess-1" || started.Phase != RunPhasePending {
		t.Fatalf("StartRun = %+v, %v", started, err)
	}
	cancelled, err := client.CancelRun(ctx, "run-1")
	if err != nil || !cancelled.CancelRequested || cancelled.RunID != "run-1" {
		t.Fatalf("CancelRun = %+v, %v", cancelled, err)
	}
	trace, err := client.GetTrace(ctx, "run-1", TraceOptions{After: 4, Limit: 25})
	if err != nil || trace.Turn == nil || trace.Turn.ID != "turn-1" || len(trace.Items) != 1 || len(trace.Events) != 1 || trace.Next != 5 {
		t.Fatalf("GetTrace = %+v, %v", trace, err)
	}
	deliveries, err := client.ListWebhookDeliveries(ctx, "gh-hook", DeliveriesOptions{Outcome: "fired", Trigger: "t1", Limit: 10})
	if err != nil || deliveries.Retention != 200 || len(deliveries.Items) != 1 || deliveries.Items[0].Routes[0].RunName != "run-1" {
		t.Fatalf("ListWebhookDeliveries = %+v, %v", deliveries, err)
	}

	if len(got) != 4 {
		t.Fatalf("recorded %d requests, want 4", len(got))
	}
	// Verify plain JSON (no {"input": ...} wrapper).
	var runBody map[string]any
	if err := json.Unmarshal([]byte(got[0].body), &runBody); err != nil {
		t.Fatal(err)
	}
	if _, wrapped := runBody["input"]; wrapped {
		t.Fatalf("StartRun wrapped body in input envelope: %s", got[0].body)
	}
	if runBody["task"] != "Refactor parser" || runBody["idempotencyKey"] != "k1" || runBody["model"] != "claude-sonnet-4" {
		t.Fatalf("unexpected StartRun body: %v", runBody)
	}
	if got[0].method != http.MethodPost || got[1].method != http.MethodPost || got[2].method != http.MethodGet || got[3].method != http.MethodGet {
		t.Fatalf("unexpected methods: %+v", got)
	}
	if got[2].query != "after=4&limit=25" {
		t.Fatalf("trace query = %q, want after=4&limit=25", got[2].query)
	}
	if got[3].query != "limit=10&outcome=fired&trigger=t1" {
		t.Fatalf("deliveries query = %q, want limit=10&outcome=fired&trigger=t1", got[3].query)
	}
	for _, r := range got {
		if r.auth != "Bearer tok" {
			t.Errorf("%s missing bearer auth", r.path)
		}
	}
}

func TestErrorHandlingAndBounds(t *testing.T) {
	t.Run("structured Status error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","reason":"NotFound","message":"run not found","code":404}`))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.CancelRun(context.Background(), "missing")
		var se *StatusError
		if !errors.As(err, &se) || se.Status != http.StatusNotFound || se.Reason != "NotFound" || se.Verb != VerbCancel {
			t.Fatalf("got err = %v", err)
		}
	})

	t.Run("non-Status error body not leaked", func(t *testing.T) {
		const secret = "leak-me-not"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("internal " + secret))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.GetTrace(context.Background(), "run-1", TraceOptions{})
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "HTTP 502") {
			t.Fatalf("unexpected err: %v", err)
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bytes.Repeat([]byte("a"), MaxResponseBytes+10))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.GetTrace(context.Background(), "run-1", TraceOptions{})
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected exceeds error, got %v", err)
		}
	})

	t.Run("nil config rejected", func(t *testing.T) {
		if _, err := New(nil); err == nil {
			t.Fatal("expected error for nil config")
		}
		if _, err := NewWithDynamic(nil, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())); err == nil {
			t.Fatal("expected error for nil config in NewWithDynamic")
		}
		if _, err := NewWithDynamic(&rest.Config{Host: "http://example.invalid"}, nil); err == nil {
			t.Fatal("expected error for nil dynamic client in NewWithDynamic")
		}
		var nilClient *Client
		if _, err := nilClient.GetAgent(context.Background(), "a"); err == nil {
			t.Fatal("expected error for nil client dynamic")
		}
		if _, err := nilClient.CancelRun(context.Background(), "r"); err == nil {
			t.Fatal("expected error for nil client rest config")
		}
	})
}
