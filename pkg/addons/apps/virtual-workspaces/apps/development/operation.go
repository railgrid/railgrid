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

package development

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

var errOperationTargetChanged = errors.New("project changed while the runtime operation was waiting; reload and retry")

// Scope is one project incarnation in one workspace.
type Scope struct {
	Cluster             string
	Project             string
	ProjectUID          types.UID
	SourceWorkspaceName string
	SourceWorkspaceUID  string
}

type operationKey struct {
	Cluster    string
	Project    string
	ProjectUID types.UID
}

func scopeOf(cluster string, p *appsv1alpha1.Project) Scope {
	return Scope{Cluster: cluster, Project: p.Name, ProjectUID: p.UID}
}

// operations serializes the runtime operations (a sync, a restart) on one
// project, so two of them never interleave their writes to the sandbox. There
// is one, processOperations, shared by every part of the process that
// reaches a sandbox: the development reconciler's Syncer, the restart verb
// and the assistant's runtime tools. The sync itself is the reconciler's
// only (sync-development asks it, and waits). It is a mutual exclusion, not
// a record: the add-on runs as one replica (its working copies are one
// volume, pkg/operator/catalog), and what a sync did is the Project's
// status.development.
type operations struct {
	mu  sync.Mutex
	ops map[operationKey]*operation
}

// processOperations is the process's one operations.
var processOperations = &operations{}

type operation struct {
	token      chan struct{}
	references int
}

// acquire waits for the project's operation token until ctx ends, and
// returns its release.
func (o *operations) acquire(ctx context.Context, scope Scope) (func(), error) {
	key := operationKey{Cluster: scope.Cluster, Project: scope.Project, ProjectUID: scope.ProjectUID}
	o.mu.Lock()
	if o.ops == nil {
		o.ops = map[operationKey]*operation{}
	}
	op := o.ops[key]
	if op == nil {
		op = &operation{token: make(chan struct{}, 1)}
		o.ops[key] = op
	}
	op.references++
	o.mu.Unlock()
	drop := func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		op.references--
		if op.references == 0 {
			delete(o.ops, key)
		}
	}
	select {
	case op.token <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-op.token
			drop()
			return nil, err
		}
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() { once.Do(func() { <-op.token; drop() }) }, nil
}

// refreshProject reads the Project again and checks its UID, so an operation
// that waited never acts on a Project deleted and created again under the
// same name, or on one being deleted.
func refreshProject(ctx context.Context, reader client.Reader, expected *appsv1alpha1.Project) (*appsv1alpha1.Project, error) {
	if expected == nil || expected.Name == "" || expected.UID == "" {
		return nil, fmt.Errorf("%w: project name and UID are required", errOperationTargetChanged)
	}
	current := &appsv1alpha1.Project{}
	if err := reader.Get(ctx, client.ObjectKey{Name: expected.Name}, current); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: project %q no longer exists: %v", errOperationTargetChanged, expected.Name, err)
		}
		return nil, err
	}
	if current.UID != expected.UID {
		return nil, fmt.Errorf("%w: project %q was replaced", errOperationTargetChanged, expected.Name)
	}
	if current.DeletionTimestamp != nil {
		return nil, fmt.Errorf("%w: project %q is being deleted", errOperationTargetChanged, expected.Name)
	}
	return current, nil
}

func operationConflict() *verbs.Error {
	return verbs.Errorf(http.StatusConflict, "Conflict", "The project changed while this operation was waiting. Reload the project and retry.")
}
