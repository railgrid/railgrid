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

// Package kcp bootstraps kcp API resources.
package kcp

import (
	"context"
	"embed"
	"fmt"
	"net/http"
	"sync"
	"time"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8scache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/config/kcp"
	"github.com/railgrid/railgrid/pkg/util/confighelpers"
)

// kcp resource GVRs.
var (
	workspaceGVR = schema.GroupVersionResource{
		Group: "tenancy.kcp.io", Version: "v1alpha1", Resource: "workspaces",
	}
	apiBindingGVR = schema.GroupVersionResource{
		Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings",
	}
)

// Bootstrapper sets up the kcp workspace hierarchy and API exports, and is the
// hub's admin handle on the tenant workspace tree afterwards.
type Bootstrapper struct {
	config *rest.Config
	// coreAddons names the add-ons the platform runs for every organization.
	coreAddons []string

	// transport is the hub's round tripper to kcp (kcpTransport).
	transportOnce sync.Once
	transport     http.RoundTripper
	transportErr  error
	// uiKey is the last read of the key of the addresses of organizations'
	// add-on scripts (addonui.go).
	uiKey cachedKey
	// inviteKey is the last read of the HMAC key that signs /join/<token>
	// invitation links (invitekey.go).
	inviteKey cachedKey

	// ineligibleSeeds caches settled (org, workspace, seed cutoff) tuples that
	// do not qualify for an initialWorkspacesOnly seed so reconciles avoid
	// repeated system:tenants Organization reads.
	ineligibleSeedsOnce sync.Once
	ineligibleSeeds     *k8scache.LRUExpireCache
}

// NewBootstrapper creates a new bootstrapper from the kcp admin config.
// coreAddons names the core add-ons (see CoreAddons).
func NewBootstrapper(config *rest.Config, coreAddons []string) *Bootstrapper {
	// The hub admin client fans out across many kcp workspaces (every org and
	// every child workspace). client-go's default 5 QPS / 10 burst throttles
	// that fan-out, so give it headroom and force RateLimiter to nil so each
	// per-path client (configForPath copies this config) builds its own
	// limiter rather than sharing one inherited from e.g. a loopback config.
	cfg := rest.CopyConfig(config)
	cfg.QPS = 50
	cfg.Burst = 100
	cfg.RateLimiter = nil
	return &Bootstrapper{config: cfg, coreAddons: coreAddons}
}

// Bootstrap creates the workspace hierarchy (see paths.go):
//
//	root:railgrid                      - Root railgrid workspace
//	root:railgrid:tenants:{org}:{ws}   - Tenant organization / team workspaces
//	root:railgrid:system:controllers   - Platform APIExports + schemas, hub coordination objects
//	root:railgrid:system:addons:{name} - Core add-on workspaces
//	root:railgrid:system:tenants       - User/Organization/Membership objects
//	root:railgrid:system:management    - SystemWorkspace/WorkspaceSeed objects
//	root:railgrid:system:services:{name} - Platform service workspaces
//
// Every step is idempotent, so replicas can run it concurrently at startup.
func (b *Bootstrapper) Bootstrap(ctx context.Context) error {
	logger := klog.FromContext(ctx)
	if err := validateCoreAddons(b.coreAddons); err != nil {
		return err
	}
	logger.Info("Bootstrapping kcp workspace hierarchy")

	steps := []struct {
		path     string
		fs       embed.FS
		children []string
	}{
		{"root", kcp.RootWorkspaceFS, []string{"railgrid"}},
		{rootPath, kcp.RailgridWorkspaceFS, []string{"tenants", "system"}},
		{systemPath, kcp.SystemWorkspaceFS, []string{"controllers", "tenants", "management", "services"}},
	}
	for _, step := range steps {
		dyn, disc, err := newClients(configForPath(b.config, step.path))
		if err != nil {
			return fmt.Errorf("creating clients for %s: %w", step.path, err)
		}
		if err := confighelpers.Bootstrap(ctx, disc, dyn, step.fs); err != nil {
			return fmt.Errorf("bootstrapping workspaces in %s: %w", step.path, err)
		}
		for _, name := range step.children {
			if err := waitForWorkspaceReady(ctx, dyn, name); err != nil {
				return fmt.Errorf("waiting for workspace %s:%s: %w", step.path, name, err)
			}
		}
	}

	// Platform APIResourceSchemas + APIExports live in system:controllers.
	controllersDynamic, controllersDiscovery, err := newClients(b.ControllersConfig())
	if err != nil {
		return fmt.Errorf("creating system:controllers clients: %w", err)
	}
	logger.Info("Bootstrapping APIResourceSchemas and APIExports in system:controllers")
	if err := confighelpers.Bootstrap(ctx, controllersDiscovery, controllersDynamic, kcp.ExportsFS); err != nil {
		return fmt.Errorf("bootstrapping platform exports: %w", err)
	}

	// The workspace and addon WorkspaceTypes carry defaultAPIBindings to the
	// exports above (hub.railgrid.ai, extensions.railgrid.ai). kcp's admission
	// resolves them and checks bind RBAC at apply time, so the exports must
	// exist first.
	railgridDynamic, railgridDiscovery, err := newClients(configForPath(b.config, rootPath))
	if err != nil {
		return fmt.Errorf("creating %s clients: %w", rootPath, err)
	}
	logger.Info("Bootstrapping WorkspaceTypes")
	if err := confighelpers.Bootstrap(ctx, railgridDiscovery, railgridDynamic, kcp.WorkspaceTypesFS); err != nil {
		return fmt.Errorf("bootstrapping WorkspaceTypes: %w", err)
	}

	// Add-on workspaces are of the WorkspaceTypes above.
	logger.Info("Bootstrapping core add-on workspaces", "addons", b.coreAddons)
	if err := b.ensureCoreAddons(ctx); err != nil {
		return fmt.Errorf("bootstrapping core add-ons: %w", err)
	}

	logger.Info("Binding tenants.railgrid.ai in system:tenants")
	if err := b.ensureTenancyObjectsBinding(ctx); err != nil {
		return fmt.Errorf("binding tenants.railgrid.ai in system:tenants: %w", err)
	}

	logger.Info("Binding management.railgrid.ai in system:management")
	if err := b.ensureManagementObjectsBinding(ctx); err != nil {
		return fmt.Errorf("binding management.railgrid.ai in system:management: %w", err)
	}

	// Every hub replica needs the coordination namespace before it can join
	// the leader election, so it is created here rather than lazily.
	if err := b.EnsureHubSystemNamespace(ctx); err != nil {
		return fmt.Errorf("ensuring hub coordination namespace: %w", err)
	}

	logger.Info("kcp bootstrap complete")
	return nil
}

// ControllersConfig returns a rest.Config targeting root:railgrid:system:controllers,
// where the platform APIExports and the hub's own coordination objects live.
func (b *Bootstrapper) ControllersConfig() *rest.Config {
	return configForPath(b.config, systemControllersPath)
}

// AnonymousConfig returns a rest.Config that reaches kcp with no credential:
// its address and how to trust it, for a client that adds a caller's own
// bearer to every request.
func (b *Bootstrapper) AnonymousConfig() *rest.Config {
	return rest.AnonymousClientConfig(b.config)
}

// EnsureHubSystemNamespace creates HubSystemNamespace in system:controllers.
// Idempotent on AlreadyExists, so every replica can call it concurrently at
// startup.
func (b *Bootstrapper) EnsureHubSystemNamespace(ctx context.Context) error {
	client, err := dynamic.NewForConfig(b.ControllersConfig())
	if err != nil {
		return fmt.Errorf("creating system:controllers client: %w", err)
	}
	ns := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata":   map[string]interface{}{"name": HubSystemNamespace},
		},
	}
	if _, err := client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).
		Create(ctx, ns, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %s: %w", HubSystemNamespace, err)
	}
	return nil
}

// ensureTenancyObjectsBinding creates an APIBinding to the
// tenants.railgrid.ai APIExport (in root:railgrid:system:controllers) inside
// root:railgrid:system:tenants. Idempotent. Without this binding the organization
// bootstrap controller's writes to User / Organization / Membership CRs in
// system:tenants would fail with "no matches for kind".
func (b *Bootstrapper) ensureTenancyObjectsBinding(ctx context.Context) error {
	tenancyDynamic, err := dynamic.NewForConfig(b.UsersConfig())
	if err != nil {
		return fmt.Errorf("creating system:tenants client: %w", err)
	}
	if err := ensureExportBinding(ctx, tenancyDynamic, systemControllersPath, "tenants.railgrid.ai"); err != nil {
		return err
	}
	// Discovery is the readiness contract for the controllers below. The
	// matching binding may have a custom name: ensureExportBinding deliberately
	// accepts existing bindings by export reference rather than metadata.name.
	client, err := discovery.NewDiscoveryClientForConfig(b.UsersConfig())
	if err != nil {
		return err
	}
	return waitForTenancyDiscovery(ctx, client)
}

// ensureManagementObjectsBinding binds the management.railgrid.ai APIExport
// inside root:railgrid:system:management, where the SystemWorkspace and
// WorkspaceSeed objects are stored, and creates the `default` namespace the
// platform services' kubeconfig Secrets go into. Idempotent.
func (b *Bootstrapper) ensureManagementObjectsBinding(ctx context.Context) error {
	client, err := dynamic.NewForConfig(b.ManagementConfig())
	if err != nil {
		return fmt.Errorf("creating system:management client: %w", err)
	}
	if err := ensureExportBinding(ctx, client, systemControllersPath, managementExportName); err != nil {
		return err
	}
	if err := ensureDefaultNamespace(ctx, client); err != nil {
		return err
	}
	disc, err := discovery.NewDiscoveryClientForConfig(b.ManagementConfig())
	if err != nil {
		return err
	}
	return wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		resources, err := disc.ServerResourcesForGroupVersion(managementExportName + "/v1alpha1")
		if err != nil {
			if errors.IsNotFound(err) || errors.IsServiceUnavailable(err) {
				return false, nil
			}
			return false, err
		}
		return len(resources.APIResources) >= 2, nil
	})
}

// managementExportName is the APIExport, and the API group, of the kinds the
// platform's managers write.
const managementExportName = "management.railgrid.ai"

// ManagementConfig returns a rest.Config targeting
// root:railgrid:system:management, where the SystemWorkspace and
// WorkspaceSeed objects are stored.
func (b *Bootstrapper) ManagementConfig() *rest.Config {
	return configForPath(b.config, systemManagementPath)
}

// Controller field indexes resolve kinds during setup, before their informers
// start. A created (or even Bound) APIBinding alone does not guarantee discovery
// has caught up, so fresh installations must wait before constructing managers.
func waitForTenancyDiscovery(ctx context.Context, client discovery.DiscoveryInterface) error {
	return wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		resources, err := client.ServerResourcesForGroupVersion("tenants.railgrid.ai/v1alpha1")
		if err != nil {
			if errors.IsNotFound(err) || errors.IsServiceUnavailable(err) {
				return false, nil
			}
			return false, err
		}
		found := map[string]bool{}
		for _, resource := range resources.APIResources {
			found[resource.Name] = true
		}
		return found["users"] && found["organizations"] && found["usermembershipindices"] && found["memberships"] && found["workspaces"], nil
	})
}

// UsersConfig returns a rest.Config targeting root:railgrid:system:tenants, where
// the User / Organization / UserMembershipIndex objects are stored. The
// organization workspaces live separately under root:railgrid:tenants (see
// OrgsConfig).
func (b *Bootstrapper) UsersConfig() *rest.Config {
	return configForPath(b.config, systemTenantsPath)
}

// InstanceSeed returns the UID of the root:railgrid:system:controllers
// Workspace, a value that is unique to this installation and stable across
// restarts and replicas.
func (b *Bootstrapper) InstanceSeed(ctx context.Context) (string, error) {
	client, err := dynamic.NewForConfig(configForPath(b.config, systemPath))
	if err != nil {
		return "", fmt.Errorf("creating %s client: %w", systemPath, err)
	}
	ws, err := client.Resource(workspaceGVR).Get(ctx, "controllers", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading %s Workspace: %w", systemControllersPath, err)
	}
	uid := string(ws.GetUID())
	if uid == "" {
		return "", fmt.Errorf("%s Workspace has an empty UID", systemControllersPath)
	}
	return uid, nil
}

// OrgsConfig returns a rest.Config targeting the root:railgrid:tenants parent
// workspace. The Organization bootstrap controller uses this to create child
// Workspaces of type `organization` — one per Organization CR — at
// root:railgrid:tenants:{org-uuid}.
func (b *Bootstrapper) OrgsConfig() *rest.Config {
	return configForPath(b.config, tenantsParentPath)
}

// ensureExportBinding creates (idempotently) an APIBinding in the workspace the
// given dynamic client targets, pointing at exportName located at exportPath.
// Used to bind platform exports (in system:controllers) into the workspaces
// that hold their objects (system:tenants). Without the
// binding, kcp serves the export's schemas only to workspaces that bound it.
func ensureExportBinding(ctx context.Context, bindDynamic dynamic.Interface, exportPath, exportName string) error {
	bindingName := exportName

	existing, err := bindDynamic.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIBindings: %w", err)
	}
	for _, b := range existing.Items {
		path, _, _ := unstructured.NestedString(b.Object, "spec", "reference", "export", "path")
		name, _, _ := unstructured.NestedString(b.Object, "spec", "reference", "export", "name")
		if path == exportPath && name == exportName {
			return nil
		}
	}

	binding := &apisv1alpha2.APIBinding{
		TypeMeta: metav1.TypeMeta{
			APIVersion: apisv1alpha2.SchemeGroupVersion.String(),
			Kind:       "APIBinding",
		},
		ObjectMeta: metav1.ObjectMeta{Name: bindingName},
		Spec: apisv1alpha2.APIBindingSpec{
			Reference: apisv1alpha2.BindingReference{
				Export: &apisv1alpha2.ExportBindingReference{
					Path: exportPath,
					Name: exportName,
				},
			},
		},
	}
	u, err := toUnstructured(binding)
	if err != nil {
		return fmt.Errorf("converting %s APIBinding to unstructured: %w", exportName, err)
	}
	if _, err := bindDynamic.Resource(apiBindingGVR).Create(ctx, u, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating %s APIBinding: %w", exportName, err)
	}
	return nil
}

// newClients creates dynamic and discovery clients from a rest.Config.
func newClients(cfg *rest.Config) (dynamic.Interface, discovery.DiscoveryInterface, error) {
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	discClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("creating discovery client: %w", err)
	}
	return dynClient, discClient, nil
}

// configForPath returns a rest.Config targeting the given kcp workspace path.
func configForPath(base *rest.Config, clusterPath string) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.Host = clusterURL(cfg.Host, clusterPath)
	return cfg
}

// waitForWorkspaceReady polls until a workspace has phase "Ready".
// Uses a 3-minute timeout to accommodate slower CI environments where kcp
// workspaces may take longer to become ready after initial deployment.
func waitForWorkspaceReady(ctx context.Context, client dynamic.Interface, name string) error {
	return wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		ws, err := client.Resource(workspaceGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		// A terminating workspace keeps reporting Ready until it is actually
		// gone, so phase alone would hand back a workspace whose RBAC is being
		// garbage-collected. Writing into it then fails as
		// "workspace access not permitted" — a permission error for what is
		// really a lifecycle race, and one that looks nothing like its cause.
		if ws.GetDeletionTimestamp() != nil {
			return false, nil
		}
		phase, _, _ := unstructured.NestedString(ws.Object, "status", "phase")
		return phase == "Ready", nil
	})
}

// toUnstructured converts a typed runtime.Object to an Unstructured object.
func toUnstructured(obj runtime.Object) (*unstructured.Unstructured, error) {
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: data}, nil
}
