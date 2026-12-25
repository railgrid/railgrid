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

// Package mcpserver is the ai add-on's MCP endpoint: the workspace's mcp
// resource, which the hub folds into each workspace's MCP endpoint. Its tools
// read the workspace's models, skills and tool connections, as the caller,
// with their bearer. Setting a provider's key up is the portal's, not a
// tool's: a key does not belong in an assistant's context.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var (
	modelsGVR          = aiv1alpha1.SchemeGroupVersion.WithResource("models")
	skillsGVR          = aiv1alpha1.SchemeGroupVersion.WithResource("skills")
	toolConnectionsGVR = aiv1alpha1.SchemeGroupVersion.WithResource("toolconnections")
)

// Callers hands out clients acting as the caller in one workspace.
type Callers interface {
	For(cluster string, caller user.Info) (dynamic.Interface, error)
}

// CallersFor acts as the caller on kcp: base is the add-on's own kubeconfig,
// whose address and trust say where kcp is and how to verify it. None of its
// credentials travel: each client carries the caller's bearer and nothing
// else.
func CallersFor(base *rest.Config) (Callers, error) {
	return callers{base: base}, nil
}

type callers struct {
	base *rest.Config
}

func (c callers) For(cluster string, caller user.Info) (dynamic.Interface, error) {
	config, err := virtualworkspace.CallerConfig(c.base, cluster, caller)
	if err != nil {
		return nil, err
	}
	return dynamic.NewForConfig(config)
}

// NewHandler is the streamable-HTTP MCP handler of the mcp resource. Each
// request gets a server of its own, so each caller's identity stays its own.
// kinds are the add-on's kinds, each of which gets a list and a get tool
// (readtools) beside the tools below, read as the caller.
func NewHandler(callers Callers, kinds []readtools.Kind) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv := mcp.NewServer(&mcp.Implementation{Name: "railgrid-ai", Title: "railgrid ai add-on", Version: "0.1.0"}, &mcp.ServerOptions{
			Instructions: "The models, skills and tool connections of your railgrid workspace. " +
				"list_models shows which models can be used and which is the default; " +
				"list_skills and get_skill read the skills of the platform and of the workspace, reusable instructions; " +
				"validate_skill, create_skill and update_skill validate, create and partially update workspace skills (platform SharedSkills and add-on skills are read-only); " +
				"list_tool_connections shows the external tool sources an assistant may be granted. " +
				"Model providers and their keys are set up in the portal.",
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
		c, err := callers.For(cluster, caller)
		return readtools.Reader{Client: c}, err
	})
}

type modelSummary struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Default     bool   `json:"default"`
	Ready       bool   `json:"ready"`
	Message     string `json:"message,omitempty"`
}

type listModelsOutput struct {
	Models []modelSummary `json:"models"`
}

type skillSummary struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"`
	Tags        []string `json:"tags,omitempty"`
	Enabled     bool     `json:"enabled"`
	Resources   []string `json:"resources,omitempty"`
}

type listSkillsOutput struct {
	Skills   []skillSummary `json:"skills"`
	Warnings []string       `json:"warnings,omitempty"`
}

type getSkillInput struct {
	Name string `json:"name" jsonschema:"the skill's id or name, from list_skills"`
}

type getSkillOutput struct {
	skillSummary
	// ResourceVersion is the workspace Skill object's Kubernetes
	// resourceVersion, for optimistic concurrency with update_skill.
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// Content is the skill's instructions, the body of its SKILL.md.
	Content string `json:"content"`
	// Files are the files the instructions refer to.
	Files []aiv1alpha1.SkillResource `json:"files,omitempty"`
}

type toolConnectionSummary struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	DisplayName string `json:"displayName,omitempty"`
	URL         string `json:"url,omitempty"`
	Ready       bool   `json:"ready"`
}

type listToolConnectionsOutput struct {
	ToolConnections []toolConnectionSummary `json:"toolConnections"`
}

func register(srv *mcp.Server, callers Callers, r *http.Request) {
	var cluster string
	if req, ok := virtualworkspace.RequestFrom(r.Context()); ok {
		cluster = req.Cluster
	}
	caller, _ := virtualworkspace.CallerFrom(r.Context())
	client := func() (dynamic.Interface, error) {
		if callers == nil {
			return nil, errors.New("the add-on cannot act as the caller")
		}
		return callers.For(cluster, caller)
	}
	yes := true
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes}

	mcp.AddTool(srv, &mcp.Tool{
		Name: "list_models", Title: "List models", Annotations: readOnly,
		Description: "List the models of your workspace: the provider and model id each one calls, whether it is ready, and which is the workspace's default.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listModelsOutput, error) {
		items, err := list(ctx, client, modelsGVR)
		if err != nil {
			return nil, listModelsOutput{}, err
		}
		out := listModelsOutput{Models: []modelSummary{}}
		for _, u := range items {
			var m aiv1alpha1.Model
			if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &m) != nil {
				continue
			}
			summary := modelSummary{Name: m.Name, DisplayName: m.Spec.DisplayName, Provider: m.Spec.ProviderRef.Name, Model: m.Spec.Model}
			for _, c := range m.Status.Conditions {
				switch c.Type {
				case aiv1alpha1.ConditionReady:
					summary.Ready = c.Status == metav1.ConditionTrue
					if !summary.Ready {
						summary.Message = c.Message
					}
				case aiv1alpha1.ConditionDefault:
					summary.Default = c.Status == metav1.ConditionTrue
				}
			}
			out.Models = append(out.Models, summary)
		}
		return &mcp.CallToolResult{Meta: sources(modelsGVR, items)}, out, nil
	})

	// The workspace's catalog, as the caller reads it: the platform's skills
	// and the workspace's own, on or off as its SkillSettings say. The skills
	// bound add-ons bundle are not this add-on's to read; the workspace's MCP
	// endpoint has them.
	catalog := func(ctx context.Context) (aiskills.Snapshot, error) {
		dyn, err := client()
		if err != nil {
			return aiskills.Snapshot{}, err
		}
		return aiskills.Resolve(ctx, aiskills.ResolveOptions{Reader: aiskills.DynamicReader(dyn)})
	}
	summaryOf := func(entry aiskills.Entry) skillSummary {
		return skillSummary{
			ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Source: entry.Source(),
			Tags: entry.Tags, Enabled: entry.Enabled, Resources: entry.ResourcePaths(),
		}
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name: "list_skills", Title: "List skills", Annotations: readOnly,
		Description: "List the skills of your workspace: the platform's and the workspace's own reusable instructions, each a SKILL.md and its files, with its tags and whether the workspace has it on. Read one with get_skill.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listSkillsOutput, error) {
		snapshot, err := catalog(ctx)
		if err != nil {
			return nil, listSkillsOutput{}, err
		}
		out := listSkillsOutput{Skills: []skillSummary{}}
		for _, entry := range snapshot.Entries {
			out.Skills = append(out.Skills, summaryOf(entry))
		}
		for _, warning := range snapshot.Warnings {
			out.Warnings = append(out.Warnings, string(warning.Scope)+": "+warning.Message)
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "get_skill", Title: "Read a skill", Annotations: readOnly,
		Description: "Read one skill of your workspace, by its id or name: its instructions and the files they refer to. A skill the workspace has turned off is not read.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getSkillInput) (*mcp.CallToolResult, getSkillOutput, error) {
		snapshot, err := catalog(ctx)
		if err != nil {
			return nil, getSkillOutput{}, err
		}
		entry, err := snapshot.Get(in.Name)
		if err != nil {
			return nil, getSkillOutput{}, fmt.Errorf("reading skill %q: %w", in.Name, err)
		}
		if !entry.Enabled {
			// Turned off in the workspace's SkillSettings: listed, so a
			// caller can see that it is off, and not read.
			return nil, getSkillOutput{}, fmt.Errorf("skill %q is turned off in this workspace", in.Name)
		}
		out := getSkillOutput{skillSummary: summaryOf(entry), Content: entry.Content}
		if entry.Scope == aiskills.ScopeWorkspace && entry.PackagePath != "" {
			if dyn, err := client(); err == nil {
				if obj, err := dyn.Resource(skillsGVR).Get(ctx, entry.PackagePath, metav1.GetOptions{}); err == nil {
					out.ResourceVersion = obj.GetResourceVersion()
				}
			}
		}
		for _, resource := range entry.Resources {
			read, err := snapshot.ReadResource(ctx, entry.QualifiedName, resource.Path, aiskills.ResourceReadOptions{})
			if err != nil {
				continue
			}
			out.Files = append(out.Files, aiv1alpha1.SkillResource{Name: resource.Path, Content: string(read.Content)})
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "list_tool_connections", Title: "List tool connections", Annotations: readOnly,
		Description: "List the tool connections of your workspace: MCP servers, HTTP APIs, GitHub and web search an assistant may be granted, and whether each is usable.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listToolConnectionsOutput, error) {
		items, err := list(ctx, client, toolConnectionsGVR)
		if err != nil {
			return nil, listToolConnectionsOutput{}, err
		}
		out := listToolConnectionsOutput{ToolConnections: []toolConnectionSummary{}}
		for _, u := range items {
			var tc aiv1alpha1.ToolConnection
			if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &tc) != nil {
				continue
			}
			summary := toolConnectionSummary{Name: tc.Name, Type: string(tc.Spec.Type), DisplayName: tc.Spec.DisplayName, URL: tc.Spec.URL}
			for _, c := range tc.Status.Conditions {
				if c.Type == aiv1alpha1.ConditionReady {
					summary.Ready = c.Status == metav1.ConditionTrue
				}
			}
			out.ToolConnections = append(out.ToolConnections, summary)
		}
		return &mcp.CallToolResult{Meta: sources(toolConnectionsGVR, items)}, out, nil
	})

	registerSkillWriteTools(srv, client)
}

func list(ctx context.Context, client func() (dynamic.Interface, error), gvr schema.GroupVersionResource) ([]unstructured.Unstructured, error) {
	dyn, err := client()
	if err != nil {
		return nil, err
	}
	l, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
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
