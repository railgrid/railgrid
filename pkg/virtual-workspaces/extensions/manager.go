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

package extensions

import (
	"context"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy"
)

// Ops is the slice of *kcp.Bootstrapper the resources need: the add-on
// objects in the workspaces that hold them. An interface so unit tests can
// use a fake without standing up kcp.
//
// Implemented by *pkg/hub/kcp.Bootstrapper.
type Ops interface {
	// The core add-ons: the ones the platform runs for every organization.
	CoreAddons() []string

	// The Addon of an add-on workspace, and the APIExports next to it. An
	// add-on is named as an organization knows it: its own, or a core one.
	GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error)
	AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error)

	// A team workspace's bindings of add-ons.
	EnsureAddonBinding(ctx context.Context, orgUUID, wsUUID, addon, export string) error
	GetAddonBinding(ctx context.Context, orgUUID, wsUUID, addon string) (*kcp.AddonBinding, error)
	ListAddonBindings(ctx context.Context, orgUUID, wsUUID string) ([]kcp.AddonBinding, error)
	DeleteAddonBinding(ctx context.Context, orgUUID, wsUUID, addon string) error

	// The organization's workspaces, team and add-on.
	ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error)
	GetChildWorkspace(ctx context.Context, orgUUID, wsUUID string) (*kcp.ChildWorkspace, error)
}

// Manager holds what every resource needs.
type Manager struct {
	// client reads and writes the tenancy objects: Users, Organizations,
	// UserMembershipIndexes and Workspaces, an add-on's among them.
	client tenancyclient.TenantsV1alpha1Interface
	ops    Ops
	// awaitBudget is how long a create waits for the hub to provision what
	// it stored (tenancy.AwaitBudget).
	awaitBudget time.Duration
}

// NewManager builds a Manager. client must target the workspace holding the
// tenancy objects.
func NewManager(client tenancyclient.TenantsV1alpha1Interface, ops Ops) *Manager {
	return &Manager{client: client, ops: ops, awaitBudget: tenancy.AwaitBudget}
}

func (m *Manager) newStorage(gr schema.GroupResource, singular string, newObj, newList func() runtime.Object, columns []resource.Column, ops resource.Operations) *resource.Storage {
	begin := func(ctx context.Context) (*resource.Request, error) { return resource.Begin(ctx, m.client) }
	return resource.NewStorage(begin, gr, singular, newObj, newList, columns, ops)
}

// teamWorkspaces returns the organization's team workspaces.
func (m *Manager) teamWorkspaces(ctx context.Context, orgUUID string) ([]string, error) {
	return m.childWorkspaces(ctx, orgUUID, false)
}

// addonNames returns every add-on the organization's workspaces may be
// offered: the core add-ons, then the organization's own.
func (m *Manager) addonNames(ctx context.Context, orgUUID string) ([]string, error) {
	own, err := m.childWorkspaces(ctx, orgUUID, true)
	if err != nil {
		return nil, err
	}
	return append(slices.Clone(m.ops.CoreAddons()), own...), nil
}

// isAddonName reports whether name can name an add-on at all: one of the
// core add-ons, or an add-on workspace of an organization.
func (m *Manager) isAddonName(name string) bool {
	return kcp.IsAddonWorkspace(name) || slices.Contains(m.ops.CoreAddons(), name)
}

func (m *Manager) childWorkspaces(ctx context.Context, orgUUID string, addons bool) ([]string, error) {
	all, err := m.ops.ListChildWorkspaces(ctx, orgUUID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, name := range all {
		if kcp.IsAddonWorkspace(name) == addons {
			out = append(out, name)
		}
	}
	return out, nil
}
