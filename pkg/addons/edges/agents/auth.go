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

package agents

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

// isJWT reports whether token has the shape of a JWT. An agent presents one of
// two things: its edge's join token, which is opaque random text, or the token
// of its edge's ServiceAccount, which is a JWT. Nothing is trusted on the
// strength of this: it only picks which of the two checks runs, and kcp
// verifies the token.
func isJWT(token string) bool {
	return strings.Count(token, ".") == 2
}

// authorize decides whether the bearer of token may use verb on one object,
// the way any server that delegates to a kube API does: a TokenReview says
// who the token is, a SubjectAccessReview says whether they may. Both are
// created in the workspace the object is in.
//
// An agent's token is a ServiceAccount of that workspace, so that is where it
// authenticates.
func authorize(ctx context.Context, workspace client.Client, token, verb, group, version, resource, subresource, name string) error {
	review := &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}
	if err := workspace.Create(ctx, review); err != nil {
		return fmt.Errorf("token review: %w", err)
	}
	if !review.Status.Authenticated {
		return fmt.Errorf("token not authenticated")
	}
	extra := map[string]authorizationv1.ExtraValue{}
	for key, values := range review.Status.User.Extra {
		extra[key] = authorizationv1.ExtraValue(values)
	}
	access := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User:   review.Status.User.Username,
			UID:    review.Status.User.UID,
			Groups: review.Status.User.Groups,
			Extra:  extra,
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb: verb, Group: group, Version: version, Resource: resource, Subresource: subresource, Name: name,
			},
		},
	}
	if err := workspace.Create(ctx, access); err != nil {
		return fmt.Errorf("subject access review: %w", err)
	}
	if !access.Status.Allowed {
		return fmt.Errorf("access denied: %s", access.Status.Reason)
	}
	return nil
}

// authorizeByIssuedToken checks the token an enrolled agent reconnects with:
// kcp reviews it in the edge's workspace, and its identity has to be allowed
// "create" on {resource}/proxy for this edge. Only the edge's own identity is
// (see controllers/identity), and it stops existing when the edge does.
func (p *Server) authorizeByIssuedToken(ctx context.Context, gvr schema.GroupVersionResource, cluster, name, token string) error {
	_, workspace, err := p.workspace(ctx, cluster)
	if err != nil {
		return err
	}
	return authorize(ctx, workspace, token, "create", gvr.Group, gvr.Version, gvr.Resource, Verb, name)
}

// authorizeByJoinToken checks a join token against the edge it is presented
// for: against status.joinToken, and once that has been cleared against
// status.joinTokenHash.
//
// The hash is what lets an agent that lost its credential enrol again with
// the join token it still has, without the token going back into status.
// Rotation (AnnotationRegenerateJoinToken) replaces the hash and so still
// invalidates the old token.
func (p *Server) authorizeByJoinToken(ctx context.Context, kind edgesv1alpha1.ConnectableKind, token, cluster, name string) error {
	if token == "" {
		return fmt.Errorf("empty token")
	}
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return err
	}
	edge := kind.New()
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, edge); err != nil {
		return fmt.Errorf("getting %s %s/%s: %w", kind.GVR.Resource, cluster, name, err)
	}
	status := edge.GetConnectionStatus()
	if err := matchJoinToken(status.JoinToken, status.JoinTokenHash, token); err != nil {
		return fmt.Errorf("%s %s/%s: %w", kind.GVR.Resource, cluster, name, err)
	}
	return nil
}

// matchJoinToken decides whether presented is this edge's bootstrap token.
//
// Before registration the plaintext is in status and is compared directly.
// After registration it has been cleared and only the digest remains, so the
// same token still authenticates — that is what lets an agent whose durable
// credential expired while it was offline enroll again by itself. Both
// comparisons are constant-time.
func matchJoinToken(joinToken, joinTokenHash, presented string) error {
	switch {
	case joinToken != "":
		if subtle.ConstantTimeCompare([]byte(presented), []byte(joinToken)) != 1 {
			return errors.New("join token mismatch")
		}
		return nil
	case joinTokenHash != "":
		if subtle.ConstantTimeCompare([]byte(edgesv1alpha1.HashJoinToken(presented)), []byte(joinTokenHash)) != 1 {
			return errors.New("join token mismatch")
		}
		return nil
	default:
		return errors.New("has no join token set")
	}
}
