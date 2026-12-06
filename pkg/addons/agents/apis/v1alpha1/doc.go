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

// +k8s:deepcopy-gen=package,register
// +groupName=agents.ai.railgrid.ai

// Package v1alpha1 is the API of the agents add-on: long-running assistants
// of a workspace, and what starts them when nobody is chatting.
//
//	Agent      an assistant: its prompt, the Model it runs on, the skills and
//	           tool connections it may use and the channels it talks on. Each
//	           one has a ServiceAccount of its own.
//	Run        one unattended turn of an Agent: what started it and how it
//	           went, projected from the turn the assistant engine ran
//	Schedule   runs an Agent on a clock (cron, a one-shot wakeup, a heartbeat)
//	Webhook    an inbound URL and the record of what arrived at it
//	Trigger    runs an Agent on what arrives at a Webhook, through a filter
//	Channel    a chat an Agent talks on: telegram, slack, discord or email
//
// The models, skills and tool connections an Agent names are the ai add-on's
// (ai.railgrid.ai), and a harness agent's machine is an edges LinuxServer or
// MacOSServer.
package v1alpha1
