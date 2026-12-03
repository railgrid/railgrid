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

package tenancy

import (
	"context"

	"k8s.io/apimachinery/pkg/api/meta"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/registry/rest"
)

// operations is what one resource implements. Each function receives the
// resolved caller and is responsible for deciding whether they may do it. A
// nil function means the resource does not support that verb.
type operations struct {
	list   func(ctx context.Context, req *request, options *metainternalversion.ListOptions) (runtime.Object, error)
	get    func(ctx context.Context, req *request, name string) (runtime.Object, error)
	create func(ctx context.Context, req *request, obj runtime.Object) (runtime.Object, error)
	// update receives modify, which turns the object as currently served
	// into what the client asked for (a full update or a patch applied).
	update func(ctx context.Context, req *request, name string, modify func(current runtime.Object) (runtime.Object, error)) (runtime.Object, error)
	delete func(ctx context.Context, req *request, name string) error
}

// storage adapts operations to the API server's REST storage interfaces. The
// objects are never persisted by it: every operation reads and writes the
// real state (kcp workspaces, Memberships, the tenancy objects) directly.
type storage struct {
	mgr      *Manager
	resource schema.GroupResource
	singular string
	newObj   func() runtime.Object
	newList  func() runtime.Object
	columns  []column
	ops      operations
}

// column is one column of the table kubectl prints for a resource.
type column struct {
	name  string
	value func(obj runtime.Object) string
}

var (
	_ rest.Storage              = &storage{}
	_ rest.Scoper               = &storage{}
	_ rest.SingularNameProvider = &storage{}
	_ rest.Getter               = &storage{}
	_ rest.Lister               = &storage{}
	_ rest.Creater              = &storage{} //nolint:misspell // the interface is spelled that way
	_ rest.Updater              = &storage{}
	_ rest.GracefulDeleter      = &storage{}
	_ rest.TableConvertor       = &storage{}
)

func (m *Manager) newStorage(resource schema.GroupResource, singular string, newObj, newList func() runtime.Object, columns []column, ops operations) *storage {
	return &storage{
		mgr:      m,
		resource: resource,
		singular: singular,
		newObj:   newObj,
		newList:  newList,
		columns:  columns,
		ops:      ops,
	}
}

func (s *storage) New() runtime.Object     { return s.newObj() }
func (s *storage) NewList() runtime.Object { return s.newList() }
func (s *storage) Destroy()                {}
func (s *storage) NamespaceScoped() bool   { return false }
func (s *storage) GetSingularName() string { return s.singular }

func (s *storage) unsupported(verb string) error {
	return apierrors.NewMethodNotSupported(s.resource, verb)
}

func (s *storage) List(ctx context.Context, options *metainternalversion.ListOptions) (runtime.Object, error) {
	if s.ops.list == nil {
		return nil, s.unsupported("list")
	}
	req, err := s.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ops.list(ctx, req, options)
}

func (s *storage) Get(ctx context.Context, name string, _ *metav1.GetOptions) (runtime.Object, error) {
	if s.ops.get == nil {
		return nil, s.unsupported("get")
	}
	req, err := s.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ops.get(ctx, req, name)
}

func (s *storage) Create(ctx context.Context, obj runtime.Object, createValidation rest.ValidateObjectFunc, _ *metav1.CreateOptions) (runtime.Object, error) {
	if s.ops.create == nil {
		return nil, s.unsupported("create")
	}
	req, err := s.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	if createValidation != nil {
		if err := createValidation(ctx, obj); err != nil {
			return nil, err
		}
	}
	return s.ops.create(ctx, req, obj)
}

func (s *storage) Update(ctx context.Context, name string, objInfo rest.UpdatedObjectInfo, _ rest.ValidateObjectFunc, updateValidation rest.ValidateObjectUpdateFunc, _ bool, _ *metav1.UpdateOptions) (runtime.Object, bool, error) {
	if s.ops.update == nil {
		return nil, false, s.unsupported("update")
	}
	req, err := s.mgr.begin(ctx)
	if err != nil {
		return nil, false, err
	}
	updated, err := s.ops.update(ctx, req, name, func(current runtime.Object) (runtime.Object, error) {
		desired, err := objInfo.UpdatedObject(ctx, current)
		if err != nil {
			return nil, err
		}
		if updateValidation != nil {
			if err := updateValidation(ctx, desired, current); err != nil {
				return nil, err
			}
		}
		return desired, nil
	})
	return updated, false, err
}

func (s *storage) Delete(ctx context.Context, name string, _ rest.ValidateObjectFunc, _ *metav1.DeleteOptions) (runtime.Object, bool, error) {
	if s.ops.delete == nil {
		return nil, false, s.unsupported("delete")
	}
	req, err := s.mgr.begin(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := s.ops.delete(ctx, req, name); err != nil {
		return nil, false, err
	}
	return &metav1.Status{Status: metav1.StatusSuccess}, true, nil
}

// ConvertToTable renders the resource's columns for kubectl.
func (s *storage) ConvertToTable(_ context.Context, object runtime.Object, _ runtime.Object) (*metav1.Table, error) {
	table := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name", Type: "string", Format: "name"}}}
	for _, c := range s.columns {
		table.ColumnDefinitions = append(table.ColumnDefinitions, metav1.TableColumnDefinition{Name: c.name, Type: "string"})
	}
	addRow := func(obj runtime.Object) error {
		accessor, err := meta.Accessor(obj)
		if err != nil {
			return err
		}
		cells := []interface{}{accessor.GetName()}
		for _, c := range s.columns {
			cells = append(cells, c.value(obj))
		}
		table.Rows = append(table.Rows, metav1.TableRow{Cells: cells, Object: runtime.RawExtension{Object: obj}})
		return nil
	}
	if meta.IsListType(object) {
		if list, err := meta.ListAccessor(object); err == nil {
			table.ResourceVersion, table.Continue = list.GetResourceVersion(), list.GetContinue()
		}
		return table, meta.EachListItem(object, addRow)
	}
	return table, addRow(object)
}
