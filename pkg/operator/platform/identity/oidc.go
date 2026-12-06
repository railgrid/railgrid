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

package identity

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/url"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// reconcileOIDC checks the external issuer the spec names, without leaving
// the cluster's own API, and removes a managed Dex from before.
func (r *reconciler) reconcileOIDC(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	oidc := p.Spec.Identity.OIDC
	// What does not hold up is not handed on.
	p.Status.Identity = nil
	setDexService(p, nil)

	// The managed Dex goes whatever the external issuer's state: nothing
	// uses it once the spec names another.
	if err := r.deleteDexWorkload(ctx, p); err != nil {
		return platform.Result{}, err
	}

	if problem := validateIssuerURL(oidc.IssuerURL); problem != "" {
		return platform.NotReady(ReasonIssuerInvalid, "spec.identity.oidc.issuerURL "+problem), nil
	}
	if oidc.BrowserAuthURL != "" {
		if problem := validateBrowserAuthURL(oidc.BrowserAuthURL); problem != "" {
			return platform.NotReady(ReasonIssuerInvalid, "spec.identity.oidc.browserAuthURL "+problem), nil
		}
	}
	if oidc.ClientID == "" {
		return platform.NotReady(ReasonIssuerInvalid, "spec.identity.oidc.clientID is empty"), nil
	}

	linked, result := linkedIssuers(oidc.LinkVerifiedEmailIssuers, "spec.identity.oidc.linkVerifiedEmailIssuers")
	if result != nil {
		return *result, nil
	}
	// The external issuer has a certificate of its own; the Gateway's CA
	// (spec.gateway.caSecretRef) says nothing about it.
	ca, result, err := r.caSecretRef(ctx, p, oidc.CASecretRef, "spec.identity.oidc.caSecretRef")
	if err != nil || result != nil {
		return ptr.Deref(result, platform.Result{}), err
	}
	p.Status.Identity = &operatorv1alpha1.PlatformIdentityStatus{
		IssuerURL:                oidc.IssuerURL,
		ClientID:                 oidc.ClientID,
		CASecretRef:              ca,
		BrowserAuthURL:           oidc.BrowserAuthURL,
		LinkVerifiedEmailIssuers: linked,
	}

	leftovers, err := r.leftoverMessage(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	ready := platform.Ready()
	ready.Message = fmt.Sprintf("Using the issuer %s, which the operator does not contact. Client %q must be registered there as a public client "+
		"(PKCE, no secret) with the redirect URI %s%s", oidc.IssuerURL, oidc.ClientID, p.Spec.ExternalURL, callbackPath) + leftovers
	return ready, nil
}

// validateIssuerURL says what keeps value from being an issuer the hub and
// kcp accept; empty when nothing does.
func validateIssuerURL(value string) string {
	if strings.TrimSpace(value) != value {
		return "has leading or trailing whitespace"
	}
	u, err := url.Parse(value)
	switch {
	case err != nil:
		return "does not parse as a URL"
	case u.Scheme != "https":
		return "must be an https URL"
	case u.Hostname() == "":
		return "has no host"
	case u.User != nil:
		return "must not carry credentials"
	case u.RawQuery != "" || u.Fragment != "":
		// kcp refuses such an issuer, and discovery appends a path to it.
		return "must not have a query or a fragment"
	}
	return ""
}

// validateBrowserAuthURL applies the hub's own check of
// --idp-browser-auth-url, which it would otherwise fail to start on.
func validateBrowserAuthURL(value string) string {
	u, err := url.Parse(value)
	switch {
	case err != nil:
		return "does not parse as a URL"
	case u.Scheme != "https":
		return "must be an https URL: the hub accepts no other"
	case u.Host == "":
		return "has no host"
	case u.User != nil:
		return "must not carry credentials"
	case u.Fragment != "":
		return "must not have a fragment"
	}
	return ""
}

// hasCertificate is whether data holds at least one PEM certificate that
// parses.
func hasCertificate(data []byte) bool {
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return false
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err == nil {
			return true
		}
	}
}

// deleteDexWorkload deletes what ran the managed Dex and what was derived
// from the spec for it: the Deployment, the Service, the route, the
// ServiceAccount with its Role and RoleBinding, and the rendered
// configuration, which holds a copy of the connectors' credentials. Only
// what the Platform controls is deleted.
func (r *reconciler) deleteDexWorkload(ctx context.Context, p *operatorv1alpha1.Platform) error {
	if err := r.deleteRoute(ctx, p); err != nil {
		return err
	}
	named := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: p.Namespace, Name: name}
	}
	for _, obj := range []client.Object{
		&appsv1.Deployment{ObjectMeta: named(resources.DexDeploymentName(p))},
		&corev1.Service{ObjectMeta: named(resources.DexServiceName(p))},
		&rbacv1.RoleBinding{ObjectMeta: named(resources.DexRoleName(p))},
		&rbacv1.Role{ObjectMeta: named(resources.DexRoleName(p))},
		&corev1.ServiceAccount{ObjectMeta: named(resources.DexServiceAccountName(p))},
		&corev1.Secret{ObjectMeta: named(resources.DexConfigSecretName(p))},
	} {
		if err := r.deleteControlled(ctx, p, obj); err != nil {
			return err
		}
	}
	return nil
}

// leftoverMessage is the end of the message of a Ready external issuer:
// empty, or what a managed Dex from before the switch left in the namespace.
// The client Secret is the sign that there was one.
func (r *reconciler) leftoverMessage(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	var left []string
	for _, name := range []string{resources.DexClientSecretName(p), resources.DexLocalUserSecretName(p)} {
		var secret corev1.Secret
		err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: name}, &secret)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, name, err)
		}
		left = append(left, "Secret "+name)
	}
	if len(left) == 0 {
		return "", nil
	}
	return fmt.Sprintf(". The managed Dex from before was removed; left in namespace %s are %s and Dex's own objects of %s "+
		"(signing keys, refresh tokens). Delete them once the managed Dex is not coming back",
		p.Namespace, strings.Join(left, ", "), DexStorageGroup), nil
}
