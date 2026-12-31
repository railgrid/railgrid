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

// Package hub is the Platform sub-reconciler for the hub: its serving
// certificate, its Service and its workload. It owns the HubReady condition
// and status.services.hub; the contract it implements is in the documentation
// of package platform.
//
// It runs last and reads what the others resolved: the issuer in
// status.identity, with its CA, the issuers it links users from and the
// managed Dex's local user, and kcp's address and admin kubeconfig in
// status.kcp. The
// workload it writes is a function of the Platform, the Secrets it mounts and
// the PlatformAddons that name the Platform, with the Gateways of the
// RuntimeClusters they run on, and of nothing else: the same inputs give the
// same pod, and a changed one rolls it. When it takes in an add-on it is to
// host also depends on the add-ons' init Jobs (Hosted add-ons, below).
//
// The console frames the applications those Gateways serve (a project
// preview), so each RuntimeCluster's spec.gateway.appBaseDomain becomes a
// --portal-frame-source, https://*.<appBaseDomain>[:publicPort], next to
// spec.hub.portalFrameSources.
//
// # With a kcp of its own (spec.kcp.operator, spec.kcp.external)
//
// The hub is a Deployment of spec.hub.replicas pods. It is given kcp's admin
// kubeconfig from the Secret status.kcp.adminKubeconfigSecretRef names and
// talks to nothing in the hosting cluster, so its pods get no service account
// token. kcp reaches it at resources.HubBackendURL, which is also what the
// kcp sub-reconciler puts into kcp's proxy mappings: the hub's Service, or
// spec.kcp.external.hubURL for a kcp outside the cluster. The serving
// certificate, signed by the internal authority, is for the Service's names,
// for the host of that URL and for the host of spec.externalURL, which the
// Gateway verifies it by.
//
// # With embedded kcp (spec.kcp.embedded)
//
// The hub process is kcp. It is a StatefulSet of ONE pod with kcp's data,
// its etcd included, on one volume claim, data-<statefulset>-0. The claim is
// not owned by the Platform and stays when the StatefulSet or the Platform
// is deleted: it holds every organization, workspace and object of the
// platform. A StatefulSet's volume claim cannot be changed, so
// spec.kcp.embedded.storage and storageClassName are read when the
// StatefulSet is created and a later change is reported in the condition's
// message instead of applied.
//
// kcp serves on 6443 of the same Service, on every interface, with a
// certificate of its own from the internal authority: for the Service's
// names and for the host of spec.externalURL. It forwards the hub's paths to
// the hub over loopback, with mappings the hub writes itself.
//
// kcp publishes two addresses, and they are not the same one here:
//
//   - The virtual workspace URL is in every APIExportEndpointSlice, which is
//     where an add-on's server finds its API. Add-ons are pods of this
//     cluster and trust the internal authority, so it is
//     status.kcp.internalURL, the Service. The public address would send
//     them out through the gateway to a certificate they do not trust.
//   - The shard's external URL is what kcp writes into Workspace objects as
//     the address of a workspace, which is what a person's kubectl follows.
//     It is spec.externalURL.
//
// kcp keeps its admin kubeconfig on the pod's volume, naming an address of
// the pod and trusting kcp's serving certificate itself, with a token kcp
// makes anew on every start. The hub publishes it instead
// (--kcp-admin-kubeconfig-secret): on every start it writes the kubeconfig,
// with status.kcp.internalURL as its server and the internal authority as
// its CA, into the Secret the kcp sub-reconciler created empty. That is the
// one thing the hub does in the hosting cluster, so its pod runs as a
// ServiceAccount of its own that may get and update that one Secret. The
// hub is not Ready before the Secret holds a kubeconfig for that address.
//
// # Platform managers
//
// The hub admits to its management API the users --management-users names:
// spec.hub.managementUsers. When the spec names none and the managed Dex has
// its local user (status.identity.localUserEmail), that user is the one
// manager, so that a Platform installed with nothing but defaults has
// somebody who can manage it. Configuring a connector takes that user away,
// and with it the default: the spec then names the managers.
//
// # Core add-ons
//
// The hub keeps a kcp workspace for every add-on it is told about
// (--core-addons), and an add-on's init needs that workspace. The names are
// those of the PlatformAddons whose spec.platformRef is this Platform, so
// creating or deleting one restarts the hub.
//
// # Hosted add-ons
//
// The hub runs the add-ons that are placed in it (spec.placement Hub of a
// PlatformAddon) from the HostedAddon ConfigMap each one's controller writes
// once the add-on is initialized, and every one it takes in or whose
// ConfigMap changes rolls the hub. An add-on that is new to the hub is taken
// in only while no init of the Platform's add-ons is in flight
// (initsInFlight): a rollout under an init that runs would fail it, with
// embedded kcp by taking kcp away, and the add-ons that initialize together
// are rolled out together, once. The Ready message names the ones that
// wait. A hosted add-on whose ConfigMap changes, or goes, is not held back.
//
// # The console
//
// The hub has two listeners. resources.HubPort is the virtual workspaces,
// a backend of kcp's (status.services.hub): every /services path, the
// sign-in included. resources.HubWebPort is the console, and nothing else:
// the hub's public address, spec.externalURL
// (status.services.console). Unless spec.gateway.manageRoutes is false, an
// HTTPRoute sends the host of spec.externalURL, from "/" down, to that port,
// with a BackendTLSPolicy for the hub's certificate; the managed Dex's route
// on "/dex" of the same host is more specific and takes precedence by
// Gateway API's own rules. kcp's API is another host, spec.apiURL, which
// the kcp sub-reconciler publishes.
//
// # What it does not do
//
// It does not move a Platform from one spec.kcp mode to another: the kcp
// sub-reconciler refuses that before this one runs, so the workload of the
// other kind is never there.
package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the HubReady condition when it is not True.
const (
	// ReasonKCPKubeconfigNotFound: the Secret status.kcp names has no
	// kubeconfig under its key, so a hub with a kcp of its own cannot be
	// started.
	ReasonKCPKubeconfigNotFound = "KCPKubeconfigNotFound"

	// ReasonIdentityCANotFound: the Secret status.identity names has no CA
	// bundle under its key.
	ReasonIdentityCANotFound = "IdentityCANotFound"

	// ReasonNotificationSecretNotFound: the Secret spec.hub.notifications
	// names has no non-whitespace signing secret under its key.
	ReasonNotificationSecretNotFound = "NotificationSecretNotFound"

	// ReasonInvalidNotificationWebhook: spec.hub.notifications.webhookURL is
	// not a valid http(s) endpoint without userinfo, whitespace, or fragment.
	ReasonInvalidNotificationWebhook = "InvalidNotificationWebhook"

	// ReasonHubNotAvailable: the hub's workload is not rolled out, or its
	// pods do not answer their readiness probe yet.
	ReasonHubNotAvailable = "HubNotAvailable"

	// ReasonAdminKubeconfigNotPublished: the hub runs embedded kcp and has
	// not written kcp's admin kubeconfig into its Secret.
	ReasonAdminKubeconfigNotPublished = "AdminKubeconfigNotPublished"

	// ReasonMeteringShardConfigNotFound: the hub runs embedded kcp, the
	// Platform has metering, and the ConfigMap or the Secret the kcp
	// sub-reconciler writes for kcp to call metering is not there yet.
	ReasonMeteringShardConfigNotFound = "MeteringShardConfigNotFound"

	// ReasonGatewayAPINotServed: the operator manages the routes and the
	// cluster does not serve the Gateway API kinds the console's route needs.
	ReasonGatewayAPINotServed = "GatewayAPINotServed"
	// ReasonGatewayNotConfigured: the operator manages the routes and
	// spec.gateway.parentRef names no Gateway to publish the console on.
	ReasonGatewayNotConfigured = "GatewayNotConfigured"
)

// reconciler is the hub sub-reconciler.
type reconciler struct {
	deps platform.Dependencies
	// now is the clock initSettle is timed with.
	now func() time.Time
}

// New returns the hub sub-reconciler.
func New(deps platform.Dependencies) platform.SubReconciler {
	return &reconciler{deps: deps, now: time.Now}
}

// Setup has a PlatformAddon reconcile the Platform it names: the hub's
// --core-addons is the list of them. Only a PlatformAddon that appears,
// goes, or has its spec changed matters, and of its status only the init it
// records.
func (r *reconciler) Setup(mgr ctrl.Manager, b *builder.Builder) error {
	b.Watches(&operatorv1alpha1.PlatformAddon{},
		handler.EnqueueRequestsFromMapFunc(platformOfAddon),
		builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, initRecorded)))
	// The hub takes in a newly hosted add-on once no init of the Platform's
	// add-ons is in flight: an init Job that ends reconciles the Platform.
	b.Watches(&batchv1.Job{},
		handler.EnqueueRequestsFromMapFunc(platformOfInitJob),
		builder.WithPredicates(initJobs))
	// An add-on the hub hosts describes what it needs of the hub's pod in a
	// ConfigMap the add-on controller keeps.
	b.Watches(&corev1.ConfigMap{},
		handler.EnqueueRequestsFromMapFunc(platformOfHostedAddon),
		builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			_, hosted := obj.GetLabels()[resources.LabelHostedIn]
			return hosted
		})))
	// A RuntimeCluster's Gateway is a frame source of the console of every
	// Platform an add-on runs it for.
	b.Watches(&operatorv1alpha1.RuntimeCluster{},
		handler.EnqueueRequestsFromMapFunc(platformsOfRuntimeCluster(mgr.GetClient())),
		builder.WithPredicates(predicate.GenerationChangedPredicate{}))
	// The console's route and its policy, when the cluster serves them.
	mapper := mgr.GetRESTMapper()
	if route, _ := resources.GatewayKindsServed(mapper); route {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(resources.HTTPRouteGVK)
		b.Owns(obj)
	}
	if gvk, err := resources.ServedBackendTLSPolicyGVK(mapper); err == nil {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		b.Owns(obj)
	} else if !errors.Is(err, resources.ErrGatewayKindNotServed) {
		return err
	}
	return nil
}

// platformOfAddon maps a PlatformAddon to the Platform it runs for.
func platformOfAddon(_ context.Context, obj client.Object) []reconcile.Request {
	addon, ok := obj.(*operatorv1alpha1.PlatformAddon)
	if !ok || addon.Spec.PlatformRef.Name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: addon.Namespace, Name: addon.Spec.PlatformRef.Name,
	}}}
}

// platformsOfRuntimeCluster maps a RuntimeCluster to the Platforms of the
// PlatformAddons that run on it.
func platformsOfRuntimeCluster(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		var addons operatorv1alpha1.PlatformAddonList
		if err := c.List(ctx, &addons, client.InNamespace(obj.GetNamespace())); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "Listing PlatformAddons failed", "namespace", obj.GetNamespace())
			return nil
		}
		seen := map[string]struct{}{}
		var requests []reconcile.Request
		for i := range addons.Items {
			spec := addons.Items[i].Spec
			if spec.RuntimeClusterRef == nil || spec.RuntimeClusterRef.Name != obj.GetName() || spec.PlatformRef.Name == "" {
				continue
			}
			if _, ok := seen[spec.PlatformRef.Name]; ok {
				continue
			}
			seen[spec.PlatformRef.Name] = struct{}{}
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: obj.GetNamespace(), Name: spec.PlatformRef.Name,
			}})
		}
		return requests
	}
}

// inputs is everything the hub's workload is made from besides the Platform
// itself.
type inputs struct {
	// embedded is whether the hub runs kcp in-process.
	embedded bool
	// hubCertHash and kcpCertHash change when the serving certificates are
	// issued again. kcpCertHash is empty unless embedded, and so is
	// addonClientCertHash, of the client certificate embedded kcp presents
	// to the add-ons' servers.
	hubCertHash         string
	kcpCertHash         string
	addonClientCertHash string
	// addonTrustHash is the hash of the bundle embedded kcp verifies the
	// add-ons' servers by; empty unless embedded.
	addonTrustHash string
	// kcpKubeconfig is the key kcp's admin kubeconfig is mounted from and
	// kcpKubeconfigHash the hash of its value. Both are unset when
	// embedded: there the hub writes that Secret, it does not read it.
	kcpKubeconfig     *operatorv1alpha1.SecretKeyReference
	kcpKubeconfigHash string
	// identityCA is the key the issuer's CA bundle is mounted from, and
	// identityCAHash the hash of its value. Unset, the issuer is verified
	// against the system roots.
	identityCA     *operatorv1alpha1.SecretKeyReference
	identityCAHash string
	// notificationSecret is the key the notification webhook HMAC signing
	// secret is mounted from, and notificationSecretHash the hash of its value.
	notificationSecret     *operatorv1alpha1.SecretKeyReference
	notificationSecretHash string
	// meteringHash is the hash of what embedded kcp reads to call
	// metering: the ConfigMap and the Secret
	// resources.MeteringShardConfigName. Empty, the hub is not embedded or
	// the Platform has no metering, and kcp calls nothing.
	meteringHash string
	// coreAddons are the names of the Platform's add-ons, sorted.
	coreAddons []string
	// appFrameSources are the frame-src sources of the applications the
	// add-ons' RuntimeClusters serve, sorted.
	appFrameSources []string
	// hosted are the add-ons the hub runs in-process (placement Hub), sorted
	// by name: those of them that fit into its pod (acceptHosted).
	hosted []resources.HostedAddon
}

// Reconcile brings the hub to what the Platform asks for and names its
// Service in status.services.hub and status.services.console.
func (r *reconciler) Reconcile(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	// What is not in place is not handed on.
	if p.Status.Services != nil {
		p.Status.Services.Hub = nil
		p.Status.Services.Console = nil
	}
	if p.Status.Identity == nil || p.Status.KCP == nil {
		return platform.Result{}, fmt.Errorf("the hub sub-reconciler ran without status.identity and status.kcp, which the ones before it set")
	}

	in := inputs{embedded: p.Spec.KCP.Embedded != nil}
	if in.embedded {
		// The published admin kubeconfig, the endpoints kcp advertises and
		// kcp's certificate all have to name the same address, and this
		// package is the one that serves it.
		if want := resources.EmbeddedKCPURL(p); p.Status.KCP.InternalURL != want {
			return platform.Result{}, fmt.Errorf("status.kcp.internalURL is %q; embedded kcp is served at %q, the hub's Service", p.Status.KCP.InternalURL, want)
		}
	}

	pki := resources.PKI{Client: r.deps.Client, APIReader: r.deps.APIReader, Scheme: r.deps.Scheme}
	serviceNames := resources.ServiceDNSNames(resources.HubServiceName(p), p.Namespace)
	hubRequest := resources.ServingCertRequest{
		SecretName: resources.HubServingCertSecretName(p),
		Component:  resources.ComponentHub,
		DNSNames:   serviceNames,
	}
	// The console's public name is on the certificate: whatever publishes
	// the hub may verify it by the name people use.
	consoleHost, err := hostOf(p.Spec.ExternalURL, "spec.externalURL")
	if err != nil {
		return platform.Result{}, err
	}
	addName(&hubRequest, consoleHost)
	// An external kcp that reaches the hub at an address of the
	// administrator's verifies the certificate by that name.
	if host := resources.HubBackendHost(p); host != "" && !in.embedded {
		addName(&hubRequest, host)
	}
	hubCert, err := pki.EnsureServingCert(ctx, p, hubRequest)
	if err != nil {
		return platform.Result{}, err
	}
	in.hubCertHash = hubCert.Hash
	renewAt := hubCert.RenewAt
	// What kcp presents to an add-on's server when it forwards a request
	// there: the add-on believes who kcp says the request is from over a
	// connection presenting it, and over no other. Embedded kcp mounts it
	// here; kcp-operator's shards mount it too; an external kcp is given
	// it by the administrator.
	clientCert, err := pki.EnsureClientCert(ctx, p, resources.ClientCertRequest{
		SecretName: resources.KCPAddonClientCertSecretName(p),
		Component:  resources.ComponentKCP,
		CommonName: resources.KCPAddonClientName,
	})
	if err != nil {
		return platform.Result{}, err
	}
	if clientCert.RenewAt.Before(renewAt) {
		renewAt = clientCert.RenewAt
	}
	// And the bundle kcp verifies the add-ons' servers by, with the add-on
	// endpoint CA in it: kept in every mode, because the infrastructure
	// add-on issues from that CA whichever kcp it serves. Embedded kcp
	// mounts the bundle here; kcp-operator's shards mount it too; an
	// external kcp is given it by the administrator.
	domains, err := resources.AddonDomains(ctx, r.deps.Client, p)
	if err != nil {
		return platform.Result{}, err
	}
	trust, err := pki.EnsureAddonEndpointTrust(ctx, p, domains)
	if err != nil {
		return platform.Result{}, err
	}
	if in.embedded {
		in.addonClientCertHash = clientCert.Hash
		in.addonTrustHash = trust.Hash
		request := resources.ServingCertRequest{
			SecretName: resources.KCPServingCertSecretName(p),
			Component:  resources.ComponentKCP,
			DNSNames:   serviceNames,
		}
		// The API's public name is on the certificate as well: whatever
		// publishes kcp may verify it by the name people use.
		apiHost, err := hostOf(p.Spec.APIURL, "spec.apiURL")
		if err != nil {
			return platform.Result{}, err
		}
		addName(&request, apiHost)
		kcpCert, err := pki.EnsureServingCert(ctx, p, request)
		if err != nil {
			return platform.Result{}, err
		}
		in.kcpCertHash = kcpCert.Hash
		if kcpCert.RenewAt.Before(renewAt) {
			renewAt = kcpCert.RenewAt
		}
		if p.Spec.Metering != nil {
			hash, err := r.meteringShardConfigHash(ctx, p)
			if err != nil {
				return platform.Result{}, err
			}
			if hash == "" {
				name := resources.MeteringShardConfigName(p)
				return platform.NotReady(ReasonMeteringShardConfigNotFound, fmt.Sprintf(
					"ConfigMap and Secret %s/%s, with which embedded kcp calls metering, are not there yet: the kcp sub-reconciler writes them", p.Namespace, name)), nil
			}
			in.meteringHash = hash
		}
	} else {
		ref := p.Status.KCP.AdminKubeconfigSecretRef
		if ref == nil {
			return platform.Result{}, fmt.Errorf("status.kcp.adminKubeconfigSecretRef is not set")
		}
		hash, err := r.secretKeyHash(ctx, p, *ref, false)
		if err != nil {
			return platform.Result{}, err
		}
		if hash == "" {
			return platform.NotReady(ReasonKCPKubeconfigNotFound, fmt.Sprintf(
				"Secret %s/%s has no value under key %q yet: kcp's admin kubeconfig, which the hub is started with", p.Namespace, ref.Name, ref.Key)), nil
		}
		in.kcpKubeconfig, in.kcpKubeconfigHash = ref, hash
	}

	if ref := p.Status.Identity.CASecretRef; ref != nil {
		hash, err := r.secretKeyHash(ctx, p, *ref, false)
		if err != nil {
			return platform.Result{}, err
		}
		if hash == "" {
			return platform.NotReady(ReasonIdentityCANotFound, fmt.Sprintf(
				"Secret %s/%s has no value under key %q: the CA bundle the identity provider is verified against", p.Namespace, ref.Name, ref.Key)), nil
		}
		in.identityCA, in.identityCAHash = ref, hash
	}

	if p.Spec.Hub != nil && p.Spec.Hub.Notifications != nil {
		n := p.Spec.Hub.Notifications
		if err := notifications.ValidateWebhookURL(n.WebhookURL); err != nil {
			return platform.NotReady(ReasonInvalidNotificationWebhook, fmt.Sprintf(
				"spec.hub.notifications.webhookURL is invalid: %s", err.Error())), nil
		}
		ref := n.SecretRef
		hash, err := r.secretKeyHash(ctx, p, ref, true)
		if err != nil {
			return platform.Result{}, err
		}
		if hash == "" {
			return platform.NotReady(ReasonNotificationSecretNotFound, fmt.Sprintf(
				"Secret %s/%s has no non-empty value under key %q: the HMAC signing secret for the notification webhook", p.Namespace, ref.Name, ref.Key)), nil
		}
		in.notificationSecret, in.notificationSecretHash = &ref, hash
	}

	if in.coreAddons, in.appFrameSources, err = r.addons(ctx, p); err != nil {
		return platform.Result{}, err
	}

	// The add-ons the hub hosts, those of them that fit into its pod as it
	// is without them. One that does not is said in the Ready message: the
	// hub runs without it, and the add-on waits.
	requested, hostedNotes, err := r.hostedAddons(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	// One that is new to the hub waits while an add-on's init is in flight.
	var settle time.Duration
	if len(requested) > 0 {
		inFlight, recheck, err := r.initsInFlight(ctx, p)
		if err != nil {
			return platform.Result{}, err
		}
		if len(inFlight) > 0 {
			hostedNow, err := r.hostedNow(ctx, p)
			if err != nil {
				return platform.Result{}, err
			}
			var held string
			if requested, held = holdNew(requested, hostedNow, inFlight); held != "" {
				hostedNotes, settle = append(hostedNotes, held), recheck
			}
		}
	}
	if len(requested) > 0 {
		base := podTemplate(p, in, nil, corev1.PodTemplateSpec{})
		var notes []string
		in.hosted, notes = acceptHosted(base.Spec.Containers[0], base.Spec.Volumes, requested)
		hostedNotes = append(hostedNotes, notes...)
	}

	if in.embedded {
		if err := r.applyIdentity(ctx, p); err != nil {
			return platform.Result{}, err
		}
	}
	if err := r.applyService(ctx, p, in); err != nil {
		return platform.Result{}, err
	}
	if p.Status.Services == nil {
		p.Status.Services = &operatorv1alpha1.PlatformServicesStatus{}
	}
	p.Status.Services.Hub = &operatorv1alpha1.ServiceReference{Name: resources.HubServiceName(p), Port: hubPort}
	p.Status.Services.Console = &operatorv1alpha1.ServiceReference{Name: resources.HubServiceName(p), Port: webPort}
	// Called whether the routes are managed or not: with manageRoutes
	// turned off it deletes the route and the policy an earlier pass made.
	if blocked, err := r.ensureConsoleRoute(ctx, p, consoleHost); err != nil {
		return platform.Result{}, err
	} else if blocked != nil {
		return *blocked, nil
	}

	var (
		waiting string
		message string
	)
	if in.embedded {
		sts, err := r.applyStatefulSet(ctx, p, in)
		if err != nil {
			return platform.Result{}, err
		}
		waiting, message = statefulSetWaiting(sts), volumeDrift(p, sts)
	} else {
		deployment, err := r.applyDeployment(ctx, p, in)
		if err != nil {
			return platform.Result{}, err
		}
		waiting = deploymentWaiting(deployment)
	}
	if waiting != "" {
		return platform.NotReady(ReasonHubNotAvailable, waiting).After(settle), nil
	}

	if in.embedded {
		missing, err := r.adminKubeconfigMissing(ctx, p)
		if err != nil {
			return platform.Result{}, err
		}
		if missing != "" {
			return platform.NotReady(ReasonAdminKubeconfigNotPublished, missing), nil
		}
	}

	ready := platform.Ready()
	ready.Message = strings.Join(slices.DeleteFunc(append([]string{message}, hostedNotes...), func(s string) bool { return s == "" }), "; ")
	// A certificate is issued again by the first pass after it is due, and
	// nothing in the cluster changes at that moment to cause one.
	after := max(time.Until(renewAt), time.Minute)
	// An init that its add-on does not record stops holding add-ons back
	// when initSettle has passed, and nothing in the cluster changes then.
	if settle > 0 {
		after = min(after, settle)
	}
	return ready.After(after), nil
}

// hostOf is the host of a public address of the spec, without its port.
func hostOf(raw, field string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("%s %q has no host", field, raw)
	}
	return u.Hostname(), nil
}

// addName puts host on a certificate request, as an IP or a DNS name.
func addName(request *resources.ServingCertRequest, host string) {
	if ip := net.ParseIP(host); ip != nil {
		request.IPs = append(request.IPs, ip)
		return
	}
	request.DNSNames = append(append([]string{}, request.DNSNames...), host)
}

// ensureConsoleRoute publishes the hub's public listener on the Platform's
// Gateway when the operator manages the routes, and does nothing when it
// does not. A Result is returned when the route cannot be made and that is
// not an error to retry: the cluster has no Gateway API, or the spec names
// no Gateway.
func (r *reconciler) ensureConsoleRoute(ctx context.Context, p *operatorv1alpha1.Platform, consoleHost string) (*platform.Result, error) {
	name := resources.RouteName(p, resources.ComponentHub)
	if !resources.RoutesManaged(p) {
		// The route of a Platform whose routes were managed until now is
		// the operator's to take away.
		return nil, resources.DeleteRoute(ctx, r.deps.Client, p, name)
	}
	if p.Spec.Gateway.ParentRef == nil {
		result := platform.NotReady(ReasonGatewayNotConfigured,
			"spec.gateway.parentRef is not set: name the Gateway the console is published through, or set spec.gateway.manageRoutes to false and route to the Service in status.services.console yourself")
		return &result, nil
	}
	pki := resources.PKI{Client: r.deps.Client, APIReader: r.deps.APIReader, Scheme: r.deps.Scheme}
	if _, err := pki.EnsureCAConfigMap(ctx, p); err != nil {
		return nil, err
	}
	// Everything on the console's host goes to the hub's public listener.
	// A more specific route on the same host, the managed Dex's on "/dex",
	// wins over the rule for "/".
	err := resources.EnsureHTTPRoute(ctx, r.deps.Client, r.deps.Scheme, p, p, resources.HTTPRoute{
		Name:      name,
		Component: resources.ComponentHub,
		Hostnames: []string{consoleHost},
		Rules:     []resources.HTTPRouteRule{{PathPrefix: "/", ServiceName: resources.HubServiceName(p), Port: webPort}},
		// The console's dev server keeps a WebSocket open for hot reload.
		DisableTimeouts: true,
	})
	if err == nil {
		err = resources.EnsureBackendTLSPolicy(ctx, r.deps.Client, r.deps.Scheme, p, resources.BackendTLSPolicy{
			Name:        name,
			Component:   resources.ComponentHub,
			ServiceName: resources.HubServiceName(p),
			Hostname:    consoleHost,
			// The Service has kcp's port too when kcp is embedded, and the
			// kcp sub-reconciler's policy is for that one.
			SectionName: resources.HubWebPortName,
		})
	}
	if errors.Is(err, resources.ErrGatewayKindNotServed) {
		result := platform.NotReady(ReasonGatewayAPINotServed, fmt.Sprintf(
			"the console cannot be published: %v. Install Gateway API with HTTPRoute and BackendTLSPolicy, or set spec.gateway.manageRoutes to false and route to the Service in status.services.console yourself", err))
		return &result, nil
	}
	return nil, err
}

// secretKeyHash is the hash of one key of a Secret in the Platform's
// namespace; empty when the Secret or the key is not there or holds nothing.
// When trim is true, leading and trailing whitespace are ignored.
func (r *reconciler) secretKeyHash(ctx context.Context, p *operatorv1alpha1.Platform, ref operatorv1alpha1.SecretKeyReference, trim bool) (string, error) {
	var secret corev1.Secret
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, ref.Name, err)
	}
	value := secret.Data[ref.Key]
	if trim {
		value = bytes.TrimSpace(value)
	}
	if len(value) == 0 {
		return "", nil
	}
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:]), nil
}

// meteringShardConfigHash is the hash of the ConfigMap and the Secret
// resources.MeteringShardConfigName, which the kcp sub-reconciler writes;
// empty while either is missing.
func (r *reconciler) meteringShardConfigHash(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.MeteringShardConfigName(p)}
	var configMap corev1.ConfigMap
	var secret corev1.Secret
	for _, obj := range []client.Object{&configMap, &secret} {
		if err := r.deps.Client.Get(ctx, key, obj); err != nil {
			if apierrors.IsNotFound(err) {
				return "", nil
			}
			return "", fmt.Errorf("reading %T %s: %w", obj, key, err)
		}
	}
	sum := sha256.New()
	for _, data := range []map[string][]byte{stringData(configMap.Data), secret.Data} {
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = fmt.Fprintf(sum, "%s\x00%s\x00", k, data[k])
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// stringData is a ConfigMap's data as a Secret's.
func stringData(data map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(data))
	for k, v := range data {
		out[k] = []byte(v)
	}
	return out
}

// addons are the names of the PlatformAddons that name the Platform, and the
// frame sources of the applications served by the RuntimeClusters they run
// on, both sorted. A RuntimeCluster that is not there, or has no Gateway,
// serves no applications; the add-on's own conditions say why.
func (r *reconciler) addons(ctx context.Context, p *operatorv1alpha1.Platform) ([]string, []string, error) {
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.deps.Client.List(ctx, &addons, client.InNamespace(p.Namespace)); err != nil {
		return nil, nil, fmt.Errorf("listing PlatformAddons in namespace %s: %w", p.Namespace, err)
	}
	var names []string
	clusters := map[string]struct{}{}
	for i := range addons.Items {
		if addons.Items[i].Spec.PlatformRef.Name != p.Name {
			continue
		}
		names = append(names, addons.Items[i].Name)
		if ref := addons.Items[i].Spec.RuntimeClusterRef; ref != nil && ref.Name != "" {
			clusters[ref.Name] = struct{}{}
		}
	}
	sort.Strings(names)

	sources := map[string]struct{}{}
	for clusterName := range clusters {
		var cluster operatorv1alpha1.RuntimeCluster
		if err := r.deps.Client.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: clusterName}, &cluster); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, nil, fmt.Errorf("getting RuntimeCluster %s/%s: %w", p.Namespace, clusterName, err)
		}
		if source := appFrameSource(cluster.Spec.Gateway); source != "" {
			sources[source] = struct{}{}
		}
	}
	frameSources := make([]string, 0, len(sources))
	for source := range sources {
		frameSources = append(frameSources, source)
	}
	sort.Strings(frameSources)
	return names, frameSources, nil
}

// appFrameSource is the frame-src source expression of every application a
// Gateway serves: the infrastructure add-on publishes each at
// https://<host>.<appBaseDomain>[:publicPort]. Empty without a Gateway.
func appFrameSource(gateway *operatorv1alpha1.RuntimeClusterGateway) string {
	if gateway == nil {
		return ""
	}
	domain := strings.Trim(strings.TrimSpace(gateway.AppBaseDomain), ".")
	if domain == "" {
		return ""
	}
	source := "https://*." + domain
	if port := ptr.Deref(gateway.PublicPort, 0); port != 0 && port != 443 {
		source += ":" + strconv.Itoa(int(port))
	}
	return source
}

// deploymentWaiting says what a Deployment's rollout is waiting for; empty
// when every replica runs the current template and is available.
func deploymentWaiting(d *appsv1.Deployment) string {
	name := d.Namespace + "/" + d.Name
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	switch {
	case d.Status.ObservedGeneration < d.Generation:
		return fmt.Sprintf("Deployment %s has not been observed at its current generation yet", name)
	case d.Status.UpdatedReplicas < want:
		return fmt.Sprintf("Deployment %s is rolling out: %d of %d replicas run the current template", name, d.Status.UpdatedReplicas, want)
	case d.Status.Replicas > d.Status.UpdatedReplicas:
		return fmt.Sprintf("Deployment %s is rolling out: %d replicas of an earlier template are still there", name, d.Status.Replicas-d.Status.UpdatedReplicas)
	case d.Status.AvailableReplicas < want:
		return fmt.Sprintf("Deployment %s has %d of %d replicas available", name, d.Status.AvailableReplicas, want)
	}
	return ""
}

// statefulSetWaiting says what the StatefulSet's one replica is waiting
// for; empty when it runs the current template and is ready.
func statefulSetWaiting(sts *appsv1.StatefulSet) string {
	name := sts.Namespace + "/" + sts.Name
	switch {
	case sts.Status.ObservedGeneration < sts.Generation:
		return fmt.Sprintf("StatefulSet %s has not been observed at its current generation yet", name)
	case sts.Status.UpdatedReplicas < 1:
		return fmt.Sprintf("StatefulSet %s is rolling out: its replica does not run the current template yet", name)
	case sts.Status.ReadyReplicas < 1:
		return fmt.Sprintf("StatefulSet %s has no ready replica yet: kcp is starting", name)
	}
	return ""
}

// adminKubeconfigMissing says why kcp's admin kubeconfig Secret does not hold
// what the hub publishes into it; empty when it does.
func (r *reconciler) adminKubeconfigMissing(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.KCPAdminKubeconfigSecretName(p)}
	var secret corev1.Secret
	if err := r.deps.Client.Get(ctx, key, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Sprintf("Secret %s, which the hub writes kcp's admin kubeconfig into, does not exist", key), nil
		}
		return "", fmt.Errorf("reading Secret %s: %w", key, err)
	}
	data := secret.Data[resources.KubeconfigKey]
	if len(data) == 0 {
		return fmt.Sprintf("The hub has not written kcp's admin kubeconfig into key %q of Secret %s yet", resources.KubeconfigKey, key), nil
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return fmt.Sprintf("Key %q of Secret %s does not hold a kubeconfig: the hub writes it when it starts", resources.KubeconfigKey, key), nil
	}
	if config.Host != p.Status.KCP.InternalURL {
		return fmt.Sprintf("The kubeconfig in Secret %s is for another address than %s: the hub writes it again when it starts", key, p.Status.KCP.InternalURL), nil
	}
	return "", nil
}
