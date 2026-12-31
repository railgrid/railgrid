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

// Package infrastructure is what an add-on built on the SDK needs to use the
// infrastructure add-on: its API constants and GVRs, least-privilege Use
// helpers, typed wire structs for templates, instances, sync, exec, and
// workspace operations, and a typed Client over the workspace's virtual
// workspace connection. It imports nothing of the infrastructure add-on itself.
package infrastructure

import (
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

const (
	// Addon is the infrastructure add-on's name.
	Addon = "infrastructure"
	// Group and Version are its API.
	Group   = "infrastructure.railgrid.ai"
	Version = "v1alpha1"

	// TemplateUniversalCodingSandbox names the platform-owned private coding
	// sandbox template.
	TemplateUniversalCodingSandbox = "universal-coding-sandbox"

	// MinLifecycleSeconds, MaxLifecycleSeconds, and
	// UniversalSandboxMaxLifecycleSeconds mirror the server CRD and
	// universal-coding-sandbox InstanceSpec.Lifecycle bounds.
	MinLifecycleSeconds                 int64 = 300
	MaxLifecycleSeconds                 int64 = 604800
	UniversalSandboxMaxLifecycleSeconds int64 = 43200

	// ComponentWorkspace is the default component name exposed by the
	// universal-coding-sandbox template.
	ComponentWorkspace = "workspace"

	// Data-plane verb names on instances.
	VerbSync          = "sync"
	VerbExec          = "exec"
	VerbWorkspace     = "workspace"
	VerbRuntimeStatus = "runtime-status"
	VerbProcess       = "process"
	VerbLog           = "log"
	VerbRestart       = "restart"
)

// The infrastructure add-on's kinds.
var (
	Templates = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "templates"}
	Instances = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "instances"}
)

// UseTemplatesRead claims read-only access to the infrastructure Template catalog.
func UseTemplatesRead() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Templates.Resource, Verbs: []string{"get", "list", "watch"}},
		},
	}
}

// UseInstancesExec claims least-privilege access to manage Instances and execute
// commands (exec, runtime-status, process) without workspace mutation, sync,
// log, or restart permissions.
func UseInstancesExec() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Templates.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Instances.Resource, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			{Resource: Instances.Resource + "/" + VerbExec, Verbs: []string{"create"}},
			{Resource: Instances.Resource + "/" + VerbRuntimeStatus, Verbs: []string{"get"}},
			{Resource: Instances.Resource + "/" + VerbProcess, Verbs: []string{"get"}},
		},
	}
}

// UseSandboxInstances claims full coding sandbox access: Template reads,
// Instance CRUD, and the sync, exec, workspace, runtime-status, process, log,
// and restart verbs.
func UseSandboxInstances() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Templates.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Instances.Resource, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			{Resource: Instances.Resource + "/" + VerbSync, Verbs: []string{"create"}},
			{Resource: Instances.Resource + "/" + VerbExec, Verbs: []string{"create"}},
			{Resource: Instances.Resource + "/" + VerbWorkspace, Verbs: []string{"get", "create"}},
			{Resource: Instances.Resource + "/" + VerbRuntimeStatus, Verbs: []string{"get"}},
			{Resource: Instances.Resource + "/" + VerbProcess, Verbs: []string{"get"}},
			{Resource: Instances.Resource + "/" + VerbLog, Verbs: []string{"get"}},
			{Resource: Instances.Resource + "/" + VerbRestart, Verbs: []string{"create"}},
		},
	}
}
