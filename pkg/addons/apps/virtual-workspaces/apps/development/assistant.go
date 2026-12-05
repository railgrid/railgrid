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

// What the project assistant (pkg/addons/apps/assistant) asks of the
// development sandbox beyond a sync: the preview as
// authorize-development-preview resolves it, a component's runtime verb (a
// command, its logs), and a restart. Each resolves the target the way the
// verbs do and calls the infrastructure add-on's verbs as this add-on.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// PreviewOf is authorize-development-preview's answer for p. bound is false
// when p has no development environment at all: no Template, or no
// development binding.
func (d *Server) PreviewOf(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (AuthorizePreviewResponse, bool, error) {
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" || developmentInstanceName(p) == "" {
		return AuthorizePreviewResponse{}, false, nil
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return AuthorizePreviewResponse{}, true, err
	}
	preview, err := d.s.developmentPreview(ctx, call.Workspace.Client, target)
	if err != nil {
		return AuthorizePreviewResponse{}, true, err
	}
	return authorizeState(p, target, preview), true, nil
}

// RuntimeCall is one call of an infrastructure verb on a development
// component.
type RuntimeCall struct {
	// Component is the component; empty is the only one, and an error when
	// there are several.
	Component string
	// Verb is the infrastructure verb: exec, log, process.
	Verb   string
	Method string
	Body   []byte
	Header http.Header
	// MaxBytes bounds the answer read; 0 is maxResponseBytes.
	MaxBytes int64
}

// RuntimeAnswer is what the component answered.
type RuntimeAnswer struct {
	Component string
	Status    int
	Body      []byte
	// Truncated is an answer cut at MaxBytes.
	Truncated bool
}

// Runtime calls an infrastructure verb on one of p's development components.
func (d *Server) Runtime(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, rc RuntimeCall) (RuntimeAnswer, error) {
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return RuntimeAnswer{}, err
	}
	if err := validateInstance(ctx, call.Workspace.Client, target); err != nil {
		return RuntimeAnswer{}, runtimeTargetError(err)
	}
	component := strings.TrimSpace(rc.Component)
	names := target.sortedComponents()
	switch {
	case component == "" && len(names) == 1:
		component = names[0]
	case component == "":
		return RuntimeAnswer{}, verbs.BadRequest("name a development component: %s", strings.Join(names, ", "))
	default:
		if _, ok := target.Components[component]; !ok {
			return RuntimeAnswer{}, verbs.BadRequest("unknown development component %s; the components are %s", component, strings.Join(names, ", "))
		}
	}
	req := verbcall.Request{Method: rc.Method, Query: url.Values{"component": {component}}, Header: rc.Header}
	if rc.Body != nil {
		req.Body, req.ContentType = bytes.NewReader(rc.Body), "application/json"
	}
	resp, err := verbcall.Do(ctx, call.Workspace.Config, instancesGVR, target.ResourceName, rc.Verb, req)
	if err != nil {
		return RuntimeAnswer{}, fmt.Errorf("development data plane %s: %w", rc.Verb, err)
	}
	defer func() { _ = resp.Body.Close() }()
	limit := rc.MaxBytes
	if limit <= 0 {
		limit = maxResponseBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	truncated := int64(len(body)) > limit
	if truncated {
		body = body[:limit]
		err = nil
	}
	if err != nil {
		return RuntimeAnswer{}, fmt.Errorf("development data plane %s: %w", rc.Verb, err)
	}
	return RuntimeAnswer{Component: component, Status: resp.StatusCode, Body: body, Truncated: truncated}, nil
}

// Restart restarts p's development components, or the one named, under the
// project's operation lock, as restart-development does, and answers with
// what each answered.
func (d *Server) Restart(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, component string) (map[string]json.RawMessage, error) {
	release, err := d.s.operations.acquire(ctx, scopeOf(call.Cluster, p))
	if err != nil {
		return nil, runtimeTargetError(err)
	}
	defer release()
	if p, err = refreshProject(ctx, call.Workspace.Client, p); err != nil {
		return nil, runtimeTargetError(err)
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		return nil, err
	}
	if err := validateInstance(ctx, call.Workspace.Client, target); err != nil {
		return nil, runtimeTargetError(err)
	}
	components := target.sortedComponents()
	if component = strings.TrimSpace(component); component != "" {
		if _, ok := target.Components[component]; !ok {
			return nil, verbs.BadRequest("unknown development component %s", component)
		}
		components = []string{component}
	}
	rt := sandbox{config: call.Workspace.Config}
	results := map[string]json.RawMessage{}
	for _, name := range components {
		body, status, err := rt.post(ctx, ref{Name: target.ResourceName, Component: name}, verbRestart, []byte(`{}`), 0)
		if err != nil {
			return nil, fmt.Errorf("component %s: %w", name, err)
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("component %s restart returned %d: %s", name, status, strings.TrimSpace(string(body)))
		}
		results[name] = json.RawMessage(body)
	}
	return results, nil
}
