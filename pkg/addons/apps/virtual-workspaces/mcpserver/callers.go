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

// Package mcpserver is the apps add-on's MCP endpoint: the workspace's mcp
// resource, which kcp forwards to the add-on and both the hub and Railgrid
// Agents consume with the caller's bearer token. Every tool acts strictly as
// the caller through kcp RBAC.
package mcpserver

import (
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Callers hands out rest.Configs acting as the caller in one workspace.
type Callers interface {
	// Config returns a rest.Config for the workspace cluster with the caller's
	// identity headers/bearer.
	Config(cluster string, caller user.Info) (*rest.Config, error)
}

// CallersFor acts as the caller on kcp using base's host and TLS trust while
// carrying only the caller's identity into the workspace.
func CallersFor(base *rest.Config) (Callers, error) {
	return callers{base: base}, nil
}

type callers struct {
	base *rest.Config
}

func (c callers) Config(cluster string, caller user.Info) (*rest.Config, error) {
	return virtualworkspace.CallerConfig(c.base, cluster, caller)
}
