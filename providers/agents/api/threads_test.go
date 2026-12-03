// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	agentsv1alpha1 "github.com/railgrid/provider-agents/apis/v1alpha1"
	"github.com/railgrid/provider-agents/store"
	"github.com/railgrid/provider-agents/tools"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeHandoffCR struct {
	tools.CRAccess
	agents map[string]*agentsv1alpha1.Agent
}

func (f fakeHandoffCR) GetAgent(_ context.Context, name string) (*agentsv1alpha1.Agent, error) {
	a, ok := f.agents[name]
	if !ok {
		return nil, context.DeadlineExceeded
	}
	return a, nil
}

func TestHandoffToolValidatesTargetAgent(t *testing.T) {
	tool := handoffTool(tools.Deps{
		AskInChat: true,
		CR: fakeHandoffCR{
			agents: map[string]*agentsv1alpha1.Agent{
				"pr-reviewer": {
					ObjectMeta: metav1.ObjectMeta{Name: "pr-reviewer"},
					Spec:       agentsv1alpha1.AgentSpec{DisplayName: "PR Reviewer", Description: "Reviews pull requests"},
				},
			},
		},
	})

	out, err := tool.Exec(context.Background(), `{"agent":"pr-reviewer","message":"Check PR #212"}`)
	if err != nil {
		t.Fatalf("handoff failed: %v", err)
	}
	var got handoffResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal handoff result: %v", err)
	}
	if got.Type != "railgrid_handoff" || got.Agent != "pr-reviewer" || got.Message != "Check PR #212" {
		t.Fatalf("unexpected handoff result: %+v", got)
	}

	if _, err := tool.Exec(context.Background(), `{"agent":"missing-agent","message":"hi"}`); err == nil {
		t.Fatal("expected error for missing agent")
	}
}

func TestHandoffToolTruncatesByRune(t *testing.T) {
	tool := handoffTool(tools.Deps{
		AskInChat: true,
		CR: fakeHandoffCR{
			agents: map[string]*agentsv1alpha1.Agent{
				"pr-reviewer": {ObjectMeta: metav1.ObjectMeta{Name: "pr-reviewer"}},
			},
		},
	})
	long := strings.Repeat("é", 550)
	args, err := json.Marshal(map[string]string{"agent": "pr-reviewer", "message": long})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	out, err := tool.Exec(context.Background(), string(args))
	if err != nil {
		t.Fatalf("handoff failed: %v", err)
	}
	var got handoffResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal handoff result: %v", err)
	}
	if !utf8.ValidString(got.Message) {
		t.Fatalf("truncated message is invalid UTF-8: %q", got.Message)
	}
	if n := utf8.RuneCountInString(got.Message); n != 500 {
		t.Fatalf("expected 500 runes, got %d", n)
	}
}

func TestSessionUnreadState(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-recentUnreadWindow)

	recentReply := []store.Message{{Role: "assistant", Content: "Latest reply", CreatedAt: now.Add(-1 * time.Hour)}}
	if unread, preview := sessionUnreadState(time.Time{}, recentReply, cutoff); !unread || preview != "Latest reply" {
		t.Fatalf("expected recent missing-read reply to be unread, got unread=%v preview=%q", unread, preview)
	}

	staleReply := []store.Message{{Role: "assistant", Content: "Old reply", CreatedAt: cutoff.Add(-1 * time.Minute)}}
	if unread, preview := sessionUnreadState(time.Time{}, staleReply, cutoff); unread || preview != "" {
		t.Fatalf("expected old missing-read reply to stay read, got unread=%v preview=%q", unread, preview)
	}

	if unread, _ := sessionUnreadState(now.Add(-2*time.Hour), recentReply, cutoff); !unread {
		t.Fatal("expected reply after readAt to be unread")
	}
	if unread, _ := sessionUnreadState(now, recentReply, cutoff); unread {
		t.Fatal("expected reply before readAt to be read")
	}
}
