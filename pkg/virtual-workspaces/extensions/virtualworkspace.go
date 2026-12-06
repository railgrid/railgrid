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

// Package extensions is the extensions virtual workspace. Mounted on kcp's
// address under PathPrefix, it serves the add-on machinery of the
// extensions.railgrid.ai group: asking for an add-on workspace, the catalog
// of add-ons a workspace may use, and binding one.
//
// Scope is part of the path, the way kcp names a cluster:
//
//	/services/extensions/clusters/<org>/apis/extensions.railgrid.ai/v1alpha1/requests
//	/services/extensions/clusters/<org>:<ws>/apis/extensions.railgrid.ai/v1alpha1/addons
//	/services/extensions/clusters/<org>:<ws>/apis/extensions.railgrid.ai/v1alpha1/addonbindings
//
// An add-on has three parts, each in its own workspace and with its own
// writer:
//
//	Request     in the organization's workspace, written here. The handle on
//	            the add-on workspace: creating it provisions the workspace
//	Addon       in the add-on workspace, written by the add-on's authors
//	            directly in kcp. The contract: how the add-on is presented
//	            and which APIExport it brings. Served here read-only, as the
//	            catalog
//	APIBinding  in the team workspace that uses the add-on, written here and
//	            served as an AddonBinding
//
// kcp authenticates the caller. What each caller may see and do follows from
// their memberships, decided per resource.
package extensions

import (
	"context"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/fixedgvs"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/registry/rest"
	genericapiserver "k8s.io/apiserver/pkg/server"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/openapi"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	// Name is the virtual workspace's name in the root API server.
	Name = "extensions"
	// PathPrefix is where it is mounted on kcp's address.
	PathPrefix = "/services/extensions"
)

// NamedVirtualWorkspace returns the extensions virtual workspace for the root
// API server. Only callers kcp has authenticated reach it.
func NamedVirtualWorkspace(mgr *Manager) rootapiserver.NamedVirtualWorkspace {
	resources := map[string]rest.Storage{
		requestsResource.Resource:      mgr.requests(),
		addonsResource.Resource:        mgr.addons(),
		addonBindingsResource.Resource: mgr.addonBindings(),
	}
	return rootapiserver.NamedVirtualWorkspace{
		Name:     Name,
		Patterns: []string{PathPrefix},
		VirtualWorkspace: &virtualWorkspace{FixedGroupVersionsVirtualWorkspace: fixedgvs.FixedGroupVersionsVirtualWorkspace{
			RootPathResolver: resource.Resolver(PathPrefix),
			Authorizer:       builder.RequireAuthenticated,
			ReadyChecker:     framework.ReadyFunc(func() error { return nil }),
			GroupVersionAPISets: []fixedgvs.GroupVersionAPISet{{
				GroupVersion:       extensionsv1alpha1.SchemeGroupVersion,
				AddToScheme:        addToScheme,
				OpenAPIDefinitions: openapi.GetOpenAPIDefinitions,
				BootstrapRestResources: func(genericapiserver.CompletedConfig) (map[string]fixedgvs.RestStorageBuilder, error) {
					builders := make(map[string]fixedgvs.RestStorageBuilder, len(resources))
					for name, s := range resources {
						builders[name] = func(genericapiserver.CompletedConfig) (rest.Storage, error) { return s, nil }
					}
					return builders, nil
				},
			}},
		}},
	}
}

// virtualWorkspace completes the framework's fixed-group-version workspace,
// which does not implement admission. There is nothing to admit beyond what
// each resource decides itself.
type virtualWorkspace struct {
	fixedgvs.FixedGroupVersionsVirtualWorkspace
}

func (*virtualWorkspace) Admit(context.Context, admission.Attributes, admission.ObjectInterfaces) error {
	return nil
}

func (*virtualWorkspace) Validate(context.Context, admission.Attributes, admission.ObjectInterfaces) error {
	return nil
}

// addToScheme registers the served kinds. They are registered a second time
// as the group's internal version: the API server decodes into the internal
// version and encodes out of it, and here both are the same Go types, so no
// conversion code is needed.
func addToScheme(scheme *runtime.Scheme) error {
	if err := extensionsv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	internal := schema.GroupVersion{Group: extensionsv1alpha1.GroupName, Version: runtime.APIVersionInternal}
	scheme.AddKnownTypes(internal,
		&extensionsv1alpha1.Request{}, &extensionsv1alpha1.RequestList{},
		&extensionsv1alpha1.Addon{}, &extensionsv1alpha1.AddonList{},
		&extensionsv1alpha1.AddonBinding{}, &extensionsv1alpha1.AddonBindingList{},
	)
	return nil
}
