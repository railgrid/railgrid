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

package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

func TestRunScheduleRejectsAddonVerbAndAllowsAgentRef(t *testing.T) {
	verbSched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "crm-sync", UID: "verb-sched-uid"},
		Spec: agentsv1alpha1.ScheduleSpec{
			Type:     agentsv1alpha1.ScheduleTypeCron,
			Schedule: "0 * * * *",
			// Even if task is somehow populated, addonVerb schedules must not create Runs.
			Task: "ignored",
			AddonVerb: &agentsv1alpha1.ScheduleAddonVerbTarget{
				Group:    "crm.acme.io",
				Resource: "syncjobs",
				Name:     "nightly",
				Verb:     "sync",
			},
		},
	}
	emptyTargetSched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "no-target", UID: "empty-sched-uid"},
		Spec: agentsv1alpha1.ScheduleSpec{
			Type:     agentsv1alpha1.ScheduleTypeCron,
			Schedule: "0 * * * *",
			Task:     "do something",
		},
	}
	agentSched := &agentsv1alpha1.Schedule{
		ObjectMeta: metav1.ObjectMeta{Name: "daily-summary", UID: "agent-sched-uid"},
		Spec: agentsv1alpha1.ScheduleSpec{
			AgentRef: "helper",
			Type:     agentsv1alpha1.ScheduleTypeCron,
			Schedule: "0 8 * * *",
			Task:     "summarize updates",
		},
	}
	f := newFixture(agent(), verbSched, emptyTargetSched, agentSched)

	w := f.call(t, http.MethodPost, "schedules", "crm-sync", "run", "", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("addonVerb schedules/run status = %d %s, want 400", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "spec.addonVerb") {
		t.Errorf("addonVerb schedules/run body = %s, want mention of spec.addonVerb", w.Body.String())
	}

	w = f.call(t, http.MethodPost, "schedules", "no-target", "run", "", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("no-target schedules/run status = %d %s, want 400", w.Code, w.Body.String())
	}

	var runs agentsv1alpha1.RunList
	if err := f.client.List(context.Background(), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 0 {
		t.Fatalf("rejected schedules/run created %d Runs, want 0", len(runs.Items))
	}

	w = f.call(t, http.MethodPost, "schedules", "daily-summary", "run", "", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("agentRef schedules/run status = %d %s, want 202", w.Code, w.Body.String())
	}
	var res fired
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.RunID == "" {
		t.Fatalf("agentRef schedules/run response = %s, want runId", w.Body.String())
	}
}
