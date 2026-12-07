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

package edges

import (
	"context"
	"fmt"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

// Who is asking and whether they may use a verb was decided before the
// handler runs, by the add-on's server (sdk/virtualworkspace): a TokenReview
// and two SubjectAccessReviews in the workspace the verb is in. What is left
// here is what only edges knows: that the edge is there, and, for the MCP
// tools, which edges the caller may see and reach.

// edgeFor reads the edge a verb is on, as it is now. One that is not there,
// or is being deleted, is ErrDenied.
func edgeFor(ctx context.Context, reader client.Reader, req Request) (edgesv1alpha1.Connectable, error) {
	kind, ok := edgesv1alpha1.ConnectableFor(req.Resource)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not an edge kind", ErrDenied, req.Resource)
	}
	edge := kind.New()
	err := reader.Get(ctx, client.ObjectKey{Name: req.Name}, edge)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil, fmt.Errorf("%w: %s/%s: %w", ErrDenied, req.Resource, req.Name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("get %s/%s: %w", req.Resource, req.Name, err)
	}
	if edge.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("%w: %s/%s is being deleted", ErrDenied, req.Resource, req.Name)
	}
	return edge, nil
}

// mayGetEdge reports whether the caller may see one edge: get on the object,
// which is what every verb on it requires too.
func (p *Server) mayGetEdge(ctx context.Context, cluster string, caller user.Info, kind edgesv1alpha1.ConnectableKind, name string) (bool, error) {
	return p.reviewer.Allowed(ctx, cluster, caller, authorizationv1.ResourceAttributes{
		Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Name: name, Verb: "get",
	})
}

// mayUseVerb reports whether the caller may use verb on one edge, as kubectl
// through it would need to: get on {resource}/{verb}.
func (p *Server) mayUseVerb(ctx context.Context, cluster string, caller user.Info, kind edgesv1alpha1.ConnectableKind, name, verb string) (bool, error) {
	return p.reviewer.Allowed(ctx, cluster, caller, authorizationv1.ResourceAttributes{
		Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Subresource: verb, Name: name, Verb: "get",
	})
}
