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

// Package mcpserver is the agents add-on's MCP endpoint: the workspace's mcp
// resource, which the hub folds into each workspace's MCP endpoint. Its tools
// act as the caller, with their bearer: they list the workspace's agents and
// runs, and start a run through the `run` verb, which kcp authorizes like any
// other call. Chatting with an agent is the assistant engine's, not a tool's.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers acts as the caller on kcp.
type Callers interface {
	// Config is a rest.Config for the workspace cluster with the caller's
	// bearer.
	Config(cluster string, caller user.Info) (*rest.Config, error)
}

// CallersFor acts as the caller on the kcp base addresses: none of base's
// credentials travel, only its address and trust.
func CallersFor(base *rest.Config) (Callers, error) {
	return callers{base: base}, nil
}

type callers struct {
	base *rest.Config
}

func (c callers) Config(cluster string, caller user.Info) (*rest.Config, error) {
	return virtualworkspace.CallerConfig(c.base, cluster, caller)
}

// NewHandler is the streamable-HTTP MCP handler of the mcp resource. Each
// request gets a server of its own, so each caller's identity stays its own.
// kinds are the add-on's kinds, each of which gets a list and a get tool
// (readtools) beside the tools below, read as the caller.
func NewHandler(callers Callers, kinds []readtools.Kind) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv := mcp.NewServer(&mcp.Implementation{Name: "railgrid-agents", Title: "railgrid agents add-on", Version: "0.1.0"}, &mcp.ServerOptions{
			Instructions: "The agents of your railgrid workspace: list_agents shows them and whether each can run; " +
				"run_agent starts an unattended run with a task; list_runs and get_run show how runs went.",
		})
		registerReads(srv, callers, kinds, r)
		register(srv, callers, r)
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true})
}

// registerReads adds the read tools of the add-on's kinds, reading as the
// caller: kcp decides what they see.
func registerReads(srv *mcp.Server, callers Callers, kinds []readtools.Kind, r *http.Request) {
	var cluster string
	if req, ok := virtualworkspace.RequestFrom(r.Context()); ok {
		cluster = req.Cluster
	}
	caller, _ := virtualworkspace.CallerFrom(r.Context())
	readtools.Register(srv, kinds, func(context.Context) (readtools.Reader, error) {
		if callers == nil {
			return readtools.Reader{}, errors.New("the add-on cannot act as the caller")
		}
		config, err := callers.Config(cluster, caller)
		if err != nil {
			return readtools.Reader{}, err
		}
		c, err := dynamic.NewForConfig(config)
		return readtools.Reader{Client: c}, err
	})
}

type agentSummary struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Description string `json:"description,omitempty"`
	Runtime     string `json:"runtime"`
	Ready       bool   `json:"ready"`
	Message     string `json:"message,omitempty"`
}

type listAgentsOutput struct {
	Agents []agentSummary `json:"agents"`
}

type runSummary struct {
	Name       string `json:"name"`
	Agent      string `json:"agent"`
	Trigger    string `json:"trigger"`
	Phase      string `json:"phase"`
	Message    string `json:"message,omitempty"`
	Input      string `json:"input,omitempty"`
	Output     string `json:"output,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

type listRunsInput struct {
	Agent string `json:"agent,omitempty" jsonschema:"only the runs of this agent"`
}

type listRunsOutput struct {
	Runs []runSummary `json:"runs"`
}

type getRunInput struct {
	Name string `json:"name" jsonschema:"the run's name, from run_agent or list_runs"`
}

type runAgentInput struct {
	Agent string `json:"agent" jsonschema:"the agent's name, from list_agents"`
	Task  string `json:"task" jsonschema:"what the agent should do"`
}

type runAgentOutput struct {
	Run   string `json:"run"`
	Phase string `json:"phase"`
}

func register(srv *mcp.Server, callers Callers, r *http.Request) {
	var cluster string
	if req, ok := virtualworkspace.RequestFrom(r.Context()); ok {
		cluster = req.Cluster
	}
	caller, _ := virtualworkspace.CallerFrom(r.Context())
	config := func() (*rest.Config, error) {
		if callers == nil {
			return nil, errors.New("the add-on cannot act as the caller")
		}
		return callers.Config(cluster, caller)
	}
	yes := true
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes}

	mcp.AddTool(srv, &mcp.Tool{
		Name: "list_agents", Title: "List agents", Annotations: readOnly,
		Description: "List the agents of your workspace: what each is for, what it runs on, and whether it can run.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listAgentsOutput, error) {
		items, err := list(ctx, config, agentsv1alpha1.AgentsGVR, "")
		if err != nil {
			return nil, listAgentsOutput{}, err
		}
		out := listAgentsOutput{Agents: []agentSummary{}}
		for _, u := range items {
			var a agentsv1alpha1.Agent
			if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &a) != nil {
				continue
			}
			summary := agentSummary{Name: a.Name, DisplayName: a.Spec.DisplayName, Description: a.Spec.Description, Runtime: a.Spec.Runtime.Type}
			if ready := apimeta.FindStatusCondition(a.Status.Conditions, agentsv1alpha1.ConditionReady); ready != nil {
				summary.Ready = ready.Status == metav1.ConditionTrue
				if !summary.Ready {
					summary.Message = ready.Message
				}
			}
			out.Agents = append(out.Agents, summary)
		}
		return &mcp.CallToolResult{Meta: sources(agentsv1alpha1.AgentsGVR, items)}, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "list_runs", Title: "List runs", Annotations: readOnly,
		Description: "List the runs of your workspace's agents, or of one agent: what started each, its phase and its answer.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listRunsInput) (*mcp.CallToolResult, listRunsOutput, error) {
		selector := ""
		if in.Agent != "" {
			selector = agentsv1alpha1.RunAgentLabel + "=" + in.Agent
		}
		items, err := list(ctx, config, agentsv1alpha1.RunsGVR, selector)
		if err != nil {
			return nil, listRunsOutput{}, err
		}
		out := listRunsOutput{Runs: []runSummary{}}
		for _, u := range items {
			out.Runs = append(out.Runs, summarizeRun(u))
		}
		return &mcp.CallToolResult{Meta: sources(agentsv1alpha1.RunsGVR, items)}, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "get_run", Title: "Read a run", Annotations: readOnly,
		Description: "Read one run: its phase, what it was asked and the opening of its answer.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getRunInput) (*mcp.CallToolResult, runSummary, error) {
		cfg, err := config()
		if err != nil {
			return nil, runSummary{}, err
		}
		dyn, err := dynamic.NewForConfig(cfg)
		if err != nil {
			return nil, runSummary{}, err
		}
		u, err := dyn.Resource(agentsv1alpha1.RunsGVR).Get(ctx, in.Name, metav1.GetOptions{})
		if err != nil {
			return nil, runSummary{}, fmt.Errorf("reading run %q: %w", in.Name, err)
		}
		return &mcp.CallToolResult{Meta: sources(agentsv1alpha1.RunsGVR, []unstructured.Unstructured{*u})}, summarizeRun(*u), nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "run_agent", Title: "Run an agent",
		Description: "Start an unattended run of an agent with a task. It answers with the run's name at once; read how it went with get_run.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in runAgentInput) (*mcp.CallToolResult, runAgentOutput, error) {
		cfg, err := config()
		if err != nil {
			return nil, runAgentOutput{}, err
		}
		var out struct {
			RunID string `json:"runId"`
			Phase string `json:"phase"`
		}
		if err := callVerb(ctx, cfg, agentsv1alpha1.AgentsGVR, in.Agent, "run", map[string]string{"task": in.Task}, &out); err != nil {
			return nil, runAgentOutput{}, err
		}
		var meta map[string]any
		if out.RunID != "" {
			if dyn, err := dynamic.NewForConfig(cfg); err == nil {
				if u, err := dyn.Resource(agentsv1alpha1.RunsGVR).Get(ctx, out.RunID, metav1.GetOptions{}); err == nil && u != nil {
					meta = sources(agentsv1alpha1.RunsGVR, []unstructured.Unstructured{*u})
				}
			}
		}
		return &mcp.CallToolResult{Meta: meta}, runAgentOutput{Run: out.RunID, Phase: out.Phase}, nil
	})
}

func summarizeRun(u unstructured.Unstructured) runSummary {
	var run agentsv1alpha1.Run
	if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &run) != nil {
		return runSummary{Name: u.GetName()}
	}
	s := runSummary{Name: run.Name, Agent: run.Spec.AgentRef, Trigger: run.Spec.Trigger, Phase: run.Status.Phase,
		Message: run.Status.Message, Input: run.Spec.InputPreview, Output: run.Status.Output}
	if t := run.Status.StartedAt; t != nil {
		s.StartedAt = t.UTC().Format("2006-01-02T15:04:05Z")
	}
	if t := run.Status.FinishedAt; t != nil {
		s.FinishedAt = t.UTC().Format("2006-01-02T15:04:05Z")
	}
	return s
}

// callVerb POSTs a verb as the caller, through kcp.
func callVerb(ctx context.Context, cfg *rest.Config, gvr schema.GroupVersionResource, name, verb string, in, out any) error {
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	target := fmt.Sprintf("%s/apis/%s/%s/%s/%s/%s", cfg.Host, gvr.Group, gvr.Version, gvr.Resource, url.PathEscape(name), verb)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &status)
		return fmt.Errorf("%s/%s on %q: HTTP %d %s", gvr.Resource, verb, name, resp.StatusCode, status.Message)
	}
	return json.Unmarshal(raw, out)
}

func list(ctx context.Context, config func() (*rest.Config, error), gvr schema.GroupVersionResource, selector string) ([]unstructured.Unstructured, error) {
	cfg, err := config()
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	l, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", gvr.Resource, err)
	}
	return l.Items, nil
}

// sources is the result _meta naming each object a tool read as the caller,
// so an assistant can cite it (sdk/mcpsources).
func sources(gvr schema.GroupVersionResource, items []unstructured.Unstructured) map[string]any {
	refs := make([]mcpsources.Reference, 0, len(items))
	for _, u := range items {
		refs = append(refs, mcpsources.Get(mcpsources.Object{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Name: u.GetName(), UID: string(u.GetUID())}))
	}
	return mcpsources.Attach(nil, refs...)
}
