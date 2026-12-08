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
	"k8s.io/apimachinery/pkg/runtime"

	guestbookv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart-database/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/quickstart-database/entries"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// tools are the add-on's MCP tools. They act as the add-on, which may read
// every Guestbook of the workspace and every row of it: kcp let the caller
// reach the add-on's MCP endpoint and nothing more, so each tool first asks
// kcp whether the caller may do what it does for them: what the verbs it
// stands for would need.
func tools(db *database.DB) []addon.Tool {
	return []addon.Tool{
		{
			Name:        "list_guestbooks",
			Description: "List the Guestbooks of this workspace: each one's title, whether it is closed, and how many people signed it.",
			Handle: func(ctx context.Context, call addon.Call, _ json.RawMessage) (any, error) {
				return listGuestbooks(ctx, db, call)
			},
		},
		{
			Name:        "sign_guestbook",
			Description: "Sign a Guestbook of this workspace with a message, as the person using the tool.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"guestbook": map[string]any{"type": "string", "description": "The Guestbook's object name."},
					"message":   map[string]any{"type": "string", "description": fmt.Sprintf("The message, 1 to %d characters.", entries.MaxMessage)},
				},
				"required":             []any{"guestbook", "message"},
				"additionalProperties": false,
			},
			Handle: func(ctx context.Context, call addon.Call, arguments json.RawMessage) (any, error) {
				return signGuestbook(ctx, db, call, arguments)
			},
		},
	}
}

// guestbookSummary is one Guestbook as the tools return it.
type guestbookSummary struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Closed  bool   `json:"closed"`
	Entries int64  `json:"entries"`
}

// may asks kcp whether the caller may do verb on guestbooks (or on its
// subresource, a verb of the add-on), and says so in words when they may
// not.
func may(ctx context.Context, call addon.Call, verb, subresource, name string) error {
	allowed, err := call.Allowed(ctx, authorizationv1.ResourceAttributes{
		Group: guestbooks.Group, Version: guestbooks.Version, Resource: guestbooks.Resource,
		Subresource: subresource, Name: name, Verb: verb,
	})
	what := "guestbooks"
	if subresource != "" {
		what += "/" + subresource
	}
	if err != nil {
		return fmt.Errorf("asking whether you may %s %s failed: %w", verb, what, err)
	}
	if !allowed {
		return fmt.Errorf("you may not %s %s in this workspace", verb, what)
	}
	return nil
}

func listGuestbooks(ctx context.Context, db *database.DB, call addon.Call) (any, error) {
	if err := may(ctx, call, "list", "", ""); err != nil {
		return nil, err
	}
	list, err := call.Workspace.Resource(guestbooks).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing the Guestbooks failed: %w", err)
	}
	books := make([]guestbookv1alpha1.Guestbook, len(list.Items))
	uids := make([]string, len(list.Items))
	for i := range list.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &books[i]); err != nil {
			return nil, err
		}
		uids[i] = string(books[i].UID)
	}
	counts, err := entries.Count(ctx, db.Workspace(call.Cluster), uids)
	if err != nil {
		return nil, fmt.Errorf("counting the entries failed: %w", err)
	}
	out := []guestbookSummary{}
	for _, book := range books {
		out = append(out, guestbookSummary{Name: book.Name, Title: book.Spec.Title, Closed: book.Spec.Closed, Entries: counts[string(book.UID)]})
	}
	return map[string]any{"guestbooks": out}, nil
}

func signGuestbook(ctx context.Context, db *database.DB, call addon.Call, arguments json.RawMessage) (any, error) {
	var in struct {
		Guestbook string `json:"guestbook"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(arguments, &in); err != nil {
		return nil, fmt.Errorf("the arguments are not {\"guestbook\": ..., \"message\": ...}: %w", err)
	}
	in.Guestbook = strings.TrimSpace(in.Guestbook)
	if in.Guestbook == "" {
		return nil, fmt.Errorf("guestbook is required")
	}
	if err := entries.CheckMessage(in.Message); err != nil {
		return nil, err
	}
	// What the sign verb needs: the verb, and reading the book.
	if err := may(ctx, call, "create", "sign", in.Guestbook); err != nil {
		return nil, err
	}
	if err := may(ctx, call, "get", "", in.Guestbook); err != nil {
		return nil, err
	}
	object, err := call.Workspace.Resource(guestbooks).Get(ctx, in.Guestbook, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("there is no Guestbook %s", in.Guestbook)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the Guestbook failed: %w", err)
	}
	var book guestbookv1alpha1.Guestbook
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &book); err != nil {
		return nil, err
	}
	if book.DeletionTimestamp != nil || book.Spec.Closed {
		return nil, fmt.Errorf("the Guestbook %s takes no more signatures", in.Guestbook)
	}
	entry, err := entries.Sign(ctx, db.Workspace(call.Cluster), string(book.UID), call.Caller.GetName(), in.Message)
	if err != nil {
		return nil, fmt.Errorf("signing failed: %w", err)
	}
	return entry, nil
}
