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

// Package tenancy is the tenancy virtual workspace. Mounted on kcp's address
// under PathPrefix, it serves Organizations, Workspaces, Memberships and
// Users as Kubernetes resources of the tenants.railgrid.ai group: the
// operations a tenant cannot do against kcp directly, because Organization
// workspaces and the User objects are reachable only with the hub's
// credentials.
//
// Scope is part of the path, the way kcp names a cluster:
//
//	/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations
//	/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations/<org>/billing
//	/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/users
//	/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/<cluster>/directory
//	/services/tenancy/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces
//	/services/tenancy/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces/<ws>/directory
//	/services/tenancy/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/memberships
//	/services/tenancy/clusters/<org>:<ws>/apis/tenants.railgrid.ai/v1alpha1/memberships
//	/services/tenancy/clusters/<org>:<ws>/apis/tenants.railgrid.ai/v1alpha1/tokens
//
// kcp authenticates the caller. What each caller may see and do follows from
// their memberships, decided per resource (see request.go). Nothing here is
// stored by the virtual workspace itself: every operation reads and writes
// the real state.
package tenancy

import (
	"context"

	"github.com/railgrid/railgrid/pkg/openapi"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/fixedgvs"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/registry/rest"
	genericapiserver "k8s.io/apiserver/pkg/server"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	// Name is the virtual workspace's name in the root API server.
	Name = "tenancy"
	// PathPrefix is where it is mounted on kcp's address.
	PathPrefix = "/services/tenancy"
)

// NamedVirtualWorkspace returns the tenancy virtual workspace for the root
// API server. Only callers kcp has authenticated reach it.
func NamedVirtualWorkspace(mgr *Manager) rootapiserver.NamedVirtualWorkspace {
	resources := map[string]rest.Storage{
		organizationsResource.Resource:                                  mgr.organizations(),
		organizationsResource.Resource + "/" + BillingSubresource:       &organizationBilling{mgr: mgr, subresource: BillingSubresource},
		organizationsResource.Resource + "/" + CheckoutSubresource:      &organizationBilling{mgr: mgr, subresource: CheckoutSubresource},
		organizationsResource.Resource + "/" + BillingPortalSubresource: &organizationBilling{mgr: mgr, subresource: BillingPortalSubresource},
		workspacesResource.Resource:                                     mgr.workspaces(),
		workspacesResource.Resource + "/" + KubeconfigSubresource:       &workspaceKubeconfig{mgr: mgr},
		workspacesResource.Resource + "/" + DirectorySubresource:        &workspaceDirectory{mgr: mgr},
		membershipsResource.Resource:                                    mgr.memberships(),
		membershipsResource.Resource + "/" + InviteSubresource:          &membershipInvite{mgr: mgr},
		usersResource.Resource:                                          mgr.users(),
		tokensResource.Resource:                                         mgr.tokens(),
	}
	return rootapiserver.NamedVirtualWorkspace{
		Name:     Name,
		Patterns: []string{PathPrefix},
		VirtualWorkspace: &virtualWorkspace{FixedGroupVersionsVirtualWorkspace: fixedgvs.FixedGroupVersionsVirtualWorkspace{
			RootPathResolver: resource.Resolver(PathPrefix),
			Authorizer:       builder.RequireAuthenticated,
			ReadyChecker:     framework.ReadyFunc(func() error { return nil }),
			GroupVersionAPISets: []fixedgvs.GroupVersionAPISet{{
				GroupVersion:       tenancyv1alpha1.SchemeGroupVersion,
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
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	internal := schema.GroupVersion{Group: tenancyv1alpha1.GroupName, Version: runtime.APIVersionInternal}
	scheme.AddKnownTypes(internal,
		&tenancyv1alpha1.Organization{}, &tenancyv1alpha1.OrganizationList{},
		&tenancyv1alpha1.Workspace{}, &tenancyv1alpha1.WorkspaceList{},
		&tenancyv1alpha1.Token{}, &tenancyv1alpha1.TokenList{},
		&tenancyv1alpha1.Membership{}, &tenancyv1alpha1.MembershipList{},
		&tenancyv1alpha1.User{}, &tenancyv1alpha1.UserList{},
	)
	// users are listed by a search field, not by any stored field.
	return scheme.AddFieldLabelConversionFunc(tenancyv1alpha1.SchemeGroupVersion.WithKind("User"), func(label, value string) (string, string, error) {
		switch label {
		case UserSearchField, "metadata.name":
			return label, value, nil
		}
		return "", "", errUnsupportedField(label)
	})
}
