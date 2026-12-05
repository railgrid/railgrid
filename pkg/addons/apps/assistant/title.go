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
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/adk"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

const (
	titleTimeout        = 12 * time.Second
	titleMinWords       = 3
	titleMaxWords       = 7
	titleMaxBytes       = 96
	titlePromptMaxBytes = 4096
)

const titleSystemPrompt = `Create a terse title for this conversation.
Return only the title, with 3 to 7 words. Do not use quotes, markdown, a prefix,
instructions, or a sentence. Summarize the user's request, not your response.`

// TitleModel builds the chat model a session's title is asked of
// (Options.TitleModel); adk.NewChatModel is the default.
type TitleModel func(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error)

// firstMessage is the session's first message from a person.
func (a *Assistant) firstMessage(ctx context.Context, session assistant.Session) string {
	items, err := a.opts.Store.ListItems(ctx, session.Scope.Cluster, session.ID, assistantstore.ListOptions{Limit: 10})
	if err != nil {
		return ""
	}
	for _, it := range items {
		if it.Type == assistant.ItemUserMessage {
			return strings.TrimSpace(it.Content)
		}
	}
	return ""
}

// titleSession titles a session that has no title after its first turn:
// the model's, else its first message's first line. One that was titled in
// the meantime keeps its title.
func (a *Assistant) titleSession(ctx context.Context, session assistant.Session) assistant.Session {
	message := a.firstMessage(ctx, session)
	if message == "" {
		return session
	}
	title := a.modelTitle(ctx, session, message)
	if title == "" {
		title = firstLineTitle(message)
	}
	current, err := a.opts.Store.GetSession(ctx, session.Scope, assistant.Viewer{System: true}, session.ID)
	if err != nil || strings.TrimSpace(current.Title) != "" {
		if err == nil {
			return current
		}
		return session
	}
	updated, err := a.opts.Store.UpdateSession(ctx, session.Scope, session.ID, assistantstore.SessionUpdate{Title: &title})
	if err != nil {
		return session
	}
	return updated
}

// modelTitle asks the session's model for a title of message, as the
// Project, within titleTimeout; "" when it cannot or did not answer one.
func (a *Assistant) modelTitle(ctx context.Context, session assistant.Session, message string) string {
	if a.opts.Identities == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, titleTimeout)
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
	newModel := a.opts.TitleModel
	if newModel == nil {
		newModel = adk.NewChatModel
	}
	title, err := askTitle(ctx, newModel, settings, message)
	if err != nil {
		return ""
	}
	return title
}

func askTitle(ctx context.Context, newModel TitleModel, settings resolve.Settings, message string) (string, error) {
	prompt := truncateTitlePrompt(message)
	if prompt == "" {
		return "", errors.New("nothing to title")
	}
	model, err := newModel(ctx, settings)
	if err != nil {
		return "", err
	}
	// No token cap: the wires disagree on how to spell one, and the reply is
	// bounded by the prompt and cut to seven words.
	reply, err := model.Generate(ctx, []*schema.Message{schema.SystemMessage(titleSystemPrompt), schema.UserMessage(prompt)})
	if err != nil {
		return "", err
	}
	if reply == nil {
		return "", errors.New("the model answered no title")
	}
	if title := sanitizeTitle(reply.Content); title != "" {
		return title, nil
	}
	return "", errors.New("the model's answer is not a title")
}

func truncateTitlePrompt(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if len(prompt) <= titlePromptMaxBytes {
		return prompt
	}
	cut := prompt[:titlePromptMaxBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return strings.TrimSpace(cut)
}

// sanitizeTitle accepts only a compact, printable title of 3 to 7 words
// (v1's sanitizeAssistantThreadTitle); anything else is "".
func sanitizeTitle(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)
	if len(raw) >= len("title:") && strings.EqualFold(raw[:len("title:")], "title:") {
		raw = strings.TrimSpace(raw[len("title:"):])
	}
	raw = strings.Trim(raw, "`\"'“”‘’")
	var normalized strings.Builder
	for _, r := range raw {
		switch {
		case unicode.IsControl(r):
			normalized.WriteByte(' ')
		case unicode.IsGraphic(r) || unicode.IsSpace(r):
			normalized.WriteRune(r)
		}
	}
	words := strings.Fields(normalized.String())
	if len(words) < titleMinWords {
		return ""
	}
	if len(words) > titleMaxWords {
		words = words[:titleMaxWords]
	}
	for len(words) >= titleMinWords {
		title := strings.Trim(strings.TrimSpace(strings.Join(words, " ")), "`\"'“”‘’.,:;!?-–—")
		if title != "" && len(title) <= titleMaxBytes && utf8.ValidString(title) {
			return title
		}
		words = words[:len(words)-1]
	}
	return ""
}

// firstLineTitle is a message's first line, at most 80 characters.
func firstLineTitle(message string) string {
	title := strings.TrimSpace(message)
	if i := strings.IndexByte(title, '\n'); i >= 0 {
		title = strings.TrimSpace(title[:i])
	}
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80]) + "…"
	}
	return title
}
