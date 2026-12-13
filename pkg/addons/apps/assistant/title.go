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

// A session's title, as App Studio wrote it: once its first turn ended, the
// session's model is asked, in one small bounded call, for a terse title of
// the person's first message. A reply that is not a title is discarded; a
// session the model could not title takes its first message's first line,
// as v2 titled every session before. A title someone set is never replaced.

import (
	"context"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistanttitle "github.com/railgrid/railgrid/pkg/addons/ai/assistant/title"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// TitleModel builds the chat model a session's title is asked of
// (Options.TitleModel); adk.NewChatModel is the default.
type TitleModel = assistanttitle.ModelFunc

// titleSession titles a session that has no title after its first turn:
// the model's, else its first message's first line. One that was titled in
// the meantime keeps its title.
func (a *Assistant) titleSession(ctx context.Context, session assistant.Session) assistant.Session {
	current, err := a.opts.Store.GetSession(ctx, session.Scope, assistant.Viewer{System: true}, session.ID)
	if err != nil {
		return session
	}
	if strings.TrimSpace(current.Title) != "" {
		return current
	}
	message := assistanttitle.FirstUserMessage(ctx, a.opts.Store, current.Scope.Cluster, current.ID)
	if message == "" {
		return current
	}
	title := a.modelTitle(ctx, current, message)
	if title == "" {
		title = assistanttitle.FirstLine(message)
	}
	current, err = a.opts.Store.GetSession(ctx, current.Scope, assistant.Viewer{System: true}, current.ID)
	if err != nil || strings.TrimSpace(current.Title) != "" {
		if err == nil {
			return current
		}
		return session
	}
	updated, err := a.opts.Store.UpdateSession(ctx, current.Scope, current.ID, assistantstore.SessionUpdate{Title: &title})
	if err != nil {
		return current
	}
	return updated
}

// modelTitle asks the session's model for a title of message, as the
// Project, within assistanttitle.Timeout; "" when it cannot or did not answer one.
func (a *Assistant) modelTitle(ctx context.Context, session assistant.Session, message string) string {
	if a.opts.Identities == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, assistanttitle.Timeout)
	defer cancel()
	ws, p, err := a.project(ctx, session.Scope)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(session.Model)
	if name == "" {
		studio := &appsv1alpha1.Studio{}
		if err := ws.Client.Get(ctx, client.ObjectKey{Name: appsv1alpha1.StudioName}, studio); err == nil {
			name = strings.TrimSpace(studio.Spec.DefaultModel)
		}
	}
	if name == "" {
		return ""
	}
	reader, err := a.reader(ctx, session.Scope.Cluster)
	if err != nil {
		return ""
	}
	// The Project's ServiceAccount must be granted use of the Model, as for
	// a turn.
	settings, err := tools.Workspace{Cluster: session.Scope.Cluster, Owner: p, Reader: reader, Authorizer: a.opts.Identities}.Model(ctx, name)
	if err != nil {
		return ""
	}
	title, err := assistanttitle.Ask(ctx, a.opts.TitleModel, settings, message)
	if err != nil {
		return ""
	}
	return title
}

func sanitizeTitle(raw string) string {
	return assistanttitle.Sanitize(raw)
}
