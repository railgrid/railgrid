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
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"k8s.io/klog/v2"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistanttitle "github.com/railgrid/railgrid/pkg/addons/ai/assistant/title"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// onTurnEnd reconciles session project affinity and tracked pull requests, and
// serves as a fallback to title any interactive session still untitled when a
// turn ends. Model-backed runtimes already schedule background model titling
// when a turn begins in prepare() so titles appear while the turn is running
// (even if that turn later fails); harness-backed runtimes fall back to the
// opening line there. Any turn still untitled by onTurnEnd uses the model only
// when completed, falling back to the opening line if failed or interrupted.
func (a *Adapter) onTurnEnd(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	a.syncTurnEndSessionSettings(ctx, session, turn)
	a.scheduleTitle(session, turn, turn.Status == assistant.TurnCompleted)
}

func (a *Adapter) syncTurnEndSessionSettings(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	if a.store == nil || a.engine == nil {
		return
	}
	if IsHiddenChildSession(session.Settings) {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(session.Scope.Cluster, session.ID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, session.Scope, system("system"), session.ID)
	if err != nil || current.ItemSeq <= 0 {
		return
	}
	if IsHiddenChildSession(current.Settings) {
		return
	}
	items, err := a.turnItems(syncCtx, session.Scope.Cluster, session.ID, turn.ID, current.ItemSeq)
	if err != nil || len(items) == 0 {
		return
	}

	nextRaw := current.Settings
	changed := false
	if !Background(turn.Trigger) && !HasEdgeWorkspace(current) {
		signals := extractProjectSignals(items)
		if len(signals) > 0 {
			if merged, ok := mergeSessionProjectSettings(nextRaw, signals); ok {
				nextRaw = merged
				changed = true
			}
		}
	}
	if merged, ok := mergeSessionPullRequestsSettings(nextRaw, items); ok {
		nextRaw = merged
		changed = true
	}
	if !changed {
		return
	}
	if _, err := a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		klog.FromContext(syncCtx).V(4).Info("Failed to sync turn-end session settings", "cluster", current.Scope.Cluster, "sessionID", current.ID, "err", err)
	}
}

func (a *Adapter) turnItems(ctx context.Context, cluster, sessionID, turnID string, itemSeq int64) ([]assistant.Item, error) {
	const pageLimit = 200
	before := itemSeq + 1
	var reversedPages [][]assistant.Item
	seenTurn := false
	for {
		items, err := a.store.ListItems(ctx, cluster, sessionID, assistantstore.ListOptions{
			Before: before,
			Limit:  pageLimit,
		})
		if err != nil || len(items) == 0 {
			return flattenReversedItemPages(reversedPages), err
		}
		var pageItems []assistant.Item
		for _, item := range items {
			if item.TurnID != turnID {
				continue
			}
			seenTurn = true
			pageItems = append(pageItems, item)
		}
		if len(pageItems) > 0 {
			reversedPages = append(reversedPages, pageItems)
		}
		firstSeq := items[0].Seq
		oldestTurn := items[0].TurnID
		if len(items) < pageLimit || firstSeq <= 1 || firstSeq >= before || (seenTurn && oldestTurn != "" && oldestTurn != turnID) {
			break
		}
		before = firstSeq
	}
	return flattenReversedItemPages(reversedPages), nil
}

func flattenReversedItemPages(pages [][]assistant.Item) []assistant.Item {
	if len(pages) == 0 {
		return nil
	}
	total := 0
	for _, p := range pages {
		total += len(p)
	}
	out := make([]assistant.Item, 0, total)
	for i := len(pages) - 1; i >= 0; i-- {
		out = append(out, pages[i]...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Seq < out[j].Seq
	})
	return out
}

// scheduleTitle starts at most one background title job for an untitled
// interactive session.
func (a *Adapter) scheduleTitle(session assistant.Session, turn assistant.Turn, allowModel bool) {
	if Background(turn.Trigger) || turn.Trigger == agentsv1alpha1.RunTriggerAddonEvent || strings.TrimSpace(session.Title) != "" {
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
	unlock := a.lockSessionProject(current.Scope.Cluster, current.ID)
	defer unlock()
	current, err = a.engine.Session(ctx, current.Scope, system("system"), current.ID)
	if err != nil || strings.TrimSpace(current.Title) != "" {
		return
	}
	expected := current.Title
	update := assistantstore.SessionUpdate{Title: &generated, ExpectedTitle: &expected}
	if patch, err := json.Marshal(map[string]string{"autoTitle": generated}); err == nil {
		update.SettingsPatch = patch
	}
	_, _ = a.engine.EditSession(ctx, current.Scope, system("system"), current.ID, update)
}

const maxHarnessTitleRunes = 120

type harnessTitleJob struct {
	scope     assistant.Scope
	sessionID string
	title     string
}

func cleanHarnessTitle(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case unicode.IsControl(r):
			b.WriteByte(' ')
		case unicode.IsGraphic(r) || unicode.IsSpace(r):
			b.WriteRune(r)
		}
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	if clean == "" {
		return ""
	}
	if runes := []rune(clean); len(runes) > maxHarnessTitleRunes {
		clean = strings.TrimSpace(string(runes[:maxHarnessTitleRunes-1])) + "…"
	}
	return clean
}

func sessionAutoTitle(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var parsed struct {
		AutoTitle string `json:"autoTitle"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.AutoTitle)
}

// scheduleHarnessTitle coalesces rapid ACP session_info_update titles per
// session and applies them asynchronously under a.titleCtx/a.titleWG so the
// runner event stream never blocks on database writes.
func (a *Adapter) scheduleHarnessTitle(scope assistant.Scope, sessionID, rawTitle string) {
	if a == nil || a.engine == nil || sessionID == "" {
		return
	}
	title := cleanHarnessTitle(rawTitle)
	if title == "" {
		return
	}
	key := scope.Cluster + "/" + sessionID
	a.titleMu.Lock()
	if a.titleClosed {
		a.titleMu.Unlock()
		return
	}
	a.harnessTitlePending[key] = harnessTitleJob{scope: scope, sessionID: sessionID, title: title}
	if a.harnessTitleActive[key] {
		a.titleMu.Unlock()
		return
	}
	a.harnessTitleActive[key] = true
	a.titleWG.Add(1)
	a.titleMu.Unlock()

	go func() {
		defer a.titleWG.Done()
		for {
			a.titleMu.Lock()
			if a.titleClosed {
				delete(a.harnessTitlePending, key)
				delete(a.harnessTitleActive, key)
				a.titleMu.Unlock()
				return
			}
			job, ok := a.harnessTitlePending[key]
			if !ok {
				delete(a.harnessTitleActive, key)
				a.titleMu.Unlock()
				return
			}
			delete(a.harnessTitlePending, key)
			a.titleMu.Unlock()

			a.applyHarnessSessionTitle(a.titleCtx, job.scope, job.sessionID, job.title)
		}
	}()
}

func (a *Adapter) applyHarnessSessionTitle(ctx context.Context, scope assistant.Scope, sessionID, title string) {
	if a == nil || a.engine == nil || sessionID == "" || title == "" || ctx.Err() != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(scope.Cluster, sessionID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, scope, system("system"), sessionID)
	if err != nil {
		return
	}
	curTitle := strings.TrimSpace(current.Title)
	if curTitle == title {
		return
	}
	autoTitle := sessionAutoTitle(current.Settings)
	eligible := curTitle == "" || (autoTitle != "" && curTitle == autoTitle)
	if !eligible {
		return
	}
	expected := current.Title
	update := assistantstore.SessionUpdate{Title: &title, ExpectedTitle: &expected}
	if patch, err := json.Marshal(map[string]string{"autoTitle": title}); err == nil {
		update.SettingsPatch = patch
	}
	_, _ = a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, update)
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
