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

// Package identity is the Platform sub-reconciler for how users sign in: the
// managed Dex, or the external issuer spec.identity.oidc names. It owns the
// IdentityReady condition, status.identity and status.services.dex; the
// contract it implements is in the documentation of package platform.
//
// # What it hands on
//
// status.identity is the whole contract with the kcp and hub sub-reconcilers:
// the issuer as tokens carry it, the client the platform signs users in as,
// the CA the issuer's certificate is verified against when it is not a
// publicly trusted one, the issuers whose users the hub links by verified
// email, with an external issuer the authorization endpoint browsers are
// sent to, and with the managed Dex the local user while it has one. The
// platform is a public OAuth client that signs in with PKCE: the hub has no
// client secret to be given and none is created.
//
// The issuer is always the public URL, and the hub and kcp fetch its
// discovery document and its keys from that URL, from inside the cluster.
// Neither has an option to fetch them elsewhere, and Dex writes the address
// of its keys into the discovery document from its issuer.
//
// # Managed Dex (spec.identity.dex, the default)
//
// The operator runs Dex: a Deployment, a Service, a ServiceAccount with a
// Role and RoleBinding, and three Secrets, all owned by the Platform.
//
// The issuer is https://<hostname>/dex, hostname being
// spec.identity.dex.hostname or the host of spec.externalURL. The Gateway
// terminates TLS, so Dex listens on plain HTTP inside the cluster and the
// operator publishes it with an HTTPRoute for the path prefix /dex on that
// host. With spec.gateway.manageRoutes false it creates no route and names
// the Service in status.services.dex.
//
// The certificate the hub and kcp see at the issuer is the Gateway's, which
// the operator does not issue. When it is not publicly trusted the
// administrator names its CA bundle in spec.gateway.caSecretRef, and that
// reference, checked, becomes status.identity.caSecretRef. One bundle serves
// spec.externalURL and spec.identity.dex.hostname alike: with two
// certificates it holds both authorities.
//
// Dex keeps its state (signing keys, refresh tokens, sign-ins in flight) in
// objects of the group dex.coreos.com in the Platform's namespace. Its
// ServiceAccount may get, list, create, update and delete those and nothing
// else. The ten CustomResourceDefinitions of that group are installed with
// the operator: Dex would create them itself, and that takes a permission
// on the whole cluster it is not given. Until they exist Dex's pod runs and
// is not ready, and the condition says so.
//
// The client Secret (resources.DexClientSecretName) holds the client's ID
// under resources.DexClientIDKey. The client is registered as public, with
// the hub's callback at spec.externalURL and the two local addresses the
// kubectl oidc-login plugin listens on as redirect URIs.
//
// The connectors are spec.identity.dex.connectors followed by the YAML list
// in the Secret configSecretRef names. With none, nobody could sign in, so
// the operator enables Dex's local password database with one user,
// StaticUserEmail. Its Secret (resources.DexLocalUserSecretName) holds the
// password, generated once; an administrator changes the password by editing
// it there. While Dex has that user its email is in
// status.identity.localUserEmail, which the hub sub-reconciler makes the
// platform's one manager when spec.hub.managementUsers names none. The
// Secret stays when connectors are configured later, so that the user is the
// same one if they are removed again; the status field goes, because the
// user can no longer sign in.
//
// The configuration is rendered into resources.DexConfigSecretName and its
// hash is an annotation of the pod template: a change rolls the pods.
//
// # External issuer (spec.identity.oidc)
//
// The spec is checked as far as the cluster's own API allows (the URLs are
// well formed, the CA Secret holds a certificate) and copied to
// status.identity. The operator does not fetch the issuer's discovery
// document: what it can reach says little about what the hub's and kcp's
// pods can, and the hub fails to start, visibly, against an issuer it
// cannot use.
//
// # From managed to external
//
// Dex's Deployment, Service, route, ServiceAccount, Role, RoleBinding and
// rendered configuration are deleted. The client Secret, the local user's
// Secret and Dex's own objects in dex.coreos.com are left: the condition's
// message names them. Users signed in through Dex are different users to
// the hub than the ones the external issuer names, unless
// spec.identity.oidc.linkVerifiedEmailIssuers links them.
package identity

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the IdentityReady condition when it is not True.
const (
	// ReasonHostnameInvalid: no issuer can be made of
	// spec.identity.dex.hostname or spec.externalURL.
	ReasonHostnameInvalid = "HostnameInvalid"

	// ReasonConnectorInvalid: an entry of spec.identity.dex.connectors, or
	// of the list in the Secret configSecretRef names, is not a connector
	// Dex would start with.
	ReasonConnectorInvalid = "ConnectorInvalid"

	// ReasonConfigSecretNotFound: the Secret configSecretRef names does not
	// exist.
	ReasonConfigSecretNotFound = "ConfigSecretNotFound"

	// ReasonConfigSecretKeyMissing: that Secret has no value under the key.
	ReasonConfigSecretKeyMissing = "ConfigSecretKeyMissing"

	// ReasonStaticUserSecretInvalid: the local user's Secret has no
	// password.
	ReasonStaticUserSecretInvalid = "StaticUserSecretInvalid"

	// ReasonDexStorageNotInstalled: the cluster does not serve the
	// dex.coreos.com kinds Dex keeps its state in.
	ReasonDexStorageNotInstalled = "DexStorageNotInstalled"

	// ReasonGatewayAPINotInstalled: the operator manages routes and the
	// cluster does not serve HTTPRoute.
	ReasonGatewayAPINotInstalled = "GatewayAPINotInstalled"

	// ReasonDexNotAvailable: the Dex Deployment has no available replica
	// yet.
	ReasonDexNotAvailable = "DexNotAvailable"

	// ReasonIssuerInvalid: spec.identity.oidc.issuerURL or browserAuthURL is
	// not a URL the hub accepts.
	ReasonIssuerInvalid = "IssuerInvalid"

	// ReasonCASecretNotFound: the Secret spec.identity.oidc.caSecretRef
	// names, or with the managed Dex spec.gateway.caSecretRef, does not
	// exist.
	ReasonCASecretNotFound = "CASecretNotFound"

	// ReasonCASecretInvalid: that Secret has no PEM certificate under the
	// key.
	ReasonCASecretInvalid = "CASecretInvalid"

	// ReasonLinkedIssuerInvalid: an entry of linkVerifiedEmailIssuers is
	// not an issuer URL.
	ReasonLinkedIssuerInvalid = "LinkedIssuerInvalid"
)

// reconciler is the identity sub-reconciler.
type reconciler struct {
	deps platform.Dependencies
}

// New returns the identity sub-reconciler.
func New(deps platform.Dependencies) platform.SubReconciler {
	return &reconciler{deps: deps}
}

// Setup watches the HTTPRoutes the Platform owns, where the cluster serves
// the kind, so that a deleted route comes back. The Platform controller's own
// watches cover the Deployment, the Service and every Secret. The
// ServiceAccount, Role and RoleBinding get no watch of their own: they are
// applied on every pass, so one that was deleted is back with the next event
// of anything that is watched, or with the Platform controller's resync.
func (r *reconciler) Setup(mgr ctrl.Manager, b *builder.Builder) error {
	if route, _ := resources.GatewayKindsServed(mgr.GetRESTMapper()); route {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(resources.HTTPRouteGVK)
		b.Owns(obj)
	}
	return nil
}

// Reconcile runs the managed Dex or checks the external issuer, and writes
// the issuer to status.identity.
func (r *reconciler) Reconcile(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	if p.Spec.Identity.OIDC != nil {
		return r.reconcileOIDC(ctx, p)
	}
	return r.reconcileDex(ctx, p)
}

// setDexService writes status.services.dex and leaves the other Services,
// which are other sub-reconcilers', alone.
func setDexService(p *operatorv1alpha1.Platform, ref *operatorv1alpha1.ServiceReference) {
	if p.Status.Services == nil {
		if ref == nil {
			return
		}
		p.Status.Services = &operatorv1alpha1.PlatformServicesStatus{}
	}
	p.Status.Services.Dex = ref
}

// caSecretRef checks a reference to a CA bundle, named by field in messages,
// and returns it for status. A Result is returned when the Secret is not
// there or holds no certificate.
func (r *reconciler) caSecretRef(ctx context.Context, p *operatorv1alpha1.Platform, ref *operatorv1alpha1.SecretKeyReference, field string) (*operatorv1alpha1.SecretKeyReference, *platform.Result, error) {
	if ref == nil {
		return nil, nil, nil
	}
	var secret corev1.Secret
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ptr.To(platform.NotReady(ReasonCASecretNotFound, fmt.Sprintf(
				"Secret %s/%s, named by %s, does not exist", p.Namespace, ref.Name, field))), nil
		}
		return nil, nil, fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, ref.Name, err)
	}
	if !hasCertificate(secret.Data[ref.Key]) {
		return nil, ptr.To(platform.NotReady(ReasonCASecretInvalid, fmt.Sprintf(
			"Key %q of Secret %s/%s, named by %s, holds no PEM certificate", ref.Key, p.Namespace, ref.Name, field))), nil
	}
	return &operatorv1alpha1.SecretKeyReference{Name: ref.Name, Key: ref.Key}, nil, nil
}

// linkedIssuers checks linkVerifiedEmailIssuers, named by field in messages,
// and returns a copy for status. The hub compares an entry with a token's iss
// claim, so one that is no issuer URL would never match anything: it is
// refused rather than carried along.
func linkedIssuers(issuers []string, field string) ([]string, *platform.Result) {
	for i, issuer := range issuers {
		if problem := validateIssuerURL(issuer); problem != "" {
			return nil, ptr.To(platform.NotReady(ReasonLinkedIssuerInvalid, fmt.Sprintf("%s[%d] %s", field, i, problem)))
		}
	}
	return slices.Clone(issuers), nil
}
