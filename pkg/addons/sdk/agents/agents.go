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

// Package agents is what an add-on built on the SDK needs to use the agents
// add-on: its API names, GVRs, run phase helpers, granular addon.Use helpers,
// and a typed Client for reading Agents, Runs, and Webhooks and calling
// agents' plain-JSON verbs. It imports nothing from pkg/addons/agents.
//
// Because addon.Addon rejects duplicate Use entries for the same API group,
// callers that need multiple capabilities from agents should combine their
// Resources into a single addon.Use targeting Group.
package agents

import (
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

const (
	// Addon is the agents add-on's name.
	Addon = "agents"
	// Group and Version are its API coordinates.
	Group   = "agents.ai.railgrid.ai"
	Version = "v1alpha1"
)

// Verb names matching pkg/addons/agents/assets/kcp/apiexport.yaml.
const (
	VerbRun        = "run"
	VerbCancel     = "cancel"
	VerbTrace      = "trace"
	VerbDeliveries = "deliveries"
)

// Run phase constants matching agents.ai.railgrid.ai/v1alpha1 RunStatus.Phase.
const (
	RunPhasePending         = "Pending"
	RunPhaseRunning         = "Running"
	RunPhasePendingApproval = "PendingApproval"
	RunPhaseSucceeded       = "Succeeded"
	RunPhaseFailed          = "Failed"
	RunPhaseAborted         = "Aborted"
)

// IsTerminalRunPhase reports whether a Run in phase will not progress further.
func IsTerminalRunPhase(phase string) bool {
	return phase == RunPhaseSucceeded || phase == RunPhaseFailed || phase == RunPhaseAborted
}

// The agents add-on's kinds.
var (
	Agents   = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "agents"}
	Runs     = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "runs"}
	Webhooks = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "webhooks"}
)

// UseAgentsRead claims read access to Agents, Runs, and Webhooks.
func UseAgentsRead() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Agents.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Runs.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Webhooks.Resource, Verbs: []string{"get", "list", "watch"}},
		},
	}
}

// UseAgentsRun claims starting Runs via agents/run, reading/watching Runs, and
// cancelling them via runs/cancel.
func UseAgentsRun() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Agents.Resource, Verbs: []string{"get"}},
			{Resource: Runs.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Agents.Resource + "/" + VerbRun, Verbs: []string{"create"}},
			{Resource: Runs.Resource + "/" + VerbCancel, Verbs: []string{"create"}},
		},
	}
}

// UseRunTraces claims reading Runs and fetching their traces via runs/trace.
func UseRunTraces() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Runs.Resource, Verbs: []string{"get"}},
			{Resource: Runs.Resource + "/" + VerbTrace, Verbs: []string{"get"}},
		},
	}
}

// UseWebhookDeliveries claims reading Webhooks and listing their deliveries
// via webhooks/deliveries.
func UseWebhookDeliveries() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Webhooks.Resource, Verbs: []string{"get"}},
			{Resource: Webhooks.Resource + "/" + VerbDeliveries, Verbs: []string{"get"}},
		},
	}
}
