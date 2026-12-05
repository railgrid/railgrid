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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// GroupName is the API group of the agents add-on.
	GroupName = "agents.ai.railgrid.ai"
	// Version is the served and stored version.
	Version = "v1alpha1"
	// APIExportName is the APIExport the add-on publishes this group in.
	APIExportName = "agents.providers.railgrid.ai"

	// Owner is the add-on's name. The ServiceAccounts of its Agents carry
	// railgrid.ai/owner: agents, which is what the export's claim on
	// serviceaccounts selects.
	Owner = "agents"
	// OwnerLabel marks what an add-on owns, or reads, in a workspace.
	OwnerLabel = "railgrid.ai/owner"
	// SecretOwner is the OwnerLabel value of the Secrets the add-on reads: a
	// Channel's credential, like a ModelProvider's key, is an assistant's
	// credential. An APIExport claims secrets once, with one selector, and the
	// ai add-on's resolver needs the same label on the keys of the Models an
	// Agent runs on.
	SecretOwner = "ai"
	// SecretNamespace is where every Secret a kind of this group names lives,
	// in the workspace of the object naming it.
	SecretNamespace = "default"
)

var (
	SchemeGroupVersion = schema.GroupVersion{Group: GroupName, Version: Version}
	SchemeBuilder      = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

// The stored kinds, as resources.
var (
	AgentsGVR    = SchemeGroupVersion.WithResource("agents")
	RunsGVR      = SchemeGroupVersion.WithResource("runs")
	SchedulesGVR = SchemeGroupVersion.WithResource("schedules")
	WebhooksGVR  = SchemeGroupVersion.WithResource("webhooks")
	TriggersGVR  = SchemeGroupVersion.WithResource("triggers")
	ChannelsGVR  = SchemeGroupVersion.WithResource("channels")
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion,
		&Agent{},
		&AgentList{},
		&Run{},
		&RunList{},
		&Schedule{},
		&ScheduleList{},
		&Webhook{},
		&WebhookList{},
		&Trigger{},
		&TriggerList{},
		&Channel{},
		&ChannelList{},
		&EndpointSlice{},
		&EndpointSliceList{},
	)
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}
