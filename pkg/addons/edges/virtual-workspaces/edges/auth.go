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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// A verb reaches the add-on on an address others may reach too, so nothing
// about a request is believed because of where it came from. The add-on asks
// kcp, the way any server that delegates to a kube API does:
//
//   - who the bearer is: a TokenReview in the workspace the verb is in;
//   - whether they may: a SubjectAccessReview there, for the verb itself and
//     for reading the object it is on.
//
// kcp forwards a caller's own bearer when they have one, and the request is
// then theirs whoever relayed it. When it has none to forward (a browser
// hands its token over as a WebSocket subprotocol, which kcp consumes) kcp
// presents its own credential and names the caller in X-Remote-User,
// X-Remote-Group and X-Remote-Extra-*. Those headers are believed from kcp
// and from nobody else.

const (
	// vouchingGroup is the group whose members may say who a request is
	// from: kcp itself. Its members may do anything in any workspace, so
	// speaking for someone else adds nothing to what they hold.
	vouchingGroup = user.SystemPrivilegedGroup
	// reviewTTL is how long an answer from kcp is reused. Traffic through a
	// verb is many requests from one caller, and each would otherwise cost
	// three round trips to kcp.
	reviewTTL = 10 * time.Second
)

// reviews remembers kcp's recent answers.
type reviews struct {
	tokens  *utilcache.LRUExpireCache
	allowed *utilcache.LRUExpireCache
}

func newReviews() *reviews {
	return &reviews{tokens: utilcache.NewLRUExpireCache(4096), allowed: utilcache.NewLRUExpireCache(4096)}
}

// authenticate is who a request is from, and takes what said so off the
// request: neither the caller's credential nor their name crosses a tunnel.
func (p *Server) authenticate(r *http.Request, workspace client.Client, cluster string) (user.Info, error) {
	token := tunnel.BearerToken(r)
	// Caller reads the X-Remote-* headers and removes them, with
	// Authorization, whether or not they end up believed.
	claimed, _ := Caller(r)
	if token == "" {
		return nil, ErrNoCaller
	}
	presenter, err := p.reviewToken(r.Context(), workspace, cluster, token)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(presenter.GetGroups(), vouchingGroup) {
		return presenter, nil
	}
	if claimed == nil {
		return nil, fmt.Errorf("%w: kcp forwarded a request without naming its caller", ErrNoCaller)
	}
	return claimed, nil
}

// reviewToken asks kcp who a bearer is, in one workspace.
func (p *Server) reviewToken(ctx context.Context, workspace client.Client, cluster, token string) (user.Info, error) {
	sum := sha256.Sum256([]byte(cluster + "\x00" + token))
	key := hex.EncodeToString(sum[:])
	if cached, ok := p.reviews.tokens.Get(key); ok {
		return cached.(user.Info), nil
	}
	review := &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}
	if err := workspace.Create(ctx, review); err != nil {
		return nil, fmt.Errorf("token review: %w", err)
	}
	if !review.Status.Authenticated || review.Status.User.Username == "" {
		return nil, ErrNoCaller
	}
	extra := map[string][]string{}
	for name, values := range review.Status.User.Extra {
		extra[name] = values
	}
	who := &user.DefaultInfo{
		Name: review.Status.User.Username, UID: review.Status.User.UID, Groups: review.Status.User.Groups, Extra: extra,
	}
	p.reviews.tokens.Add(key, user.Info(who), reviewTTL)
	return who, nil
}

// authorize decides whether the caller may use a verb on an object, and may
// see the object. Every refusal is ErrDenied, answered the same as an object
// that is not there.
//
// verb is the Kubernetes verb of the request ("get", "create", ...): what
// RBAC grants on {resource}/{verb}. kcp checks the same before it forwards.
// It is checked again here because not every request comes through kcp.
func (p *Server) authorize(ctx context.Context, reader client.Reader, workspace client.Client, caller user.Info, kubeVerb string, req Request) error {
	kind, ok := edgesv1alpha1.ConnectableFor(req.Resource)
	if !ok {
		return fmt.Errorf("%w: %s is not an edge kind", ErrDenied, req.Resource)
	}
	for _, attrs := range []authorizationv1.ResourceAttributes{
		{Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Subresource: req.Verb, Name: req.Name, Verb: kubeVerb},
		{Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Name: req.Name, Verb: "get"},
	} {
		allowed, err := p.reviewAccess(ctx, workspace, req.ClusterID, caller, attrs)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("%w: %s cannot %s %s/%s %s", ErrDenied, caller.GetName(), attrs.Verb, attrs.Resource, attrs.Subresource, req.Name)
		}
	}
	edge := kind.New()
	err := reader.Get(ctx, client.ObjectKey{Name: req.Name}, edge)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return fmt.Errorf("%w: %s/%s: %w", ErrDenied, req.Resource, req.Name, err)
	}
	if err != nil {
		return fmt.Errorf("get %s/%s: %w", req.Resource, req.Name, err)
	}
	if edge.GetDeletionTimestamp() != nil {
		return fmt.Errorf("%w: %s/%s is being deleted", ErrDenied, req.Resource, req.Name)
	}
	return nil
}

// authorizeResource decides whether the caller may use a workspace resource:
// what RBAC grants on the resource itself for the request's Kubernetes verb,
// which is what kcp checks before it forwards. Every refusal is ErrDenied.
func (p *Server) authorizeResource(ctx context.Context, workspace client.Client, caller user.Info, kubeVerb string, req Request) error {
	attrs := authorizationv1.ResourceAttributes{
		Group: edgesv1alpha1.GroupName, Version: edgesv1alpha1.Version, Resource: req.Resource, Verb: kubeVerb,
	}
	allowed, err := p.reviewAccess(ctx, workspace, req.ClusterID, caller, attrs)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: %s cannot %s %s", ErrDenied, caller.GetName(), kubeVerb, req.Resource)
	}
	return nil
}

// mayGetEdge reports whether the caller may see one edge: get on the object,
// which is what every verb on it requires too.
func (p *Server) mayGetEdge(ctx context.Context, workspace client.Client, cluster string, caller user.Info, kind edgesv1alpha1.ConnectableKind, name string) (bool, error) {
	return p.reviewAccess(ctx, workspace, cluster, caller, authorizationv1.ResourceAttributes{
		Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Name: name, Verb: "get",
	})
}

// mayUseVerb reports whether the caller may use verb on one edge, as kubectl
// through it would need to: get on {resource}/{verb}.
func (p *Server) mayUseVerb(ctx context.Context, workspace client.Client, cluster string, caller user.Info, kind edgesv1alpha1.ConnectableKind, name, verb string) (bool, error) {
	return p.reviewAccess(ctx, workspace, cluster, caller, authorizationv1.ResourceAttributes{
		Group: kind.GVR.Group, Version: kind.GVR.Version, Resource: kind.GVR.Resource, Subresource: verb, Name: name, Verb: "get",
	})
}

// reviewAccess asks kcp whether a subject may do one thing, in one workspace.
func (p *Server) reviewAccess(ctx context.Context, workspace client.Client, cluster string, caller user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	extra := map[string]authorizationv1.ExtraValue{}
	for name, values := range caller.GetExtra() {
		extra[name] = values
	}
	spec := authorizationv1.SubjectAccessReviewSpec{
		User: caller.GetName(), UID: caller.GetUID(), Groups: caller.GetGroups(), Extra: extra, ResourceAttributes: &attrs,
	}
	sum := sha256.Sum256([]byte(cluster + "\x00" + spec.String()))
	key := hex.EncodeToString(sum[:])
	if cached, ok := p.reviews.allowed.Get(key); ok {
		return cached.(bool), nil
	}
	review := &authorizationv1.SubjectAccessReview{Spec: spec}
	if err := workspace.Create(ctx, review); err != nil {
		return false, fmt.Errorf("access review for %s: %w", caller.GetName(), err)
	}
	p.reviews.allowed.Add(key, review.Status.Allowed, reviewTTL)
	return review.Status.Allowed, nil
}

// kubeVerb is the Kubernetes verb of a request for a named object's
// subresource, as kcp derives it from the HTTP method.
func kubeVerb(r *http.Request) string {
	switch strings.ToUpper(r.Method) {
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	case http.MethodPatch:
		return "patch"
	case http.MethodDelete:
		return "delete"
	default:
		return "get"
	}
}
