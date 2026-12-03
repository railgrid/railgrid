// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package api

import (
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/railgrid/provider-agents/store"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type threadAgentRef struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
}

type threadQuickAction struct {
	ID    string            `json:"id"`
	Label string            `json:"label"`
	Tone  string            `json:"tone"`
	Body  map[string]string `json:"body"`
}

type threadDecision struct {
	Summary string              `json:"summary"`
	Quick   []threadQuickAction `json:"quick,omitempty"`
}

type threadEntry struct {
	Version        int             `json:"version"`
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	Title          string          `json:"title"`
	Agent          threadAgentRef  `json:"agent"`
	Origin         string          `json:"origin"`
	LastActivityAt string          `json:"lastActivityAt"`
	OpenSubPath    string          `json:"openSubPath"`
	Decision       *threadDecision `json:"decision,omitempty"`
	Unread         bool            `json:"unread,omitempty"`
	Preview        string          `json:"preview,omitempty"`
}

const recentUnreadWindow = 14 * 24 * time.Hour

// sessionUnreadState computes per-caller unread state and latest assistant preview.
// When no read row exists (lastRead is zero), only assistant replies within the
// recent window count as unread so historical chats do not flood the inbox on rollout.
func sessionUnreadState(lastRead time.Time, msgs []store.Message, cutoff time.Time) (bool, string) {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
			if lastRead.IsZero() {
				if m.CreatedAt.After(cutoff) {
					return true, truncatePlain(m.Content, 160)
				}
				return false, ""
			}
			if m.CreatedAt.After(lastRead) {
				return true, truncatePlain(m.Content, 160)
			}
			return false, ""
		}
	}
	return false, ""
}

func truncatePlain(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func hasGrantScope(payload map[string]any) bool {
	if len(payload) == 0 {
		return false
	}
	for _, key := range []string{"grant", "exactCall", "accessGrant", "approvalTarget"} {
		if _, ok := payload[key]; ok {
			return true
		}
	}
	return false
}

// listAgentThreads implements the read-only `threads` verb on an Agent,
// returning pending decisions ("needs you") and recent conversations with
// per-caller unread state.
func (s *Server) listAgentThreads(w http.ResponseWriter, r *http.Request) {
	c, id, ok := s.requireClient(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	agentObj, err := c.Agents().Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		writeResourceError(w, err)
		return
	}
	agentRef := threadAgentRef{
		Name:        name,
		DisplayName: strings.TrimSpace(agentObj.Spec.DisplayName),
	}

	wsScope := store.Scope{OrgUUID: id.orgUUID, WorkspaceUUID: id.workspaceUUID}
	agentScope := id.scope(name)
	items, err := s.store.ListInbox(r.Context(), wsScope, store.InboxStatePending)
	if err != nil {
		writeStatus(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	items, err = s.repairMissingParkedInboxItems(r.Context(), agentScope, store.InboxStatePending, items, c)
	if err != nil {
		writeStatus(w, http.StatusServiceUnavailable, "InboxRepairUnavailable", "a parked run's inbox item could not be restored; retry the threads request")
		return
	}

	entries := make([]threadEntry, 0, 24)
	for _, item := range items {
		if item.AgentName != name {
			continue
		}
		openSubPath := "agents/" + url.PathEscape(name) + "/chat"
		if item.RunID != "" {
			if runRec, runErr := s.store.GetRun(r.Context(), agentScope, item.RunID); runErr == nil && runRec.SessionID != "" {
				openSubPath = "agents/" + url.PathEscape(name) + "/chat/" + url.PathEscape(runRec.SessionID)
			} else {
				openSubPath = "activity/" + url.PathEscape(item.RunID) + "/question"
			}
		}
		summary := truncatePlain(item.Prompt, 160)
		if summary == "" {
			summary = "Waiting for your input"
		}
		origin := "pending approval"
		if item.Kind == store.InboxKindQuestion {
			origin = "waiting on your answer"
		}
		var quick []threadQuickAction
		if item.Kind == store.InboxKindApproval && !hasGrantScope(item.Payload) {
			quick = []threadQuickAction{
				{ID: "approve", Label: "Approve", Tone: "primary", Body: map[string]string{"decision": "approve"}},
				{ID: "deny", Label: "Deny", Tone: "danger", Body: map[string]string{"decision": "deny"}},
			}
		}
		entries = append(entries, threadEntry{
			Version:        1,
			ID:             item.ID,
			Kind:           "decision",
			Title:          summary,
			Agent:          agentRef,
			Origin:         origin,
			LastActivityAt: item.CreatedAt.UTC().Format(time.RFC3339),
			OpenSubPath:    openSubPath,
			Decision: &threadDecision{
				Summary: summary,
				Quick:   quick,
			},
		})
	}

	sessions, err := s.store.ListSessions(r.Context(), agentScope, 20)
	if err != nil {
		writeStatus(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	readMap, err := s.store.ListSessionReadAt(r.Context(), agentScope, id.user)
	if err != nil {
		readMap = map[string]time.Time{}
	}

	unreadCutoff := time.Now().Add(-recentUnreadWindow)
	for _, sess := range sessions {
		if sess.ID == "" || sess.MessageCount == 0 {
			continue
		}
		origin := "chat"
		if strings.HasPrefix(sess.ID, "schedule:") {
			origin = "schedule"
		} else if strings.HasPrefix(sess.ID, "trigger:") {
			origin = "trigger"
		}
		title := truncatePlain(sess.Title, 160)
		if title == "" {
			title = truncatePlain(sess.Preview, 160)
		}
		if title == "" {
			title = "Conversation"
		}
		lastRead := readMap[sess.ID]
		unread := false
		preview := ""
		if !lastRead.IsZero() || sess.LastActivity.IsZero() || sess.LastActivity.After(unreadCutoff) {
			if msgs, err := s.store.LoadRecentMessages(r.Context(), agentScope, sess.ID, 5); err == nil {
				unread, preview = sessionUnreadState(lastRead, msgs, unreadCutoff)
			}
		}
		entries = append(entries, threadEntry{
			Version:        1,
			ID:             "session:" + sess.ID,
			Kind:           "conversation",
			Title:          title,
			Agent:          agentRef,
			Origin:         origin,
			LastActivityAt: sess.LastActivity.UTC().Format(time.RFC3339),
			OpenSubPath:    "agents/" + url.PathEscape(name) + "/chat/" + url.PathEscape(sess.ID),
			Unread:         unread,
			Preview:        preview,
		})
	}

	writeJSON(w, http.StatusOK, struct {
		Items []threadEntry `json:"items"`
	}{Items: entries})
}
