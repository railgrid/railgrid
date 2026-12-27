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

// Package management is the management virtual workspace: the platform as
// the people who run it see it. Mounted on kcp's address under PathPrefix, it
// serves the platform-wide resources — every organization, workspace, user
// and add-on — as opposed to the tenancy and extensions virtual workspaces,
// which show a caller only what their memberships reach.
//
// Only platform managers get in: the callers the hub was started with in
// --management-users. Nobody becomes one through the API, and with the flag
// unset there are none. The whole prefix is closed to everyone else, so a
// route added here is manager-only without saying so.
//
// What describes the tenants is read from the real state on every call.
// Organizations, workspaces and add-ons are read-only; users may also be
// deleted (with guards against deleting managers, sole admins of live shared
// organizations, or accounts with active subscriptions):
//
//	GET    /services/management/access                                             200 {"user":"<User name>"}
//	GET    /services/management/apis/tenants.railgrid.ai/v1alpha1/organizations    every organization
//	GET    /services/management/apis/tenants.railgrid.ai/v1alpha1/users            every user, projected
//	DELETE /services/management/apis/tenants.railgrid.ai/v1alpha1/users/<name>     delete a user
//	GET    /services/management/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces
//	GET    /services/management/apis/extensions.railgrid.ai/v1alpha1/addons        every add-on
//
// What managers decide is written here too (platform.go, services.go): the
// platform services that are not add-ons and what every team workspace gets
// from them.
//
//   - /services/management/apis/management.railgrid.ai/v1alpha1/systemworkspaces
//   - /services/management/apis/management.railgrid.ai/v1alpha1/workspaceseeds
//     GET /services/management/services/<name>/kubeconfig                         a service's kubeconfig
//   - /services/management/services/<name>/proxy/...                          a service's workspace
//     GET /services/management/services/<name>/exports                           a service's APIExports
//   - /services/management/services/<name>/exports/<export>/endpoints/<i>/clusters/<cluster|*>/...
//     its objects in the tenant workspaces, through the export's virtual workspace
//
// The resources are one virtual workspace, built like the tenancy and
// extensions ones; access and services are two more, registered before it,
// that accept their own paths only. A client uses access to learn whether to
// offer management at all.
package management

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/fixedgvs"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	managementclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/management/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/openapi"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	// Name is the resource virtual workspace's name in the root API server.
	Name = "management"
	// AccessName is the name of the virtual workspace that serves PathAccess.
	AccessName = "management-access"
	// PathPrefix is where it is mounted on kcp's address.
	PathPrefix = "/services/management"
	// PathAccess answers whether the caller is a platform manager.
	PathAccess = PathPrefix + "/access"

	// OrganizationAnnotation is set on a served Addon to the UUID of the
	// organization whose add-on workspace holds it. A core add-on has none.
	OrganizationAnnotation = "management.railgrid.ai/organization"
	// WorkspaceAnnotation is set on a served Addon to the name of the
	// organization's add-on workspace that holds it. A core add-on has none.
	WorkspaceAnnotation = "management.railgrid.ai/workspace"
	// ManagerAnnotation is set to "true" on a served User that is a platform
	// manager (listed in --management-users).
	ManagerAnnotation = "management.railgrid.ai/manager"

	annotationPrefix = "management.railgrid.ai/"
)

// Options configures the virtual workspace.
type Options struct {
	// Users are the platform managers. An entry names one person by any of
	// their User's name, email or kcp identity (spec.rbacIdentity), compared
	// case-insensitively. Empty means nobody is a manager.
	Users []string
}

// Access is the body of PathAccess.
type Access struct {
	// User is the caller's User name.
	User string `json:"user"`
}

// Ops is what the add-on list reads from kcp: the add-on workspaces and the
// Addon in each. Implemented by *pkg/hub/kcp.Bootstrapper.
type Ops interface {
	// CoreAddons names the add-ons the platform runs for every organization.
	CoreAddons() []string
	// ListChildWorkspaces names every workspace of an organization, team and
	// add-on.
	ListChildWorkspaces(ctx context.Context, orgUUID string) ([]string, error)
	// GetAddon reads the Addon of the add-on the organization knows as name;
	// orgUUID "" for a core one.
	GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error)
	// AddonExportExists reports whether the workspace of the add-on name
	// holds an APIExport called export; orgUUID "" for a core one.
	AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error)
}

// Workspaces reads an organization's workspaces the way the tenancy virtual
// workspace serves them. Implemented by
// *pkg/virtual-workspaces/tenancy.Manager.
type Workspaces interface {
	OrganizationWorkspaces(ctx context.Context, orgName string) (*tenancyv1alpha1.WorkspaceList, error)
}

// Billing reads an organization's billing summary. Implemented by
// *pkg/hub/metering.Billing.
type Billing interface {
	Summary(ctx context.Context, org string) (metering.OrgBilling, error)
}

// Handler serves the management virtual workspace and decides who may reach
// it.
type Handler struct {
	client     tenancyclient.TenantsV1alpha1Interface
	ops        Ops
	workspaces Workspaces
	billing    Billing
	managers   sets.Set[string]
	// platform and services are set by WithPlatformServices.
	platform managementclient.ManagementV1alpha1Interface
	services Services
}

// WithBilling gives the handler access to organization billing summaries so
// user deletion can refuse accounts whose personal organization has an active
// subscription.
func (h *Handler) WithBilling(b Billing) *Handler {
	h.billing = b
	return h
}

// WithPlatformServices adds what managers write: the SystemWorkspace and
// WorkspaceSeed objects, read and written with client, which must target the
// workspace that stores them, and the platform services' workspaces, reached
// through services.
func (h *Handler) WithPlatformServices(client managementclient.ManagementV1alpha1Interface, services Services) *Handler {
	h.platform, h.services = client, services
	return h
}

// New builds the handler. client must target the workspace holding the User
// and Organization objects.
func New(opts Options, client tenancyclient.TenantsV1alpha1Interface, ops Ops, workspaces Workspaces) *Handler {
	managers := sets.New[string]()
	for _, entry := range opts.Users {
		if entry = normalize(entry); entry != "" {
			managers.Insert(entry)
		}
	}
	return &Handler{client: client, ops: ops, workspaces: workspaces, managers: managers}
}

// NamedVirtualWorkspaces returns the management virtual workspaces for the
// root API server, in the order they must be registered. All three register
// PathPrefix as their path pattern, and the root API server hands a request to
// the first of the virtual workspaces sharing a pattern that accepts its path;
// access is a path under the resources' prefix.
func NamedVirtualWorkspaces(h *Handler) []rootapiserver.NamedVirtualWorkspace {
	return []rootapiserver.NamedVirtualWorkspace{h.accessVirtualWorkspace(), h.servicesVirtualWorkspace(), h.resourceVirtualWorkspace()}
}

// accessVirtualWorkspace serves PathAccess and nothing else.
func (h *Handler) accessVirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return rootapiserver.NamedVirtualWorkspace{
		Name:     AccessName,
		Patterns: []string{PathPrefix},
		VirtualWorkspace: &handler.VirtualWorkspace{
			RootPathResolver: framework.RootPathResolverFunc(acceptAccess),
			Authorizer:       h,
			ReadyChecker:     framework.ReadyFunc(func() error { return nil }),
			HandlerFactory:   func(genericapiserver.CompletedConfig) (http.Handler, error) { return h, nil },
		},
	}
}

func acceptAccess(ctx context.Context, match framework.PathMatch) (bool, string, context.Context) {
	return match.Path == PathAccess, "", ctx
}

// resourceVirtualWorkspace serves the platform-wide resources.
func (h *Handler) resourceVirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	sets := []fixedgvs.GroupVersionAPISet{
		apiSet(tenancyv1alpha1.SchemeGroupVersion, addTenancyToScheme, map[string]rest.Storage{
			organizationsResource.Resource: h.organizations(),
			workspacesResource.Resource:    h.workspaceList(),
			usersResource.Resource:         h.users(),
		}),
		apiSet(extensionsv1alpha1.SchemeGroupVersion, addExtensionsToScheme, map[string]rest.Storage{
			addonsResource.Resource: h.addons(),
		}),
	}
	if h.platform != nil {
		sets = append(sets, apiSet(managementv1alpha1.SchemeGroupVersion, addManagementToScheme, map[string]rest.Storage{
			systemWorkspacesResource.Resource: h.systemWorkspaces(),
			workspaceSeedsResource.Resource:   h.workspaceSeeds(),
		}))
	}
	return rootapiserver.NamedVirtualWorkspace{
		Name:     Name,
		Patterns: []string{PathPrefix},
		VirtualWorkspace: &virtualWorkspace{FixedGroupVersionsVirtualWorkspace: fixedgvs.FixedGroupVersionsVirtualWorkspace{
			RootPathResolver:    resource.Resolver(PathPrefix),
			Authorizer:          h,
			ReadyChecker:        framework.ReadyFunc(func() error { return nil }),
			GroupVersionAPISets: sets,
		}},
	}
}

func apiSet(gv schema.GroupVersion, addToScheme func(*runtime.Scheme) error, resources map[string]rest.Storage) fixedgvs.GroupVersionAPISet {
	return fixedgvs.GroupVersionAPISet{
		GroupVersion:       gv,
		AddToScheme:        addToScheme,
		OpenAPIDefinitions: openapi.GetOpenAPIDefinitions,
		BootstrapRestResources: func(genericapiserver.CompletedConfig) (map[string]fixedgvs.RestStorageBuilder, error) {
			builders := make(map[string]fixedgvs.RestStorageBuilder, len(resources))
			for name, s := range resources {
				builders[name] = func(genericapiserver.CompletedConfig) (rest.Storage, error) { return s, nil }
			}
			return builders, nil
		},
	}
}

// virtualWorkspace completes the framework's fixed-group-version workspace,
// which does not implement admission. What is written is checked by its
// storage.
type virtualWorkspace struct {
	fixedgvs.FixedGroupVersionsVirtualWorkspace
}

func (*virtualWorkspace) Admit(context.Context, admission.Attributes, admission.ObjectInterfaces) error {
	return nil
}

func (*virtualWorkspace) Validate(context.Context, admission.Attributes, admission.ObjectInterfaces) error {
	return nil
}

// The served kinds are registered a second time as their group's internal
// version: the API server decodes into the internal version and encodes out
// of it, and here both are the same Go types, so no conversion is needed.

func addTenancyToScheme(scheme *runtime.Scheme) error {
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	scheme.AddKnownTypes(schema.GroupVersion{Group: tenancyv1alpha1.GroupName, Version: runtime.APIVersionInternal},
		&tenancyv1alpha1.Organization{}, &tenancyv1alpha1.OrganizationList{},
		&tenancyv1alpha1.Workspace{}, &tenancyv1alpha1.WorkspaceList{},
		&tenancyv1alpha1.User{}, &tenancyv1alpha1.UserList{},
	)
	return nil
}

func addExtensionsToScheme(scheme *runtime.Scheme) error {
	if err := extensionsv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	scheme.AddKnownTypes(schema.GroupVersion{Group: extensionsv1alpha1.GroupName, Version: runtime.APIVersionInternal},
		&extensionsv1alpha1.Addon{}, &extensionsv1alpha1.AddonList{},
	)
	return nil
}

func normalize(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// isManagerUser reports whether u matches an entry in --management-users.
func (h *Handler) isManagerUser(u *tenancyv1alpha1.User) bool {
	if h.managers.Len() == 0 || u == nil {
		return false
	}
	for _, candidate := range []string{u.Name, u.Spec.Email, u.Spec.RBACIdentity} {
		if candidate = normalize(candidate); candidate != "" && h.managers.Has(candidate) {
			return true
		}
	}
	return false
}

// manager returns the User behind info when that User is a platform manager,
// or nil. kcp authenticated the caller; the identity it authenticated them as
// is mapped to their User, and the User is what the manager list is compared
// against. It is read on every call, so a User that appears, changes or goes
// away is seen at once.
func (h *Handler) manager(ctx context.Context, info user.Info) (*tenancyv1alpha1.User, error) {
	if h.managers.Len() == 0 || info == nil || info.GetName() == "" || info.GetName() == user.Anonymous {
		return nil, nil
	}
	found, err := identity.FindUserByRBACIdentity(ctx, h.client, info.GetName())
	if err != nil || found == nil {
		return nil, err
	}
	if h.isManagerUser(found) {
		return found, nil
	}
	return nil, nil
}

// Authorize admits platform managers to everything under PathPrefix and
// nobody else to any of it.
func (h *Handler) Authorize(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	if decision, reason, err := builder.RequireAuthenticated.Authorize(ctx, a); decision != authorizer.DecisionAllow {
		return decision, reason, err
	}
	found, err := h.manager(ctx, a.GetUser())
	if err != nil {
		return authorizer.DecisionDeny, "", err
	}
	if found == nil {
		return authorizer.DecisionDeny, "not a platform manager", nil
	}
	return authorizer.DecisionAllow, "", nil
}

// ConditionsAwareAuthorize returns Authorize's decision: this authorizer has
// no conditions.
func (h *Handler) ConditionsAwareAuthorize(ctx context.Context, a authorizer.Attributes) authorizer.ConditionsAwareDecision {
	return authorizer.ConditionsAwareDecisionFromParts(h.Authorize(ctx, a))
}

// EvaluateConditions fails closed: this authorizer has no conditions.
func (h *Handler) EvaluateConditions(context.Context, authorizer.ConditionsAwareDecision, authorizer.ConditionsData) (authorizer.Decision, string, error) {
	return authorizer.DecisionDeny, "", authorizer.ErrorConditionEvaluationNotSupported
}

var errNotManager = errors.New("not a platform manager")

// begin resolves the caller of a resource request. The authorizer has already
// turned everyone but a manager away; the caller is resolved again so that
// nothing is served on the authorizer's word alone.
func (h *Handler) begin(ctx context.Context) (*resource.Request, error) {
	info, _ := genericapirequest.UserFrom(ctx)
	found, err := h.manager(ctx, info)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if found == nil {
		return nil, apierrors.NewForbidden(usersResource, "", errNotManager)
	}
	return &resource.Request{User: found.Name, Scope: resource.ScopeFrom(ctx)}, nil
}

// ServeHTTP serves PathAccess, resolving the caller again for the same reason
// begin does.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	info, _ := genericapirequest.UserFrom(r.Context())
	found, err := h.manager(r.Context(), info)
	switch {
	case err != nil:
		klog.FromContext(r.Context()).Error(err, "Resolving the caller of the management virtual workspace failed")
		writeStatus(w, apierrors.NewInternalError(err))
		return
	case found == nil:
		writeStatus(w, apierrors.NewForbidden(usersResource, "", errNotManager))
		return
	}

	if r.URL.Path != PathAccess {
		writeStatus(w, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status:  metav1.StatusFailure,
			Code:    http.StatusNotFound,
			Reason:  metav1.StatusReasonNotFound,
			Message: "no such management route: " + r.URL.Path,
		}})
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeStatus(w, apierrors.NewMethodNotSupported(tenancyv1alpha1.Resource(""), r.Method))
		return
	}
	writeJSON(w, http.StatusOK, Access{User: found.Name})
}

func writeStatus(w http.ResponseWriter, err *apierrors.StatusError) {
	status := err.Status()
	status.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
	writeJSON(w, int(status.Code), status)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// The scope checks: a resource asked for at a scope it does not exist at is a
// bad request that says where it is.

func requireNoScope(req *resource.Request, gr schema.GroupResource) error {
	if req.Scope.Org != "" {
		return apierrors.NewBadRequest(gr.Resource + " are not addressed through an organization; use " + PathPrefix + "/apis/...")
	}
	return nil
}

func requireOrgScope(req *resource.Request, gr schema.GroupResource) error {
	if req.Scope.Org == "" || req.Scope.Workspace != "" {
		return apierrors.NewBadRequest(gr.Resource + " belong to an organization; use " + PathPrefix + "/clusters/<organization>/apis/...")
	}
	return nil
}
