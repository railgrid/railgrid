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

package management

import (
	"context"
	"fmt"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/workspaceseeds"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// The kinds managers write. Unlike the rest of this virtual workspace they
// are stored as they are served, in root:railgrid:system:management; the hub
// reconciles them (pkg/hub/controllers/management). Serving them here rather
// than handing managers that workspace keeps one rule for the whole of
// management: the callers of --management-users, and nobody through kcp RBAC.

var (
	systemWorkspacesResource = managementv1alpha1.Resource("systemworkspaces")
	workspaceSeedsResource   = managementv1alpha1.Resource("workspaceseeds")
)

func addManagementToScheme(scheme *runtime.Scheme) error {
	if err := managementv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	scheme.AddKnownTypes(schema.GroupVersion{Group: managementv1alpha1.GroupName, Version: runtime.APIVersionInternal},
		&managementv1alpha1.SystemWorkspace{}, &managementv1alpha1.SystemWorkspaceList{},
		&managementv1alpha1.WorkspaceSeed{}, &managementv1alpha1.WorkspaceSeedList{},
	)
	return nil
}

// served clears what the storing workspace adds and no manager wrote.
func served[T interface {
	runtime.Object
	metav1.Object
}](obj T) T {
	obj.SetManagedFields(nil)
	return obj
}

func conditionStatus(conditions []metav1.Condition, conditionType string) string {
	if c := meta.FindStatusCondition(conditions, conditionType); c != nil {
		return string(c.Status)
	}
	return ""
}

// systemWorkspaces serves the SystemWorkspaces. Addressed without a scope.
// Only the spec is a manager's to write: the hub reports the status.
func (h *Handler) systemWorkspaces() *resource.Storage {
	gr := systemWorkspacesResource
	return h.newStorage(gr, "systemworkspace",
		func() runtime.Object { return &managementv1alpha1.SystemWorkspace{} },
		func() runtime.Object { return &managementv1alpha1.SystemWorkspaceList{} },
		[]resource.Column{
			{Name: "Workspace", Value: func(o runtime.Object) string { return o.(*managementv1alpha1.SystemWorkspace).Status.WorkspacePath }},
			{Name: "Ready", Value: func(o runtime.Object) string {
				return conditionStatus(o.(*managementv1alpha1.SystemWorkspace).Status.Conditions, managementv1alpha1.ConditionReady)
			}},
		},
		resource.Operations{
			List: func(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				list, err := h.platform.SystemWorkspaces().List(ctx, metav1.ListOptions{})
				if err != nil {
					return nil, err
				}
				for i := range list.Items {
					served(&list.Items[i])
				}
				return list, nil
			},
			Get: func(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				sw, err := h.platform.SystemWorkspaces().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return served(sw), nil
			},
			Create: func(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				in := obj.(*managementv1alpha1.SystemWorkspace)
				// The name is a segment of the workspace's path.
				if problems := validation.IsDNS1123Label(in.Name); len(problems) > 0 {
					return nil, apierrors.NewBadRequest(fmt.Sprintf("metadata.name %q: %s", in.Name, problems[0]))
				}
				sw, err := h.platform.SystemWorkspaces().Create(ctx, &managementv1alpha1.SystemWorkspace{
					ObjectMeta: writableMeta(&in.ObjectMeta),
					Spec:       in.Spec,
				}, metav1.CreateOptions{})
				if err != nil {
					return nil, err
				}
				return served(sw), nil
			},
			Update: func(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				current, err := h.platform.SystemWorkspaces().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				desired, err := modify(served(current.DeepCopy()))
				if err != nil {
					return nil, err
				}
				in := desired.(*managementv1alpha1.SystemWorkspace)
				current.Labels, current.Annotations, current.Spec = in.Labels, in.Annotations, in.Spec
				current.ResourceVersion = in.ResourceVersion
				sw, err := h.platform.SystemWorkspaces().Update(ctx, current, metav1.UpdateOptions{})
				if err != nil {
					return nil, err
				}
				return served(sw), nil
			},
			Delete: func(ctx context.Context, req *resource.Request, name string) error {
				if err := requireNoScope(req, gr); err != nil {
					return err
				}
				// Deleting the workspace deletes its exports, and with them
				// the API and its objects in every workspace a seed bound.
				seeds, err := h.platform.WorkspaceSeeds().List(ctx, metav1.ListOptions{})
				if err != nil {
					return err
				}
				path := kcp.SystemServicePath(name)
				for i := range seeds.Items {
					if seedReferences(&seeds.Items[i].Spec, path) {
						return apierrors.NewConflict(gr, name, fmt.Errorf("WorkspaceSeed %s references %s; remove the reference first", seeds.Items[i].Name, path))
					}
				}
				return h.platform.SystemWorkspaces().Delete(ctx, name, metav1.DeleteOptions{})
			},
		})
}

// seedReferences reports whether spec names an export in the workspace path.
func seedReferences(spec *managementv1alpha1.WorkspaceSeedSpec, path string) bool {
	for i := range spec.Bindings {
		if spec.Bindings[i].Export.Path == path {
			return true
		}
	}
	for i := range spec.Objects {
		for _, ref := range spec.Objects[i].WhenBound {
			if ref.Path == path {
				return true
			}
		}
	}
	return false
}

// workspaceSeeds serves the WorkspaceSeeds. Addressed without a scope. A
// spec the hub would not apply is refused when written.
func (h *Handler) workspaceSeeds() *resource.Storage {
	gr := workspaceSeedsResource
	invalid := func(name string, err error) error {
		return apierrors.NewBadRequest(fmt.Sprintf("WorkspaceSeed %s: %s", name, err.Error()))
	}
	return h.newStorage(gr, "workspaceseed",
		func() runtime.Object { return &managementv1alpha1.WorkspaceSeed{} },
		func() runtime.Object { return &managementv1alpha1.WorkspaceSeedList{} },
		[]resource.Column{
			{Name: "Addons", Value: func(o runtime.Object) string {
				return strconv.Itoa(len(o.(*managementv1alpha1.WorkspaceSeed).Spec.Addons))
			}},
			{Name: "Bindings", Value: func(o runtime.Object) string {
				return strconv.Itoa(len(o.(*managementv1alpha1.WorkspaceSeed).Spec.Bindings))
			}},
			{Name: "Objects", Value: func(o runtime.Object) string {
				return strconv.Itoa(len(o.(*managementv1alpha1.WorkspaceSeed).Spec.Objects))
			}},
			{Name: "Accepted", Value: func(o runtime.Object) string {
				return conditionStatus(o.(*managementv1alpha1.WorkspaceSeed).Status.Conditions, managementv1alpha1.ConditionAccepted)
			}},
		},
		resource.Operations{
			List: func(ctx context.Context, req *resource.Request, _ *metainternalversion.ListOptions) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				list, err := h.platform.WorkspaceSeeds().List(ctx, metav1.ListOptions{})
				if err != nil {
					return nil, err
				}
				for i := range list.Items {
					served(&list.Items[i])
				}
				return list, nil
			},
			Get: func(ctx context.Context, req *resource.Request, name string) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				seed, err := h.platform.WorkspaceSeeds().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				return served(seed), nil
			},
			Create: func(ctx context.Context, req *resource.Request, obj runtime.Object) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				in := obj.(*managementv1alpha1.WorkspaceSeed)
				if err := workspaceseeds.Validate(&in.Spec); err != nil {
					return nil, invalid(in.Name, err)
				}
				if invalidAddons, err := workspaceseeds.ValidateAddons(ctx, &in.Spec, h.ops); err != nil {
					return nil, err
				} else if invalidAddons != nil {
					return nil, invalid(in.Name, invalidAddons)
				}
				if err := h.seedConflict(ctx, in.Name, &in.Spec); err != nil {
					return nil, err
				}
				seed, err := h.platform.WorkspaceSeeds().Create(ctx, &managementv1alpha1.WorkspaceSeed{
					ObjectMeta: writableMeta(&in.ObjectMeta),
					Spec:       in.Spec,
				}, metav1.CreateOptions{})
				if err != nil {
					return nil, err
				}
				return served(seed), nil
			},
			Update: func(ctx context.Context, req *resource.Request, name string, modify func(runtime.Object) (runtime.Object, error)) (runtime.Object, error) {
				if err := requireNoScope(req, gr); err != nil {
					return nil, err
				}
				current, err := h.platform.WorkspaceSeeds().Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}
				desired, err := modify(served(current.DeepCopy()))
				if err != nil {
					return nil, err
				}
				in := desired.(*managementv1alpha1.WorkspaceSeed)
				if current.Spec.InitialWorkspacesOnly != in.Spec.InitialWorkspacesOnly {
					return nil, invalid(name, fmt.Errorf("spec.initialWorkspacesOnly is immutable"))
				}
				if err := workspaceseeds.Validate(&in.Spec); err != nil {
					return nil, invalid(name, err)
				}
				if invalidAddons, err := workspaceseeds.ValidateAddons(ctx, &in.Spec, h.ops); err != nil {
					return nil, err
				} else if invalidAddons != nil {
					return nil, invalid(name, invalidAddons)
				}
				if err := h.seedConflict(ctx, name, &in.Spec); err != nil {
					return nil, err
				}
				current.Labels, current.Annotations, current.Spec = in.Labels, in.Annotations, in.Spec
				current.ResourceVersion = in.ResourceVersion
				seed, err := h.platform.WorkspaceSeeds().Update(ctx, current, metav1.UpdateOptions{})
				if err != nil {
					return nil, err
				}
				return served(seed), nil
			},
			Delete: func(ctx context.Context, req *resource.Request, name string) error {
				if err := requireNoScope(req, gr); err != nil {
					return err
				}
				return h.platform.WorkspaceSeeds().Delete(ctx, name, metav1.DeleteOptions{})
			},
		})
}

// seedConflict refuses a seed that declares a binding or an object another
// seed already does: what a seed made carries one seed's label, and taking it
// out of one would delete it for the other.
func (h *Handler) seedConflict(ctx context.Context, name string, spec *managementv1alpha1.WorkspaceSeedSpec) error {
	list, err := h.platform.WorkspaceSeeds().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	others := map[string]*managementv1alpha1.WorkspaceSeedSpec{}
	for i := range list.Items {
		if list.Items[i].Name != name && list.Items[i].DeletionTimestamp == nil {
			others[list.Items[i].Name] = &list.Items[i].Spec
		}
	}
	if err := workspaceseeds.Conflict(spec, others); err != nil {
		return apierrors.NewConflict(workspaceSeedsResource, name, err)
	}
	return nil
}

// writableMeta is the metadata a manager sets on a new object.
func writableMeta(in *metav1.ObjectMeta) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: in.Name, Labels: in.Labels, Annotations: in.Annotations}
}
