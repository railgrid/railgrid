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

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Tool is one tool of the add-on's MCP endpoint: the workspace resource
//
//	POST /clusters/<workspace>/apis/<group>/<version>/mcp
//
// of every workspace that bound the add-on, which the hub folds into that
// workspace's own MCP endpoint as <binding>__<tool>.
//
// A tool acts as the add-on, like a verb: kcp has let the caller use the
// add-on's MCP endpoint in the workspace, and nothing more. Whatever else the
// tool does with the caller's name on it, it asks about first (Call.Allowed),
// because the add-on may do more there than the caller.
type Tool struct {
	// Name is the tool's name: letters, digits, '_', '-' and '.', at most
	// 64, so the hub's prefix fits within MCP's 128.
	Name string
	// Title is an optional human-friendly title for the tool.
	Title string
	// Description tells a model what the tool does and when to use it.
	Description string
	// Annotations optionally declare MCP behavioral hints (ReadOnlyHint,
	// DestructiveHint, IdempotentHint, OpenWorldHint).
	Annotations *mcp.ToolAnnotations
	// InputSchema is the JSON Schema of the tool's arguments, of type
	// "object": anything that marshals to one, such as a map[string]any or a
	// json.RawMessage. Nil takes no arguments. Arguments are not checked
	// against it before Handle runs.
	InputSchema any
	// Handle answers one call with the tool's arguments as sent. A result is
	// returned to the caller as JSON text, a string as itself, or a ToolResult
	// to also attach _meta / mcpsources provenance. An error is returned to the
	// caller too, as a failed tool call with its message, so it should say what
	// went wrong in words a model can act on.
	Handle func(ctx context.Context, call Call, arguments json.RawMessage) (any, error)
}

// ToolResult lets a tool handler return MCP metadata and provenance sources
// (pkg/addons/sdk/mcpsources) alongside its JSON or string result, and
// images for the caller to look at.
type ToolResult struct {
	Value   any
	Sources []mcpsources.Reference
	Meta    map[string]any
	// Images follow the result's text as MCP image content. The hub's
	// assistant shows a model up to four of them, each at most 2 MiB, for
	// the rest of the turn that made the call, and keeps none: say in Value
	// what an image is of, since later that is all that is left of it. A
	// caller that takes no images gets the text alone.
	Images []ToolImage
}

// ToolImage is one image of a ToolResult.
type ToolImage struct {
	// MediaType is image/png, image/jpeg, image/gif or image/webp.
	MediaType string
	Data      []byte
}

var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func (t Tool) validate() error {
	if !toolNamePattern.MatchString(t.Name) {
		return fmt.Errorf("tool %q: a name is 1 to 64 letters, digits, '_', '-' or '.'", t.Name)
	}
	if t.Handle == nil {
		return fmt.Errorf("tool %s has no handler", t.Name)
	}
	if t.InputSchema == nil {
		return nil
	}
	raw, err := json.Marshal(t.InputSchema)
	if err != nil {
		return fmt.Errorf("tool %s: the input schema: %w", t.Name, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil || schema["type"] != "object" {
		return fmt.Errorf("tool %s: the input schema is not a JSON Schema of type \"object\"", t.Name)
	}
	return nil
}

// noArguments is the input schema of a tool that takes none.
var noArguments = map[string]any{"type": "object"}

// ErrNoReviewer is a Call made outside the add-on's server, which has nobody
// to ask kcp with.
var ErrNoReviewer = errors.New("the call has no way to ask kcp about its caller")

// Allowed asks kcp whether this call is authorized for attrs in the call's
// workspace. For non-autonomous turn assertions (Call.Actor != nil &&
// Call.Actor.Mode != turnauth.ModeAutonomous), both Caller and Actor.User must
// be allowed (strict intersection); a nil Actor.User fails closed.
//
// A tool needs it for anything beyond reaching the add-on: what it does
// through Workspace, it does with the add-on's rights.
func (c Call) Allowed(ctx context.Context, attrs authorizationv1.ResourceAttributes) (bool, error) {
	ok, err := c.AllowedCaller(ctx, attrs)
	if err != nil || !ok {
		return ok, err
	}
	if c.Actor != nil && c.Actor.Mode != turnauth.ModeAutonomous {
		return c.AllowedAs(ctx, c.Actor.User, attrs)
	}
	return true, nil
}

// AllowedCaller asks kcp whether Call.Caller alone may perform attrs.
func (c Call) AllowedCaller(ctx context.Context, attrs authorizationv1.ResourceAttributes) (bool, error) {
	return c.AllowedAs(ctx, c.Caller, attrs)
}

// AllowedAs asks kcp whether who may perform attrs in this call's workspace.
func (c Call) AllowedAs(ctx context.Context, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	if c.reviewer == nil {
		return false, ErrNoReviewer
	}
	if who == nil || strings.TrimSpace(who.GetName()) == "" {
		return false, nil
	}
	return c.reviewer.Allowed(ctx, c.Cluster, who, attrs)
}

func kubeVerbForMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead:
		return "get"
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	case http.MethodPatch:
		return "patch"
	case http.MethodDelete:
		return "delete"
	default:
		return ""
	}
}

func authorizeTurnActor(r *http.Request, reviewer *virtualworkspace.Reviewer, req virtualworkspace.Request, actor user.Info) (int, string, string) {
	verb := req.KubeVerb
	if verb == "" {
		verb = kubeVerbForMethod(r.Method)
	}
	if verb == "" {
		return http.StatusForbidden, "Forbidden", "turn actor is not authorized for this request"
	}
	var checks []authorizationv1.ResourceAttributes
	switch {
	case req.Verb != "":
		checks = []authorizationv1.ResourceAttributes{
			{Group: req.Group, Version: req.Version, Resource: req.Resource, Subresource: req.Verb, Name: req.Name, Verb: verb},
			{Group: req.Group, Version: req.Version, Resource: req.Resource, Name: req.Name, Verb: "get"},
		}
	case req.IsResource() && req.Resource == install.MCPResource:
		checks = []authorizationv1.ResourceAttributes{
			{Group: req.Group, Version: req.Version, Resource: req.Resource, Verb: verb},
		}
	default:
		checks = []authorizationv1.ResourceAttributes{
			{Group: req.Group, Version: req.Version, Resource: req.Resource, Name: req.Name, Verb: verb},
		}
	}
	for _, attrs := range checks {
		allowed, err := reviewer.Allowed(r.Context(), req.Cluster, actor, attrs)
		if err != nil {
			return http.StatusInternalServerError, "InternalError", "failed to authorize turn actor"
		}
		if !allowed {
			return http.StatusForbidden, "Forbidden", "turn actor is not authorized for this request"
		}
	}
	return 0, "", ""
}

type callKey struct{}

// kinds is what the add-on's CustomResourceDefinitions define in its group:
// the kinds its read tools are generated for (readtools).
func (a Addon) kinds() ([]readtools.Kind, error) {
	return readtools.KindsFromCRDs(a.CRDs, a.Group, a.Version)
}

// servesMCP reports whether the add-on has an MCP endpoint: tools of its
// own, bundled skills, or kinds to generate read tools for, which every add-on
// with a kind has.
func (a Addon) servesMCP() (bool, error) {
	if len(a.Tools) > 0 || a.Skills != nil {
		return true, nil
	}
	kinds, err := a.kinds()
	return len(kinds) > 0, err
}

// mcpHandler serves the add-on's MCP endpoint. Every request gets a server of
// its own, holding no session, whose tools close over the request's Call:
// the caller, their workspace, and the add-on's client there.
func (a Addon) mcpHandler(kinds []readtools.Kind) http.Handler {
	var cachedSkills []skillResourceEntry
	if a.Skills != nil {
		cachedSkills, _ = collectSkillResources(a.Name, a.Skills)
	}
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		call, ok := r.Context().Value(callKey{}).(Call)
		if !ok {
			return nil
		}
		return a.toolServerWithSkills(call, kinds, cachedSkills)
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// The guard against DNS rebinding is for servers on a developer's
		// loopback. This one answers only what kcp forwards, with the client
		// certificate kcp presents.
		DisableLocalhostProtection: true,
	})
}

// toolServerWithSkills is the add-on's MCP server for one call: the read tools
// of its kinds first, then its own (one of the same name taking the generated
// one's place), and its bundled skills. The read tools read as the add-on, so
// each one asks kcp whether the caller may (Call.Allowed) before it does.
func (a Addon) toolServerWithSkills(call Call, kinds []readtools.Kind, cachedSkills []skillResourceEntry) *mcp.Server {
	instructions := a.MCPInstructions
	if instructions == "" {
		instructions = a.Spec.Description
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: a.Name, Version: a.Version}, &mcp.ServerOptions{
		Instructions: instructions,
	})
	readtools.Register(srv, kinds, func(context.Context) (readtools.Reader, error) {
		return readtools.Reader{Client: call.Workspace, Allowed: call.Allowed}, nil
	})
	for _, tool := range a.Tools {
		schema := tool.InputSchema
		if schema == nil {
			schema = noArguments
		}
		srv.AddTool(&mcp.Tool{
			Name:        tool.Name,
			Title:       tool.Title,
			Description: tool.Description,
			Annotations: tool.Annotations,
			InputSchema: schema,
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return toolResult(tool.Handle(ctx, call, req.Params.Arguments))
		})
	}
	registerSkillEntries(srv, cachedSkills)
	return srv
}

// toolResult is what a tool's handler returned, as MCP returns it.
func toolResult(result any, err error) (*mcp.CallToolResult, error) {
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
	}
	var meta map[string]any
	var images []mcp.Content
	if r, ok := result.(*ToolResult); ok && r != nil {
		result = *r
	}
	if r, ok := result.(ToolResult); ok {
		result = r.Value
		meta = mcpsources.Attach(r.Meta, r.Sources...)
		for _, image := range r.Images {
			images = append(images, &mcp.ImageContent{MIMEType: image.MediaType, Data: image.Data})
		}
	}
	text, ok := result.(string)
	if !ok {
		raw, err := json.Marshal(result)
		if err != nil {
			return nil, fmt.Errorf("the tool's result is not JSON: %w", err)
		}
		text = string(raw)
	}
	return &mcp.CallToolResult{Meta: meta, Content: append([]mcp.Content{&mcp.TextContent{Text: text}}, images...)}, nil
}
