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

package controllers

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// ProjectUses is what a Project's ServiceAccount is granted (workloadidentity
// Options.Uses): `use` on the Models its assistant's turns run on, by name:
// the one assigned to it (status.model, Readiness), which a session that
// picks none runs on, and every Model one of the Project's Sessions picks
// (SessionModelAnnotation). A session may pick any Model of the workspace;
// granting the ones picked, as they are picked, keeps the role to what the
// Project uses. Skills are read by the add-on, never used by the identity,
// and are not here.
func ProjectUses(ctx context.Context, c client.Reader, owner workloadidentity.Owner) ([]workloadidentity.Grant, error) {
	project, ok := owner.(*appsv1alpha1.Project)
	if !ok {
		return nil, fmt.Errorf("%T is not a Project", owner)
	}
	models := []string{project.Status.Model}
	sessions := &appsv1alpha1.SessionList{}
	if err := c.List(ctx, sessions); err != nil {
		return nil, fmt.Errorf("listing Sessions: %w", err)
	}
	for i := range sessions.Items {
		if s := &sessions.Items[i]; sessionOf(s, project) {
			models = append(models, s.Annotations[appsv1alpha1.SessionModelAnnotation])
		}
	}
	grants := []workloadidentity.Grant{
		{Group: "ai.railgrid.ai", Resource: "models", Verbs: []string{"use"}, Names: models},
		// A turn offers the tools of the add-ons bound in the workspace.
		workloadidentity.FindAddons,
		// The action catalog is read as the project: the verbs the bound
		// add-ons serve are listed in the workspace's tools role.
		integrations.ReadCatalog,
	}
	// The actions a person approved on the project's integrations, each on
	// its object by name (utils/integrations.Grants).
	return append(grants, integrations.Grants(project)...), nil
}

// sessionOf reports whether s is a conversation of this incarnation of p.
func sessionOf(s *appsv1alpha1.Session, p *appsv1alpha1.Project) bool {
	if s.Spec.ProjectRef != p.Name || s.DeletionTimestamp != nil {
		return false
	}
	for _, ref := range s.OwnerReferences {
		if ref.Kind == "Project" && ref.UID != p.UID {
			return false
		}
	}
	return true
}

// projectUsesWatches are the kinds ProjectUses and Readiness read besides
// the Project: a Session reconciles its Project, the Studio every Project of
// its workspace.
var projectUsesWatches = []workloadidentity.Watch{
	{Object: &appsv1alpha1.Session{}, Handler: mchandler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
		s, ok := obj.(*appsv1alpha1.Session)
		if !ok || s.Spec.ProjectRef == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Name: s.Spec.ProjectRef}}}
	})},
	{Object: &appsv1alpha1.Studio{}, Handler: everyProject},
}

// everyProject enqueues every Project of the workspace the event is in.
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
