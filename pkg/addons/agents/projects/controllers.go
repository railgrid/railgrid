// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package projects

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
	developmentcontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/project"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/sourceworkspace"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/studio"
	thumbnailcontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

var apiExportGVR = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apiexports"}

// ControllerOptions configures the Project and Studio reconcilers registered on
// the agents controller manager.
type ControllerOptions struct {
	Files              *workspace.FileStore
	Git                workspace.GitWorkspace
	Store              store.Store
	ActionsExternalURL string
	ActionsCABundle    string
	Development        developmentcontroller.Syncer
	Thumbnails         thumbnailcontroller.Refresher
	Backends           backend.Backends
	HasInfra           bool
	HasCode            bool
}

// Capabilities checks the published agents APIExport in its own workspace to
// determine whether optional infrastructure.railgrid.ai and code.railgrid.ai
// claims are present on the platform.
func Capabilities(ctx context.Context, config *rest.Config, exportName string) (hasInfra, hasCode bool, err error) {
	cl, err := dynamic.NewForConfig(config)
	if err != nil {
		return false, false, err
	}
	export, err := cl.Resource(apiExportGVR).Get(ctx, exportName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, false, nil
		}
		return false, false, err
	}
	claims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return false, false, err
	}
	return CapabilitiesFromClaims(claims)
}

// CapabilitiesFromClaims inspects permissionClaim entries from an APIExport to
// detect whether infrastructure.railgrid.ai and code.railgrid.ai are claimed.
func CapabilitiesFromClaims(claims []any) (hasInfra, hasCode bool, err error) {
	for _, raw := range claims {
		claim, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		group, _ := claim["group"].(string)
		switch group {
		case "infrastructure.railgrid.ai":
			hasInfra = true
		case "code.railgrid.ai":
			hasCode = true
		}
	}
	return hasInfra, hasCode, nil
}

// ProjectUses is what a Project's ServiceAccount is granted: `use` on its
// assigned Model, FindAddons, ReadCatalog, and any approved integration Grants.
func ProjectUses(_ context.Context, _ client.Reader, owner workloadidentity.Owner) ([]workloadidentity.Grant, error) {
	p, ok := owner.(*appsv1alpha1.Project)
	if !ok {
		return nil, fmt.Errorf("%T is not a Project", owner)
	}
	grants := []workloadidentity.Grant{
		{Group: "ai.railgrid.ai", Resource: "models", Verbs: []string{"use"}, Names: []string{p.Status.Model}},
		workloadidentity.FindAddons,
		integrations.ReadCatalog,
	}
	return append(grants, integrations.Grants(p)...), nil
}

var projectUsesWatches = []workloadidentity.Watch{
	{Object: &appsv1alpha1.Studio{}, Handler: everyProject},
}

func everyProject(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		projects := &appsv1alpha1.ProjectList{}
		if err := cl.GetClient().List(ctx, projects); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(projects.Items))
		for i := range projects.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Name: projects.Items[i].Name}})
		}
		return out
	}), name)
}

// SetupControllers registers the folded Project, Studio, Readiness, Development,
// Thumbnail, and workload-identity reconcilers on mgr.
func SetupControllers(mgr mcmanager.Manager, opts ControllerOptions) error {
	identities := workloadidentity.NewIdentities(mgr, ProjectIdentityPrefix)
	if err := workloadidentity.Setup(mgr, workloadidentity.Options{
		Owner:     &appsv1alpha1.Project{},
		AddonName: agentsv1alpha1.Owner,
		Prefix:    ProjectIdentityPrefix,
		Uses:      ProjectUses,
		Watches:   projectUsesWatches,
	}); err != nil {
		return fmt.Errorf("project workload identity: %w", err)
	}
	git := opts.Git
	if git == nil && opts.Files != nil && opts.Files.Root() != "" {
		git = workspace.NewGitFileStore(opts.Files.Root())
	}
	controllers := map[string]func(mcmanager.Manager) error{
		"project": (&project.Reconciler{
			Files:                         opts.Files,
			History:                       git,
			SourceWorkspaceOwnsPublishing: git != nil,
			Store:                         opts.Store,
			Tokens:                        identities,
			ActionsExternalURL:            opts.ActionsExternalURL,
			ActionsCABundle:               opts.ActionsCABundle,
			SkipInfraWatch:                !opts.HasInfra,
			SkipCodeWatch:                 !opts.HasCode,
		}).SetupWithManager,
		"sourceworkspace": (&sourceworkspace.Reconciler{
			Git:           git,
			Files:         opts.Files,
			SkipCodeWatch: !opts.HasCode,
		}).SetupWithManager,
		"studio": (&studio.Reconciler{
			SkipInfraWatch: !opts.HasInfra,
			Backends:       opts.Backends,
		}).SetupWithManager,
		"project-readiness": (&Readiness{
			Permissions: identities,
		}).SetupWithManager,
	}
	if opts.HasInfra {
		controllers["development"] = (&developmentcontroller.Reconciler{
			Syncer: opts.Development,
		}).SetupWithManager
		controllers["thumbnail"] = (&thumbnailcontroller.Reconciler{
			Thumbnails: opts.Thumbnails,
		}).SetupWithManager
	}
	for name, setup := range controllers {
		if err := setup(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}
	return nil
}
