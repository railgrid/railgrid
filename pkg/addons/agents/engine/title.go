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

package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistanttitle "github.com/railgrid/railgrid/pkg/addons/ai/assistant/title"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// onTurnEnd reconciles session project affinity and serves as a fallback to
// title any interactive session still untitled when a turn ends. Model-backed
// runtimes already schedule background model titling when a turn begins in
// prepare() so titles appear while the turn is running (even if that turn
// later fails); harness-backed runtimes fall back to the opening line there.
// Any turn still untitled by onTurnEnd uses the model only when completed,
// falling back to the opening line if failed or interrupted.
func (a *Adapter) onTurnEnd(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	a.syncSessionProjects(ctx, session, turn)
	a.syncSessionPullRequests(ctx, session, turn)
	a.scheduleTitle(session, turn, turn.Status == assistant.TurnCompleted)
}

// scheduleTitle starts at most one background title job for an untitled
// interactive session.
func (a *Adapter) scheduleTitle(session assistant.Session, turn assistant.Turn, allowModel bool) {
	if Background(turn.Trigger) || strings.TrimSpace(session.Title) != "" {
		return
	}
	key := session.Scope.Cluster + "/" + session.ID
	a.titleMu.Lock()
	if a.titleClosed {
		a.titleMu.Unlock()
		return
	}
	if _, active := a.titleInFlight[key]; active {
		a.titleMu.Unlock()
		return
	}
	a.titleInFlight[key] = struct{}{}
	a.titleWG.Add(1)
	a.titleMu.Unlock()

	go func() {
		defer func() {
			a.titleMu.Lock()
			delete(a.titleInFlight, key)
			a.titleMu.Unlock()
			a.titleWG.Done()
		}()
		a.titleSession(a.titleCtx, session, allowModel)
	}()
}

func (a *Adapter) titleSession(ctx context.Context, session assistant.Session, allowModel bool) {
	current, err := a.engine.Session(ctx, session.Scope, system("system"), session.ID)
	if err != nil || strings.TrimSpace(current.Title) != "" {
		return
	}
	message := assistanttitle.FirstUserMessage(ctx, a.store, current.Scope.Cluster, current.ID)
	if message == "" {
		return
	}
	var generated string
	if allowModel {
		generated = a.modelTitle(ctx, current, message)
	}
	if generated == "" {
		generated = assistanttitle.FirstLine(message)
	}
	if generated == "" || ctx.Err() != nil {
		return
	}
	// Never overwrite a title a person set while the turn or model call ran.
	current, err = a.engine.Session(ctx, current.Scope, system("system"), current.ID)
	if err != nil || strings.TrimSpace(current.Title) != "" {
		return
	}
	_, _ = a.engine.EditSession(ctx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{Title: &generated})
}

func (a *Adapter) modelTitle(ctx context.Context, session assistant.Session, message string) string {
	if a.hooks == nil || a.hooks.Identities == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, assistanttitle.Timeout)
	defer cancel()
	c, err := a.hooks.workspace(ctx, session.Scope.Cluster)
	if err != nil {
		return ""
	}
	agent, err := a.hooks.agent(ctx, c, session.Scope)
	if err != nil || agent.Spec.HarnessBacked() {
		return ""
	}
	candidates := titleModelCandidates(agent.Spec.Runtime.Model, session.Model, agent.Spec.Models(), agent.Spec.ModelFor(false))
	ws := tools.Workspace{Cluster: session.Scope.Cluster, Owner: agent, Reader: c, Authorizer: a.hooks.Identities}
	for _, modelName := range candidates {
		if ctx.Err() != nil {
			return ""
		}
		settings, err := ws.Model(ctx, modelName)
		if err != nil {
			continue
		}
		generated, err := assistanttitle.Ask(ctx, a.titleModel, settings, message)
		if err == nil {
			return generated
		}
		if errors.Is(err, assistanttitle.ErrInvalidTitle) || ctx.Err() != nil {
			return ""
		}
	}
	return ""
}

func titleModelCandidates(modelRuntime *agentsv1alpha1.AgentModelRuntime, sessionModel string, allowed []string, primaryModel string) []string {
	var candidates []string
	appendUnique := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || slices.Contains(candidates, name) {
			return
		}
		candidates = append(candidates, name)
	}
	if modelRuntime != nil && modelRuntime.Background != nil {
		appendUnique(modelRuntime.Background.Name)
	}
	if override := strings.TrimSpace(sessionModel); override != "" && slices.Contains(allowed, override) {
		appendUnique(override)
	}
	appendUnique(primaryModel)
	return candidates
}
