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

package virtualworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// Reviews creates review objects in one workspace, as the add-on: through
// its APIExport's virtual workspace, which serves the two built-in review
// APIs to an export that claims them. Create fills in the review's status.
type Reviews interface {
	TokenReview(ctx context.Context, cluster string, review *authenticationv1.TokenReview) error
	SubjectAccessReview(ctx context.Context, cluster string, review *authorizationv1.SubjectAccessReview) error
}

// ErrNoCaller is a request that does not say who asked, or whose bearer kcp
// does not know.
var ErrNoCaller = errors.New("no caller identity on the request")

// reviewTTL is how long an answer from kcp is reused. Traffic through a verb
// is many requests from one caller, and each would otherwise cost round trips
// to kcp.
const (
	reviewTTL         = 10 * time.Second
	reviewCallTimeout = 10 * time.Second
)

type inflightAllowed struct {
	done    chan struct{}
	allowed bool
	err     error
}

// Reviewer asks kcp who a bearer is and what a subject may do, in one
// workspace, and remembers the answers for a little while.
type Reviewer struct {
	reviews Reviews
	tokens  *utilcache.LRUExpireCache
	allowed *utilcache.LRUExpireCache
	// askDenials asks a denial again every time (RemembersGrantsOnly).
	askDenials bool

	inflightMu sync.Mutex
	inflight   map[string]*inflightAllowed
}

// NewReviewer builds a Reviewer that asks through reviews.
func NewReviewer(reviews Reviews) *Reviewer {
	return &Reviewer{
		reviews:  reviews,
		tokens:   utilcache.NewLRUExpireCache(4096),
		allowed:  utilcache.NewLRUExpireCache(4096),
		inflight: make(map[string]*inflightAllowed),
	}
}

// RemembersGrantsOnly makes the Reviewer reuse an allowed answer only: a
// denial is asked again every time. It is for a subject whose grant may be
// being written as it is asked about, which a remembered denial would hide.
func (r *Reviewer) RemembersGrantsOnly() *Reviewer {
	r.askDenials = true
	return r
}

// Authenticate is who the bearer token is, in the workspace cluster. A token
// kcp does not know is ErrNoCaller.
func (r *Reviewer) Authenticate(ctx context.Context, cluster, token string) (user.Info, error) {
	if token == "" {
		return nil, ErrNoCaller
	}
	sum := sha256.Sum256([]byte(cluster + "\x00" + token))
	key := hex.EncodeToString(sum[:])
	if cached, ok := r.tokens.Get(key); ok {
		return CloneUserInfo(cached.(user.Info)), nil
	}
	review := &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}
	if err := r.reviews.TokenReview(ctx, cluster, review); err != nil {
		return nil, fmt.Errorf("token review in %s: %w", cluster, err)
	}
	if !review.Status.Authenticated || review.Status.User.Username == "" {
		return nil, ErrNoCaller
	}
	extra := map[string][]string{}
	for name, values := range review.Status.User.Extra {
		extra[name] = slices.Clone(values)
	}
	who := &user.DefaultInfo{
		Name:   review.Status.User.Username,
		UID:    review.Status.User.UID,
		Groups: slices.Clone(review.Status.User.Groups),
		Extra:  extra,
	}
	r.tokens.Add(key, user.Info(who), reviewTTL)
	return CloneUserInfo(who), nil
}

// WarrantExtra is the extra attribute in which kcp attaches a warrant to an
// identity: the permissions of another subject, evaluated beside its own.
const WarrantExtra = "authorization.kcp.io/warrant"

// Allowed reports whether who may do attrs in the workspace cluster.
//
// It is asked about who alone, without any warrant who carries. An export's
// virtual workspace forwards a call of the add-on that claims a verb as that
// add-on's identity with a warrant of kcp's own: a ServiceAccount of the
// workspace in system:kcp:admin, which is how the virtual workspace reaches
// the claimed object. Reviewed with it, any such call would be allowed
// anything in the workspace. Without it, the add-on is allowed what the
// workspace grants its identity: what it claimed (pkg/hub/kcp addonuses.go).
func (r *Reviewer) Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	extra := map[string]authorizationv1.ExtraValue{}
	for name, values := range who.GetExtra() {
		if strings.EqualFold(name, WarrantExtra) {
			continue
		}
		extra[name] = slices.Clone(values)
	}
	spec := authorizationv1.SubjectAccessReviewSpec{
		User: who.GetName(), UID: who.GetUID(), Groups: slices.Clone(who.GetGroups()), Extra: extra, ResourceAttributes: &attrs,
	}
	sum := sha256.Sum256([]byte(cluster + "\x00" + spec.String()))
	key := hex.EncodeToString(sum[:])
	if cached, ok := r.allowed.Get(key); ok {
		return cached.(bool), nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	r.inflightMu.Lock()
	if cached, ok := r.allowed.Get(key); ok {
		r.inflightMu.Unlock()
		return cached.(bool), nil
	}
	if r.inflight == nil {
		r.inflight = make(map[string]*inflightAllowed)
	}
	if call, ok := r.inflight[key]; ok {
		r.inflightMu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-call.done:
			return call.allowed, call.err
		}
	}
	call := &inflightAllowed{done: make(chan struct{})}
	r.inflight[key] = call
	r.inflightMu.Unlock()

	go func() {
		reviewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reviewCallTimeout)
		defer cancel()
		defer func() {
			r.inflightMu.Lock()
			delete(r.inflight, key)
			r.inflightMu.Unlock()
			close(call.done)
		}()
		review := &authorizationv1.SubjectAccessReview{Spec: spec}
		if err := r.reviews.SubjectAccessReview(reviewCtx, cluster, review); err != nil {
			call.err = fmt.Errorf("access review for %s in %s: %w", who.GetName(), cluster, err)
			return
		}
		call.allowed = review.Status.Allowed
		if review.Status.Allowed || !r.askDenials {
			r.allowed.Add(key, review.Status.Allowed, reviewTTL)
		}
	}()

	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-call.done:
		return call.allowed, call.err
	}
}

// Clusters is the multicluster manager's reach into the workspaces that bound
// an add-on: each one's client acts as the add-on there.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// ReviewsFromClusters asks through the multicluster manager's clients.
func ReviewsFromClusters(clusters Clusters) Reviews {
	return clustersReviews{clusters: clusters}
}

type clustersReviews struct{ clusters Clusters }

func (c clustersReviews) client(ctx context.Context, name string) (client.Client, error) {
	ws, err := c.clusters.GetCluster(ctx, multicluster.ClusterName(name))
	if err != nil {
		return nil, err
	}
	return ws.GetClient(), nil
}

func (c clustersReviews) TokenReview(ctx context.Context, cluster string, review *authenticationv1.TokenReview) error {
	ws, err := c.client(ctx, cluster)
	if err != nil {
		return err
	}
	return ws.Create(ctx, review)
}

func (c clustersReviews) SubjectAccessReview(ctx context.Context, cluster string, review *authorizationv1.SubjectAccessReview) error {
	ws, err := c.client(ctx, cluster)
	if err != nil {
		return err
	}
	return ws.Create(ctx, review)
}
