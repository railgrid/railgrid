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

package resource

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

// Operations is what one resource implements. Each function receives the
// resolved caller and is responsible for deciding whether they may do it. A
// nil function means the resource does not support that verb.
type Operations struct {
	List   func(ctx context.Context, req *Request, options *metainternalversion.ListOptions) (runtime.Object, error)
	Get    func(ctx context.Context, req *Request, name string) (runtime.Object, error)
	Create func(ctx context.Context, req *Request, obj runtime.Object) (runtime.Object, error)
	// Update receives modify, which turns the object as currently served
	// into what the client asked for (a full update or a patch applied).
	Update func(ctx context.Context, req *Request, name string, modify func(current runtime.Object) (runtime.Object, error)) (runtime.Object, error)
	Delete func(ctx context.Context, req *Request, name string) error
}

// Storage adapts Operations to the API server's REST storage interfaces. The
// objects are never persisted by it: every operation reads and writes the
// real state directly.
type Storage struct {
	begin    func(ctx context.Context) (*Request, error)
	resource schema.GroupResource
	singular string
	newObj   func() runtime.Object
	newList  func() runtime.Object
	columns  []Column
	ops      Operations
}

// Column is one column of the table kubectl prints for a resource.
type Column struct {
	Name  string
	Value func(obj runtime.Object) string
}

var (
	_ rest.Storage              = &Storage{}
	_ rest.Scoper               = &Storage{}
	_ rest.SingularNameProvider = &Storage{}
	_ rest.Getter               = &Storage{}
	_ rest.Lister               = &Storage{}
	_ rest.Creater              = &Storage{} //nolint:misspell // the interface is spelled that way
	_ rest.Updater              = &Storage{}
	_ rest.GracefulDeleter      = &Storage{}
	_ rest.TableConvertor       = &Storage{}
)

// NewStorage returns the storage of one resource. begin resolves the caller
// of each request (see Begin).
func NewStorage(begin func(ctx context.Context) (*Request, error), resource schema.GroupResource, singular string, newObj, newList func() runtime.Object, columns []Column, ops Operations) *Storage {
	return &Storage{
		begin:    begin,
		resource: resource,
		singular: singular,
		newObj:   newObj,
		newList:  newList,
		columns:  columns,
		ops:      ops,
	}
}

func (s *Storage) New() runtime.Object     { return s.newObj() }
func (s *Storage) NewList() runtime.Object { return s.newList() }
func (s *Storage) Destroy()                {}
func (s *Storage) NamespaceScoped() bool   { return false }
func (s *Storage) GetSingularName() string { return s.singular }

func (s *Storage) unsupported(verb string) error {
	return apierrors.NewMethodNotSupported(s.resource, verb)
}

func (s *Storage) List(ctx context.Context, options *metainternalversion.ListOptions) (runtime.Object, error) {
	if s.ops.List == nil {
		return nil, s.unsupported("list")
	}
	req, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ops.List(WithRequestCaller(ctx, req), req, options)
}

func (s *Storage) Get(ctx context.Context, name string, _ *metav1.GetOptions) (runtime.Object, error) {
	if s.ops.Get == nil {
		return nil, s.unsupported("get")
	}
	req, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ops.Get(WithRequestCaller(ctx, req), req, name)
}

func (s *Storage) Create(ctx context.Context, obj runtime.Object, createValidation rest.ValidateObjectFunc, _ *metav1.CreateOptions) (runtime.Object, error) {
	if s.ops.Create == nil {
		return nil, s.unsupported("create")
	}
	req, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	ctx = WithRequestCaller(ctx, req)
	if createValidation != nil {
		if err := createValidation(ctx, obj); err != nil {
			return nil, err
		}
	}
	return s.ops.Create(ctx, req, obj)
}

func (s *Storage) Update(ctx context.Context, name string, objInfo rest.UpdatedObjectInfo, _ rest.ValidateObjectFunc, updateValidation rest.ValidateObjectUpdateFunc, _ bool, _ *metav1.UpdateOptions) (runtime.Object, bool, error) {
	if s.ops.Update == nil {
		return nil, false, s.unsupported("update")
	}
	req, err := s.begin(ctx)
	if err != nil {
		return nil, false, err
	}
	ctx = WithRequestCaller(ctx, req)
	updated, err := s.ops.Update(ctx, req, name, func(current runtime.Object) (runtime.Object, error) {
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

func (s *Storage) Delete(ctx context.Context, name string, _ rest.ValidateObjectFunc, _ *metav1.DeleteOptions) (runtime.Object, bool, error) {
	if s.ops.Delete == nil {
		return nil, false, s.unsupported("delete")
	}
	req, err := s.begin(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := s.ops.Delete(WithRequestCaller(ctx, req), req, name); err != nil {
		return nil, false, err
	}
	return &metav1.Status{Status: metav1.StatusSuccess}, true, nil
}

// ConvertToTable renders the resource's columns for kubectl.
func (s *Storage) ConvertToTable(_ context.Context, object runtime.Object, _ runtime.Object) (*metav1.Table, error) {
	table := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name", Type: "string", Format: "name"}}}
	for _, c := range s.columns {
		table.ColumnDefinitions = append(table.ColumnDefinitions, metav1.TableColumnDefinition{Name: c.Name, Type: "string"})
	}
	addRow := func(obj runtime.Object) error {
		accessor, err := meta.Accessor(obj)
		if err != nil {
			return err
		}
		cells := []interface{}{accessor.GetName()}
		for _, c := range s.columns {
			cells = append(cells, c.Value(obj))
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
