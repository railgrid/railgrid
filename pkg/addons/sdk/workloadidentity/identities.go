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

package workloadidentity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/serviceaccount"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	mccluster "sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	"golang.org/x/sync/singleflight"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// TokenTTL is how long a minted token lives: the shortest a TokenRequest may
// ask for. A token is handed out again while at least half of that is left,
// so every token handed out is good for five minutes at least.
const TokenTTL = 10 * time.Minute

// Identities acts on the identities of one kind's objects, in the
// workspaces that bound the add-on, as the add-on: through its export's
// virtual workspace. It is safe for concurrent use, and needs no leader: it
// writes nothing but the reviews and token requests it asks kcp for.
type Identities struct {
	clusters virtualworkspace.Clusters
	reviewer *virtualworkspace.Reviewer
	prefix   string
	reviews  virtualworkspace.Reviews
	now      func() time.Time

	mu      sync.Mutex
	tokens  map[string]token
	minting singleflight.Group
}

type token struct {
	value   string
	expires time.Time
}

// NewIdentities acts on the identities named with prefix (Options.Prefix of
// the kind's reconciler), through clusters, the add-on's multicluster
// manager.
func NewIdentities(clusters virtualworkspace.Clusters, prefix string) *Identities {
	reviews := virtualworkspace.ReviewsFromClusters(clusters)
	return &Identities{
		clusters: clusters,
		// A denial is asked again: the grant it lacked may be being written.
		reviewer: virtualworkspace.NewReviewer(reviews).RemembersGrantsOnly(),
		reviews:  reviews,
		prefix:   prefix,
		now:      time.Now,
		tokens:   map[string]token{},
	}
}

// Mint is a token for the owner's ServiceAccount in the workspace cluster,
// and when it expires. kcp authenticates it at its front door as
// system:serviceaccount:<Namespace>:<name>, with whatever the workspace's
// users have granted that. It is ErrNotReady until the reconciler has
// created the ServiceAccount of this incarnation of the owner.
//
// A token is reused for as long as half its life is left, and is never
// written anywhere: the cache is this process's memory, keyed by the
// ServiceAccount's UID, so a ServiceAccount deleted and created again never
// gets its predecessor's token.
func (i *Identities) Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error) {
	ws, account, err := i.account(ctx, cluster, owner)
	if err != nil {
		return "", time.Time{}, err
	}
	key := cluster + "/" + string(account.UID)
	now := i.now()

	i.mu.Lock()
	cached, ok := i.tokens[key]
	i.mu.Unlock()
	if ok && cached.expires.Sub(now) >= TokenTTL/2 {
		return cached.value, cached.expires, nil
	}

	request := &authenticationv1.TokenRequest{
		ObjectMeta: metav1.ObjectMeta{Namespace: account.Namespace, Name: account.Name},
		Spec: authenticationv1.TokenRequestSpec{
			// No audiences: kcp's own, which its front door accepts.
			ExpirationSeconds: ptr.To(int64(TokenTTL / time.Second)),
		},
	}
	// Not ws.GetClient(): controller-runtime sends a built-in kind's body as
	// protobuf, and the export's virtual workspace serves a claimed resource
	// and its subresources as unstructured, JSON only. It decodes the
	// protobuf TokenRequest as {"metadata":{}} and refuses it ("Object 'Kind'
	// is missing"). client-go's typed client sends JSON, as kcp's own e2e for
	// a claimed serviceaccounts/token does.
	cfg := rest.CopyConfig(ws.GetConfig())
	cfg.ContentType = runtime.ContentTypeJSON
	cfg.AcceptContentTypes = runtime.ContentTypeJSON
	typed, err := kubernetes.NewForConfigAndClient(cfg, ws.GetHTTPClient())
	if err != nil {
		return "", time.Time{}, fmt.Errorf("workspace %s: %w", cluster, err)
	}
	// Coalesce concurrent refreshes for the same ServiceAccount UID so bursts
	// past half-life issue a single CreateToken RPC. Use a detached bounded
	// context so one caller canceling does not abort sibling waiters.
	ch := i.minting.DoChan(key, func() (any, error) {
		now := i.now()
		i.mu.Lock()
		if current, ok := i.tokens[key]; ok && current.expires.Sub(now) >= TokenTTL/2 {
			i.mu.Unlock()
			return current, nil
		}
		i.mu.Unlock()

		mintCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		issued, err := typed.CoreV1().ServiceAccounts(account.Namespace).CreateToken(mintCtx, account.Name, request, metav1.CreateOptions{})
		if err != nil {
			return token{}, fmt.Errorf("token for ServiceAccount %s/%s in %s: %w", account.Namespace, account.Name, cluster, err)
		}
		if issued.Status.Token == "" {
			return token{}, fmt.Errorf("token for ServiceAccount %s/%s in %s: kcp issued none", account.Namespace, account.Name, cluster)
		}
		minted := token{value: issued.Status.Token, expires: issued.Status.ExpirationTimestamp.Time}

		i.mu.Lock()
		for k, t := range i.tokens {
			if !t.expires.After(now) {
				delete(i.tokens, k)
			}
		}
		i.tokens[key] = minted
		i.mu.Unlock()
		return minted, nil
	})

	select {
	case <-ctx.Done():
		return "", time.Time{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			if ctx.Err() == nil && ok && cached.expires.Sub(now) > 5*time.Second && isTransientMintError(res.Err) {
				return cached.value, cached.expires, nil
			}
			return "", time.Time{}, res.Err
		}
		minted := res.Val.(token)
		return minted.value, minted.expires, nil
	}
}

func isTransientMintError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if apierrors.IsServiceUnavailable(err) ||
		apierrors.IsServerTimeout(err) ||
		apierrors.IsTimeout(err) ||
		apierrors.IsTooManyRequests(err) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED)
}

// CanUse reports whether the owner's identity may "use" the object name of
// resource, in the workspace cluster: a SubjectAccessReview for its
// ServiceAccount, as kcp would see it on a token Mint handed out. A yes is
// remembered for a few seconds, a no never: the grant it lacked may be being
// written.
func (i *Identities) CanUse(ctx context.Context, cluster string, owner client.Object, resource schema.GroupResource, name string) (bool, error) {
	_, account, err := i.account(ctx, cluster, owner)
	if err != nil {
		return false, err
	}
	return i.reviewer.Allowed(ctx, cluster, subject(cluster, account), authorizationv1.ResourceAttributes{
		Verb: "use", Group: resource.Group, Resource: resource.Resource, Name: name,
	})
}

// Allowed reports whether the owner's identity may do attrs in the workspace
// cluster: a SubjectAccessReview for its ServiceAccount, remembered like
// CanUse's. It is how an add-on asks whether an owner may do something it
// is about to do on the owner's behalf, as itself.
func (i *Identities) Allowed(ctx context.Context, cluster string, owner client.Object, attrs authorizationv1.ResourceAttributes) (bool, error) {
	_, account, err := i.account(ctx, cluster, owner)
	if err != nil {
		return false, err
	}
	return i.reviewer.Allowed(ctx, cluster, subject(cluster, account), attrs)
}

// Permissions says what of grants the owner's identity does not have yet,
// "" when it has all of it: the role and binding the reconciler keeps
// (Options.Uses) written as Rules(grants), read through c, and kcp answering
// yes, asked now and not from a cache, to every verb on every object they
// name. written is true when the role and binding are written and kcp's
// authorizer has not caught up with them yet, which nothing can watch: the
// caller asks again shortly.
func (i *Identities) Permissions(ctx context.Context, c client.Reader, cluster string, owner client.Object, grants []Grant) (missing string, written bool, err error) {
	_, account, err := i.account(ctx, cluster, owner)
	if errors.Is(err, ErrNotReady) {
		return "the ServiceAccount is not created yet", false, nil
	}
	if err != nil {
		return "", false, err
	}
	name := account.Name
	rules := Rules(grants)
	role := &rbacv1.ClusterRole{}
	if err := c.Get(ctx, client.ObjectKey{Name: name}, role); apierrors.IsNotFound(err) {
		return fmt.Sprintf("ClusterRole %s is not written yet", name), false, nil
	} else if err != nil {
		return "", false, err
	}
	if !ownedBy(role, owner) || !equality.Semantic.DeepEqual(role.Rules, rules) {
		return fmt.Sprintf("ClusterRole %s does not grant what is named yet", name), false, nil
	}
	binding := &rbacv1.ClusterRoleBinding{}
	if err := c.Get(ctx, client.ObjectKey{Name: name}, binding); apierrors.IsNotFound(err) {
		return fmt.Sprintf("ClusterRoleBinding %s is not written yet", name), false, nil
	} else if err != nil {
		return "", false, err
	}
	want := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: Namespace, Name: name}}
	if !ownedBy(binding, owner) || binding.RoleRef.Name != name || !equality.Semantic.DeepEqual(binding.Subjects, want) {
		return fmt.Sprintf("ClusterRoleBinding %s does not bind ClusterRole %s to the ServiceAccount yet", name, name), false, nil
	}
	// A role the hub keeps is bound, not written: whether it grants what
	// its name says is the hub's, so the binding is all that is checked.
	for _, role := range roles(grants) {
		bound := &rbacv1.ClusterRoleBinding{}
		bindingName := RoleBindingName(name, role)
		if err := c.Get(ctx, client.ObjectKey{Name: bindingName}, bound); apierrors.IsNotFound(err) {
			return fmt.Sprintf("ClusterRoleBinding %s is not written yet", bindingName), false, nil
		} else if err != nil {
			return "", false, err
		}
		if !ownedBy(bound, owner) || bound.RoleRef.Name != role || !equality.Semantic.DeepEqual(bound.Subjects, want) {
			return fmt.Sprintf("ClusterRoleBinding %s does not bind ClusterRole %s to the ServiceAccount yet", bindingName, role), false, nil
		}
	}
	who := subject(cluster, account)
	for _, rule := range rules {
		resource, subresource, _ := strings.Cut(rule.Resources[0], "/")
		objects := rule.ResourceNames
		if len(objects) == 0 {
			objects = []string{""} // FindAddons: the resource, every object
		}
		for _, object := range objects {
			for _, verb := range rule.Verbs {
				review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
					User: who.GetName(), UID: who.GetUID(), Groups: who.GetGroups(),
					ResourceAttributes: &authorizationv1.ResourceAttributes{
						Verb: verb, Group: rule.APIGroups[0], Resource: resource, Subresource: subresource, Name: object,
					},
				}}
				if err := i.reviews.SubjectAccessReview(ctx, cluster, review); err != nil {
					return "", false, fmt.Errorf("access review for %s in %s: %w", who.GetName(), cluster, err)
				}
				if !review.Status.Allowed {
					return fmt.Sprintf("kcp does not yet let ServiceAccount %s/%s %s %s %q", Namespace, name, verb, rule.Resources[0], object), true, nil
				}
			}
		}
	}
	return "", false, nil
}

// subject is the ServiceAccount as kcp authenticates a token of it.
func subject(cluster string, account *corev1.ServiceAccount) user.Info {
	who := serviceaccount.UserInfo(logicalcluster.Name(cluster), account.Namespace, account.Name, string(account.UID)).(*user.DefaultInfo)
	who.Groups = append(who.Groups, user.AllAuthenticated)
	return who
}

// account is the owner's ServiceAccount, if it exists and is this
// incarnation's, and the workspace.
func (i *Identities) account(ctx context.Context, cluster string, owner client.Object) (mccluster.Cluster, *corev1.ServiceAccount, error) {
	ws, err := i.clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return nil, nil, fmt.Errorf("workspace %s: %w", cluster, err)
	}
	account := &corev1.ServiceAccount{}
	err = ws.GetClient().Get(ctx, client.ObjectKey{Namespace: Namespace, Name: Name(i.prefix, owner.GetName(), owner.GetUID())}, account)
	if apierrors.IsNotFound(err) {
		return nil, nil, ErrNotReady
	}
	if err != nil {
		return nil, nil, err
	}
	for _, ref := range account.OwnerReferences {
		if ref.UID == owner.GetUID() {
			return ws, account, nil
		}
	}
	return nil, nil, ErrNotReady
}
