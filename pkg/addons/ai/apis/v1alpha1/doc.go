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
// +groupName=ai.railgrid.ai

// Package v1alpha1 is the API of the ai add-on: the models a workspace can
// use and what an assistant may be given, shared by every add-on that runs
// one (agents, apps).
//
//	ModelProvider    where models are served, and the Secret holding the key
//	Model            one model of a provider: what an agent or an app selects
//	Skill            reusable instructions, a SKILL.md and its files
//	SharedSkill      a skill of the platform, read-only in every workspace
//	SkillSettings    which skills the workspace turned on or off
//	ToolConnection   an external tool source an assistant may be granted
//
// Every kind but SharedSkill is the workspace's own: tenants create them
// through the binding and the add-on's reconcilers say, in status, whether
// each one works. SharedSkills live in the add-on's own workspace and reach
// the others through kcp's cache.
package v1alpha1
