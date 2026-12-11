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

// Package kcp is the Platform sub-reconciler for where kcp comes from. It
// owns the KCPReady condition, status.kcp and status.services.frontProxy;
// the contract it implements is in the documentation of package platform.
//
// # What it hands on
//
// Whichever mode spec.kcp is in, the Secret
// resources.KCPAdminKubeconfigSecretName holds, under resources.KubeconfigKey,
// a kubeconfig that is cluster-admin on kcp: one context, everything inlined,
// its server an address pods of the namespace reach. status.kcp.internalURL
// is that server without a path, status.kcp.externalURL is spec.externalURL,
// and status.services.frontProxy is the Service spec.externalURL routes to.
//
// # Embedded (spec.kcp.embedded)
//
// The hub process is kcp, so there is nothing to run here. The admin Secret
// is created EMPTY, for the hub sub-reconciler to fill once the hub is up,
// and is never written again. kcp is the hub's Service on port 6443, and
// KCPReady is True as soon as the names are resolved: it says the hub can be
// started, not that kcp answers.
//
// # External (spec.kcp.external)
//
// The kubeconfig the spec names is checked and COPIED into the admin Secret,
// cut down to its current context. It is a copy, not a reference, because
// the consumers are promised one key name and no file references; the copy
// follows the administrator's Secret whenever that changes. A kubeconfig
// that names files, or a command to run, is refused: nothing of that exists
// in a pod. Its server is taken as given; that pods reach it is the
// administrator's word.
//
// The external kcp has to forward the hub's /services paths to the hub, and
// to trust the platform's issuer. Neither can be done from here, so both are
// published in the ConfigMap resources.KCPHubMappingsConfigMapName for the
// administrator to apply, and the condition's message names it. The mappings
// name resources.HubBackendURL as their backend: the hub's Service, or
// spec.kcp.external.hubURL for a kcp that cannot resolve a Service name. The
// hub sub-reconciler starts the hub with the same address and issues its
// certificate for it.
//
// # Operator (spec.kcp.operator)
//
// kcp-operator runs kcp. This package creates its objects, all owned by the
// Platform: a RootShard, a Shard for every further shard, a FrontProxy whose
// additionalPathMappings forward the hub's paths, and a Kubeconfig for the
// group system:kcp:admin. kcp-operator issues every certificate through
// cert-manager from an issuer the RootShard names:
// spec.kcp.operator.certificates.issuerRef, or a self-signed Issuer created
// here, owned by the Platform, when the spec names none. spec.images["kcp"],
// when set, is the kcp image of the RootShard, the Shards and the FrontProxy.
//
// The kubeconfig kcp-operator writes points at the public hostname, which a
// Gateway that terminates TLS answers with a certificate the kubeconfig does
// not trust and without passing the client certificate on. So it is copied
// into the admin Secret with the server replaced by the front proxy's
// Service, a name the front proxy's certificate is issued for.
//
// OIDC is configured on the front proxy and on every shard, with the claims
// and prefixes the hub gives an embedded kcp: the front proxy authenticates
// the users, and the shards answer the hub's TokenReviews.
//
// KCPReady is True when the RootShard, the Shards and the FrontProxy are
// Available and the admin Secret holds the kubeconfig.
//
// # The public route
//
// kcp is the platform's front door. Unless spec.gateway.manageRoutes is
// false or kcp is external, an HTTPRoute sends the host of spec.externalURL,
// from "/" down, to status.services.frontProxy, with a BackendTLSPolicy for
// the certificate that Service serves. The managed Dex's route on "/dex" is
// more specific and takes precedence by Gateway API's own rules. When
// manageRoutes is turned off the route and its policy are deleted again.
//
// # Changing the mode
//
// Going from one mode to another would start an empty kcp next to the one
// that has every organization in it, and nothing copies the data over. The
// mode a Platform started in is kept as an annotation on the admin Secret,
// and the old kcp's own objects (the hub's StatefulSet, the RootShard) are
// evidence when the Secret is gone. A spec that asks for another mode is
// refused with reason ModeChanged and nothing is created.
package kcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the KCPReady condition when it is not True.
const (
	// ReasonModeChanged: spec.kcp asks for another mode than the one the
	// Platform's kcp was created in.
	ReasonModeChanged = "ModeChanged"

	// ReasonKubeconfigSecretNotFound: the Secret spec.kcp.external names
	// does not exist.
	ReasonKubeconfigSecretNotFound = "KubeconfigSecretNotFound"

	// ReasonKubeconfigSecretKeyMissing: that Secret has no value under the
	// key the spec names.
	ReasonKubeconfigSecretKeyMissing = "KubeconfigSecretKeyMissing"

	// ReasonKubeconfigInvalid: the external kubeconfig cannot be handed to
	// a pod as it is.
	ReasonKubeconfigInvalid = "KubeconfigInvalid"

	// ReasonKCPOperatorNotInstalled: the cluster does not serve
	// kcp-operator's kinds.
	ReasonKCPOperatorNotInstalled = "KCPOperatorNotInstalled"

	// ReasonCertManagerNotInstalled: the cluster does not serve
	// cert-manager's Issuer, which kcp-operator's PKI starts from.
	ReasonCertManagerNotInstalled = "CertManagerNotInstalled"

	// ReasonPlatformNameTooLong: the names kcp-operator derives from the
	// Platform's would not fit.
	ReasonPlatformNameTooLong = "PlatformNameTooLong"

	// ReasonKCPNotAvailable: an object of kcp-operator is not Available
	// yet.
	ReasonKCPNotAvailable = "KCPNotAvailable"

	// ReasonAdminKubeconfigNotReady: kcp-operator has not written the
	// admin kubeconfig yet, or what it wrote cannot be used.
	ReasonAdminKubeconfigNotReady = "AdminKubeconfigNotReady"

	// ReasonGatewayAPINotServed: the operator manages the routes and the
	// cluster does not serve the Gateway API kind it needs.
	ReasonGatewayAPINotServed = "GatewayAPINotServed"

	// ReasonGatewayNotConfigured: the operator manages the routes and
	// spec.gateway.parentRef is not set.
	ReasonGatewayNotConfigured = "GatewayNotConfigured"

	// ReasonKCPImageInvalid: spec.images["kcp"] is not an image kcp-operator
	// can be given.
	ReasonKCPImageInvalid = "KCPImageInvalid"
)

// The modes of spec.kcp, as the admin Secret's annotation records them.
const (
	modeEmbedded = "embedded"
	modeOperator = "operator"
	modeExternal = "external"
)

// ModeAnnotation is the annotation on the admin kubeconfig Secret that holds
// the mode the Platform's kcp was created in. It is written once and never
// changed.
const ModeAnnotation = operatorv1alpha1.GroupName + "/kcp-mode"

// maxOperatorPlatformNameLength is the longest Platform name kcp-operator's
// kcp can be created for. kcp-operator derives the names of its Services and
// the common names of its certificate authorities from the names of its
// objects, without shortening them: the longest is
// <platform>-root-requestheader-client-ca, a common name of at most 64
// characters. At that length none of the names package resources gives
// kcp-operator's objects is shortened either.
const maxOperatorPlatformNameLength = 32

// crdPollInterval is how often a Platform is looked at again while it waits
// on kinds this process does not watch: CustomResourceDefinitions installed
// after it started. Nothing in the cluster reconciles the Platform then.
const crdPollInterval = 30 * time.Second

// reconciler is the kcp sub-reconciler.
type reconciler struct {
	deps platform.Dependencies
	pki  resources.PKI

	// watchesOperatorKinds is whether Setup found kcp-operator's kinds and
	// added the watches on them. It is a fact about this process, not
	// about a Platform.
	watchesOperatorKinds bool
}

// New returns the kcp sub-reconciler.
func New(deps platform.Dependencies) platform.SubReconciler {
	return &reconciler{
		deps: deps,
		pki:  resources.PKI{Client: deps.Client, APIReader: deps.APIReader, Scheme: deps.Scheme},
	}
}

// Setup watches kcp-operator's objects and the Gateway API ones this
// sub-reconciler creates, each only when the cluster serves the kind: a
// watch on a kind it does not serve fails the manager. The Platform
// controller's own watches cover the Secrets and ConfigMaps. The self-signed
// cert-manager Issuer gets no watch: it is applied on every pass, so one
// that was deleted is back with the next event of anything that is watched
// or the Platform controller's resync, whichever is first, and
// cert-manager's own kinds stay out of the operator's cache. A kind whose
// CRD arrives after the operator started is not watched until it restarts;
// the resync, and the poll waitingOnOperator asks for, cover it meanwhile.
func (r *reconciler) Setup(mgr ctrl.Manager, b *builder.Builder) error {
	mapper := mgr.GetRESTMapper()

	if missing, err := missingKinds(mapper, operatorKinds...); err != nil {
		return err
	} else if len(missing) == 0 {
		for _, gvk := range operatorKinds {
			b.Owns(newObject(gvk, "", ""))
		}
		r.watchesOperatorKinds = true
	}

	if missing, err := missingKinds(mapper, resources.HTTPRouteGVK); err != nil {
		return err
	} else if len(missing) == 0 {
		b.Owns(newObject(resources.HTTPRouteGVK, "", ""))
	}
	if gvk, err := resources.ServedBackendTLSPolicyGVK(mapper); err == nil {
		b.Owns(newObject(gvk, "", ""))
	} else if !errors.Is(err, resources.ErrGatewayKindNotServed) {
		return err
	}
	return nil
}

// Reconcile brings kcp to the mode spec.kcp asks for, unless the Platform
// already has a kcp of another mode.
func (r *reconciler) Reconcile(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	mode := specMode(p)

	previous, evidence, err := r.existingMode(ctx, p, mode)
	if err != nil {
		return platform.Result{}, err
	}
	if previous != "" && previous != mode {
		return platform.NotReady(ReasonModeChanged, fmt.Sprintf(
			"spec.kcp asks for %s kcp, and this Platform already has %s kcp (%s). Changing the mode would start an empty kcp: "+
				"nothing moves the organizations and workspaces of the old one. Set spec.kcp back to %s, "+
				"or migrate the data yourself and delete the old kcp's objects and Secret %s",
			mode, previous, evidence, previous, resources.KCPAdminKubeconfigSecretName(p))), nil
	}

	switch mode {
	case modeOperator:
		return r.reconcileOperator(ctx, p)
	case modeExternal:
		return r.reconcileExternal(ctx, p)
	default:
		return r.reconcileEmbedded(ctx, p)
	}
}

// specMode is the mode spec.kcp is in. The API server admits exactly one.
func specMode(p *operatorv1alpha1.Platform) string {
	switch {
	case p.Spec.KCP.Operator != nil:
		return modeOperator
	case p.Spec.KCP.External != nil:
		return modeExternal
	default:
		return modeEmbedded
	}
}

// existingMode is the mode of the kcp the Platform already has, with what
// shows it, or "" when it has none. The annotation on the admin Secret is
// the record. The objects of a kcp are the evidence when the Secret is gone
// or was written before it carried the annotation: the hub is a StatefulSet
// only when it runs kcp, and a RootShard exists only for kcp-operator's.
func (r *reconciler) existingMode(ctx context.Context, p *operatorv1alpha1.Platform, mode string) (previous, evidence string, err error) {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.KCPAdminKubeconfigSecretName(p)}
	switch err := r.deps.Client.Get(ctx, key, &secret); {
	case err == nil:
		if recorded := secret.Annotations[ModeAnnotation]; recorded != "" {
			return recorded, fmt.Sprintf("annotation %s on Secret %s", ModeAnnotation, key.Name), nil
		}
	case !apierrors.IsNotFound(err):
		return "", "", fmt.Errorf("reading Secret %s: %w", key, err)
	}

	if mode != modeEmbedded {
		var sts appsv1.StatefulSet
		name := resources.HubWorkloadName(p)
		switch err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: name}, &sts); {
		case err == nil:
			if metav1.IsControlledBy(&sts, p) {
				return modeEmbedded, fmt.Sprintf("StatefulSet %s, the hub that runs kcp on its volume", name), nil
			}
		case !apierrors.IsNotFound(err):
			return "", "", fmt.Errorf("reading StatefulSet %s/%s: %w", p.Namespace, name, err)
		}
	}

	if mode != modeOperator {
		missing, err := missingKinds(r.deps.Client.RESTMapper(), rootShardGVK)
		if err != nil {
			return "", "", err
		}
		if len(missing) == 0 {
			rootShard, err := r.getObject(ctx, rootShardGVK, p.Namespace, resources.KCPRootShardName(p))
			if err != nil {
				return "", "", err
			}
			if rootShard != nil && metav1.IsControlledBy(rootShard, p) {
				return modeOperator, fmt.Sprintf("RootShard %s", rootShard.GetName()), nil
			}
		}
	}
	return "", "", nil
}

// applyAdminSecret creates the admin kubeconfig Secret or brings it up to
// date: owned by the Platform, labelled, and marked with the mode. A nil
// kubeconfig leaves the Secret's data as it is, which is how the embedded
// mode creates it empty and never overwrites what the hub put there.
func (r *reconciler) applyAdminSecret(ctx context.Context, p *operatorv1alpha1.Platform, mode string, kubeconfig []byte) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Namespace: p.Namespace, Name: resources.KCPAdminKubeconfigSecretName(p),
	}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, resources.Labels(p, resources.ComponentKCP))
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[ModeAnnotation] = mode
		if kubeconfig != nil {
			if secret.Data == nil {
				secret.Data = map[string][]byte{}
			}
			secret.Data[resources.KubeconfigKey] = kubeconfig
		}
		return nil
	}); err != nil {
		return fmt.Errorf("admin kubeconfig Secret %s: %w", secret.Name, err)
	}
	return nil
}

// setStatus writes this sub-reconciler's part of status. A nil frontProxy is
// a kcp that has no Service in the cluster.
func setStatus(p *operatorv1alpha1.Platform, internalURL string, frontProxy *operatorv1alpha1.ServiceReference) {
	p.Status.KCP = &operatorv1alpha1.PlatformKCPStatus{
		AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{
			Name: resources.KCPAdminKubeconfigSecretName(p),
			Key:  resources.KubeconfigKey,
		},
		InternalURL: internalURL,
		ExternalURL: p.Spec.ExternalURL,
	}
	switch {
	case frontProxy != nil:
		if p.Status.Services == nil {
			p.Status.Services = &operatorv1alpha1.PlatformServicesStatus{}
		}
		p.Status.Services.FrontProxy = frontProxy
	case p.Status.Services != nil:
		p.Status.Services.FrontProxy = nil
	}
}

// publicRoute is what the route to kcp needs to know about its backend.
type publicRoute struct {
	// service and port are status.services.frontProxy.
	service string
	port    int32

	// hostname is a name the backend's serving certificate is issued for.
	hostname string

	// caConfigMap holds the authority of that certificate under
	// resources.CACertKey. Empty, it is the Platform's internal one, which
	// is published here.
	caConfigMap string
}

// ensurePublicRoute publishes kcp on the Platform's Gateway when the
// operator manages the routes, and does nothing when it does not. A Result
// is returned when the route cannot be made and that is not an error to
// retry: the cluster has no Gateway API, or the spec names no Gateway.
func (r *reconciler) ensurePublicRoute(ctx context.Context, p *operatorv1alpha1.Platform, route publicRoute) (*platform.Result, error) {
	if !resources.RoutesManaged(p) {
		// The route of a Platform whose routes were managed until now is
		// the operator's to take away: left in place it would keep
		// publishing kcp behind the administrator's back. The hub's
		// backend policy goes with it.
		if err := resources.DeleteRoute(ctx, r.deps.Client, p, resources.RouteName(p, resources.ComponentKCP)); err != nil {
			return nil, err
		}
		return nil, resources.DeleteRoute(ctx, r.deps.Client, p, resources.RouteName(p, resources.ComponentHub))
	}
	if p.Spec.Gateway.ParentRef == nil {
		result := platform.NotReady(ReasonGatewayNotConfigured,
			"spec.gateway.parentRef is not set: name the Gateway kcp is published through, or set spec.gateway.manageRoutes to false and route to the Service in status.services.frontProxy yourself")
		return &result, nil
	}
	external, err := url.Parse(p.Spec.ExternalURL)
	if err != nil || external.Hostname() == "" {
		return nil, fmt.Errorf("spec.externalURL %q has no host", p.Spec.ExternalURL)
	}

	if route.caConfigMap == "" {
		if _, err := r.pki.EnsureCAConfigMap(ctx, p); err != nil {
			return nil, err
		}
	}
	// Everything goes to kcp; a more specific route on the same host, the
	// managed Dex's, wins over the rule for "/".
	rules := []resources.HTTPRouteRule{{PathPrefix: "/", ServiceName: route.service, Port: route.port}}
	// Unless kcp is not the hub's own process. Then kcp's front proxy
	// authenticates every request before it looks at its path mappings,
	// and a browser with no token never reaches the portal or the sign-in
	// through it, where the embedded hub lets those paths through
	// anonymously. So the hub's own prefixes, the ones the mappings forward
	// to it, go to the hub directly, and "/" itself as well, which the hub
	// answers with a redirect to the portal. What a signed-in caller sends
	// to those prefixes carries its bearer, which the hub verifies as it
	// does when it is the front.
	hubService := resources.HubServiceName(p)
	viaHub := route.service != hubService
	if viaHub {
		for _, prefix := range hubPathPrefixes {
			rules = append(rules, resources.HTTPRouteRule{PathPrefix: prefix, ServiceName: hubService, Port: resources.HubPort})
		}
		rules = append(rules, resources.HTTPRouteRule{PathPrefix: "/", Exact: true, ServiceName: hubService, Port: resources.HubPort})
	}
	name := resources.RouteName(p, resources.ComponentKCP)
	err = resources.EnsureHTTPRoute(ctx, r.deps.Client, r.deps.Scheme, p, p, resources.HTTPRoute{
		Name:      name,
		Component: resources.ComponentKCP,
		Hostnames: []string{external.Hostname()},
		Rules:     rules,
		// A watch, an exec and a tunnel last as long as the client likes.
		DisableTimeouts: true,
	})
	if err == nil && viaHub {
		// The hub serves a certificate of the internal authority for its
		// Service's names (the hub sub-reconciler issues it).
		hubNames := resources.ServiceDNSNames(hubService, p.Namespace)
		err = resources.EnsureBackendTLSPolicy(ctx, r.deps.Client, r.deps.Scheme, p, resources.BackendTLSPolicy{
			Name:        resources.RouteName(p, resources.ComponentHub),
			Component:   resources.ComponentHub,
			ServiceName: hubService,
			Hostname:    hubNames[len(hubNames)-1],
		})
	}
	if err == nil {
		err = resources.EnsureBackendTLSPolicy(ctx, r.deps.Client, r.deps.Scheme, p, resources.BackendTLSPolicy{
			Name:            name,
			Component:       resources.ComponentKCP,
			ServiceName:     route.service,
			Hostname:        route.hostname,
			CAConfigMapName: route.caConfigMap,
		})
	}
	if errors.Is(err, resources.ErrGatewayKindNotServed) {
		result := platform.NotReady(ReasonGatewayAPINotServed, fmt.Sprintf(
			"kcp cannot be published: %v. Install Gateway API with HTTPRoute and BackendTLSPolicy, or set spec.gateway.manageRoutes to false and route to the Service in status.services.frontProxy yourself", err))
		return &result, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// missingKinds returns those of gvks the cluster does not serve.
func missingKinds(mapper meta.RESTMapper, gvks ...schema.GroupVersionKind) ([]schema.GroupVersionKind, error) {
	var missing []schema.GroupVersionKind
	for _, gvk := range gvks {
		_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		switch {
		case err == nil:
		case meta.IsNoMatchError(err):
			missing = append(missing, gvk)
		default:
			return nil, fmt.Errorf("looking up %s: %w", gvk, err)
		}
	}
	return missing, nil
}

// newObject returns an empty object of a kind the operator has no Go type
// for.
func newObject(gvk schema.GroupVersionKind, namespace, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	return obj
}

// getObject reads an object of such a kind, nil when it does not exist.
func (r *reconciler) getObject(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (*unstructured.Unstructured, error) {
	obj := newObject(gvk, namespace, name)
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	return obj, nil
}
