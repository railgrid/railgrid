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

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

// The tools act as the add-on, which may read and write every Greeting of
// the workspace. kcp let the caller reach the add-on's MCP endpoint and
// nothing more, so each tool first asks kcp whether the caller may do what it
// is about to do for them.
var tools = []addon.Tool{
	{
		Name:        "list_greetings",
		Description: "List the Greetings of this workspace: who each greets, and the message the add-on wrote for it once it has.",
		Handle:      listGreetings,
	},
	{
		Name: "create_greeting",
		Description: "Create a Greeting, which has the add-on greet somebody: it writes the message shortly after. " +
			"The Greeting's name is its object name; the name greeted can be anything.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":    map[string]any{"type": "string", "description": "The Greeting's object name: lowercase letters, digits and '-'."},
				"greetee": map[string]any{"type": "string", "description": "Who is greeted, e.g. World."},
			},
			"required":             []any{"name", "greetee"},
			"additionalProperties": false,
		},
		Handle: createGreeting,
	},
}

// greetingSummary is one Greeting as the tools return it.
type greetingSummary struct {
	Name    string `json:"name"`
	Greetee string `json:"greetee"`
	Message string `json:"message,omitempty"`
}

func summarize(object *unstructured.Unstructured) (greetingSummary, error) {
	var greeting quickstartv1alpha1.Greeting
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &greeting); err != nil {
		return greetingSummary{}, err
	}
	return greetingSummary{Name: greeting.Name, Greetee: greeting.Spec.Name, Message: greeting.Status.Message}, nil
}

// may asks kcp whether the caller may do verb on greetings, and says so in
// words when they may not.
func may(ctx context.Context, call addon.Call, verb string) error {
	allowed, err := call.Allowed(ctx, authorizationv1.ResourceAttributes{
		Group: greetings.Group, Version: greetings.Version, Resource: greetings.Resource, Verb: verb,
	})
	if err != nil {
		return fmt.Errorf("asking whether you may %s greetings failed: %w", verb, err)
	}
	if !allowed {
		return fmt.Errorf("you may not %s greetings in this workspace", verb)
	}
	return nil
}

func listGreetings(ctx context.Context, call addon.Call, _ json.RawMessage) (any, error) {
	if err := may(ctx, call, "list"); err != nil {
		return nil, err
	}
	list, err := call.Workspace.Resource(greetings).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing the Greetings failed: %w", err)
	}
	out := []greetingSummary{}
	for i := range list.Items {
		summary, err := summarize(&list.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, summary)
	}
	return map[string]any{"greetings": out}, nil
}

func createGreeting(ctx context.Context, call addon.Call, arguments json.RawMessage) (any, error) {
	var in struct {
		Name    string `json:"name"`
		Greetee string `json:"greetee"`
	}
	if err := json.Unmarshal(arguments, &in); err != nil {
		return nil, fmt.Errorf("the arguments are not {\"name\": ..., \"greetee\": ...}: %w", err)
	}
	in.Name, in.Greetee = strings.TrimSpace(in.Name), strings.TrimSpace(in.Greetee)
	if in.Name == "" || in.Greetee == "" {
		return nil, fmt.Errorf("both name and greetee are required")
	}
	if err := may(ctx, call, "create"); err != nil {
		return nil, err
	}
	greeting := &quickstartv1alpha1.Greeting{
		TypeMeta:   metav1.TypeMeta{APIVersion: quickstartv1alpha1.SchemeGroupVersion.String(), Kind: "Greeting"},
		ObjectMeta: metav1.ObjectMeta{Name: in.Name},
		Spec:       quickstartv1alpha1.GreetingSpec{Name: in.Greetee},
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(greeting)
	if err != nil {
		return nil, err
	}
	created, err := call.Workspace.Resource(greetings).Create(ctx, &unstructured.Unstructured{Object: object}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("there is a Greeting named %s already", in.Name)
	}
	if apierrors.IsInvalid(err) {
		return nil, fmt.Errorf("the Greeting is not valid: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("creating the Greeting failed: %w", err)
	}
	return summarize(created)
}
