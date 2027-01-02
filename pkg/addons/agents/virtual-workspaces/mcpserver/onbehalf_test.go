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

package mcpserver

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

// An agent acts for a person only in its own live chat turn that a person
// started; never in another agent's turn, an ended one, or a background one.
func TestPersonOfTurn(t *testing.T) {
	ctx := context.Background()
	agentObj := func(name string) (*agentsv1alpha1.Agent, *corev1.ServiceAccount) {
		uid := name + "-uid"
		return &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, UID: k8stypes.UID(uid)}},
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "agent-" + name + "-x", OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: name, UID: k8stypes.UID(uid)}}}}
	}
	assistantAgent, assistantSA := agentObj("assistant")
	otherAgent, otherSA := agentObj("other")
	c := fakes.Client(assistantAgent, assistantSA, otherAgent, otherSA)
	turns := assistantmemory.New()
	newTurn := func(owner, session, actor string, groups []string, trigger string, status assistant.TurnStatus) string {
		scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: owner, OwnerUID: owner + "-uid"}
		if _, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: session, CreatedBy: "alice", Visibility: assistant.VisibilityShared}); err != nil {
			t.Fatal(err)
		}
		turn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session, Status: status, Actor: actor, ActorGroups: groups, Trigger: trigger})
		if err != nil {
			t.Fatal(err)
		}
		return turn.ID
	}
	wantGroups := []string{"system:authenticated", "team:eng"}
	live := newTurn("assistant", "s1", "railgrid:alice@example.com", wantGroups, "chat", assistant.TurnRunning)
	ended := newTurn("assistant", "s2", "railgrid:alice@example.com", nil, "chat", assistant.TurnCompleted)
	scheduled := newTurn("assistant", "s3", "schedule/nightly", nil, "schedule", assistant.TurnRunning)
	others := newTurn("other", "s4", "railgrid:alice@example.com", nil, "chat", assistant.TurnRunning)
	sysActor := newTurn("assistant", "s5", "system", nil, "chat", assistant.TurnRunning)

	o := SelfConfigOptions{Clusters: fakes.Manager{C: c}, Turns: turns}
	sa := &user.DefaultInfo{Name: "system:serviceaccount:default:agent-assistant-x"}

	person, err := o.PersonOfTurn(ctx, fakes.Cluster, sa, live)
	if err != nil || person.GetName() != "railgrid:alice@example.com" || !slices.Equal(person.GetGroups(), wantGroups) {
		t.Fatalf("live chat turn: %v groups=%v err=%v", person, person.GetGroups(), err)
	}
	for name, tc := range map[string]struct {
		caller user.Info
		turn   string
	}{
		"an ended turn":              {sa, ended},
		"a scheduled turn":           {sa, scheduled},
		"another agent's turn":       {sa, others},
		"system actor":               {sa, sysActor},
		"no turn":                    {sa, ""},
		"an unknown turn":            {sa, "nope"},
		"a person, not an agent":     {&user.DefaultInfo{Name: "railgrid:alice@example.com"}, live},
		"an unknown service account": {&user.DefaultInfo{Name: "system:serviceaccount:default:stranger"}, live},
	} {
		if p, err := o.PersonOfTurn(ctx, fakes.Cluster, tc.caller, tc.turn); err == nil {
			t.Errorf("%s: acted for %v", name, p)
		}
	}
}
