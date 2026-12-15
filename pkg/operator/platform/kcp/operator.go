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

package kcp

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// KCPOperatorGroup is the API group of kcp-operator. Its kinds are handled
// as unstructured objects: the operator does not depend on the Go module.
const KCPOperatorGroup = "operator.kcp.io"

// CertManagerGroup is the API group of cert-manager, which kcp-operator
// issues every certificate of kcp through.
const CertManagerGroup = "cert-manager.io"

var (
	rootShardGVK  = schema.GroupVersionKind{Group: KCPOperatorGroup, Version: "v1alpha1", Kind: "RootShard"}
	shardGVK      = schema.GroupVersionKind{Group: KCPOperatorGroup, Version: "v1alpha1", Kind: "Shard"}
	frontProxyGVK = schema.GroupVersionKind{Group: KCPOperatorGroup, Version: "v1alpha1", Kind: "FrontProxy"}
	kubeconfigGVK = schema.GroupVersionKind{Group: KCPOperatorGroup, Version: "v1alpha1", Kind: "Kubeconfig"}

	// operatorKinds are the kinds of kcp-operator this package creates.
	operatorKinds = []schema.GroupVersionKind{rootShardGVK, shardGVK, frontProxyGVK, kubeconfigGVK}

	issuerGVK = schema.GroupVersionKind{Group: CertManagerGroup, Version: "v1", Kind: "Issuer"}
)

const (
	// adminUsername and adminGroup are who the admin kubeconfig is: the
	// user and group kcp's own admin kubeconfig has, which kcp's bootstrap
	// policy makes cluster-admin in every workspace.
	adminUsername = "kcp-admin"
	adminGroup    = "system:kcp:admin"

	// adminValidity is how long the admin kubeconfig's client certificate
	// is valid. kcp-operator issues it again before that, and the copy in
	// the admin Secret follows.
	adminValidity = "8766h"

	// sourceKubeconfigKey is the key kcp-operator writes a kubeconfig
	// under.
	sourceKubeconfigKey = "kubeconfig"

	// internalCAVolume and internalCADir are the internal authority's
	// ConfigMap in the front proxy's pod: the hub's certificate is
	// verified against it.
	internalCAVolume = "railgrid-internal-ca"
	internalCADir    = "/etc/railgrid/internal-ca"

	// addonClientVolume and addonClientDir are the client certificate a
	// shard presents to an add-on's server when it forwards a request
	// there, in the shard's pod.
	addonClientVolume = "railgrid-kcp-addon-client"
	addonClientDir    = "/etc/railgrid/kcp-addon-client"

	// addonTrustVolume and addonTrustDir are the bundle a shard verifies an
	// add-on's server certificate against (resources.KCPAddonTrustConfigMapName):
	// the internal CA and the add-on endpoint CA.
	addonTrustVolume = "railgrid-kcp-addon-trust"
	addonTrustDir    = "/etc/railgrid/kcp-addon-trust"

	// frontProxyClientCert and frontProxyClientKey are the front proxy's
	// request header client certificate, where kcp-operator mounts it. The
	// front proxy presents it to the shards; it presents it to the hub as
	// well because it will not start with a mapping that has none.
	frontProxyClientCert = "/etc/kcp-front-proxy/requestheader-client/tls.crt"
	frontProxyClientKey  = "/etc/kcp-front-proxy/requestheader-client/tls.key"

	// frontProxyShardPeerKubeconfig is the kubeconfig kcp-operator renders and
	// mounts for the front proxy: its one cluster is the root shard and its
	// client certificate is in system:masters. The kcp build the hub embeds
	// requires it as --shard-peer-kubeconfig, the seed the proxy discovers
	// the shards, the core identities and the service accounts through;
	// kcp-operator (v0.10) passes --root-kubeconfig and --shards-kubeconfig
	// for the same file, which that build ignores, and starts a proxy that
	// exits with "--shard-peer-kubeconfig is required".
	frontProxyShardPeerKubeconfig = "/etc/kcp-front-proxy/kubeconfig/kubeconfig"

	// conditionAvailable is the condition kcp-operator sets on a
	// RootShard, a Shard and a FrontProxy whose Deployment is up.
	conditionAvailable = "Available"
)

// reconcileOperator has kcp-operator run kcp and turns the kubeconfig it
// writes into the admin Secret.
func (r *reconciler) reconcileOperator(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	if len(p.Name) > maxOperatorPlatformNameLength {
		return platform.NotReady(ReasonPlatformNameTooLong, fmt.Sprintf(
			"The Platform's name has %d characters and kcp-operator's kcp can be created for at most %d: "+
				"kcp-operator derives Service names and certificate common names from it without shortening them",
			len(p.Name), maxOperatorPlatformNameLength)), nil
	}

	mapper := r.deps.Client.RESTMapper()
	if missing, err := missingKinds(mapper, operatorKinds...); err != nil {
		return platform.Result{}, err
	} else if len(missing) > 0 {
		return platform.NotReady(ReasonKCPOperatorNotInstalled, fmt.Sprintf(
			"spec.kcp.operator needs kcp-operator and the cluster does not serve %s. Install kcp-operator and its CustomResourceDefinitions",
			kindList(missing))).After(crdPollInterval), nil
	}
	if missing, err := missingKinds(mapper, issuerGVK); err != nil {
		return platform.Result{}, err
	} else if len(missing) > 0 {
		return platform.NotReady(ReasonCertManagerNotInstalled, fmt.Sprintf(
			"kcp-operator issues kcp's certificates through cert-manager and the cluster does not serve %s. Install cert-manager",
			kindList(missing))).After(crdPollInterval), nil
	}

	external, err := url.Parse(p.Spec.APIURL)
	if err != nil || external.Hostname() == "" {
		return platform.Result{}, fmt.Errorf("spec.apiURL %q has no host", p.Spec.APIURL)
	}
	port := int64(443)
	if external.Port() != "" {
		if port, err = strconv.ParseInt(external.Port(), 10, 32); err != nil {
			return platform.Result{}, fmt.Errorf("spec.apiURL %q: %w", p.Spec.APIURL, err)
		}
	}

	// kcp-operator gives the front proxy's Service the public port, so
	// that is the port inside the cluster as well.
	service := resources.KCPFrontProxyServiceName(p)
	host := resources.ServiceHost(p, service)
	internalHost := fmt.Sprintf("%s:%d", host, port)

	// The mode is recorded before anything of kcp exists, and the names
	// are known before kcp is up.
	if err := r.applyAdminSecret(ctx, p, modeOperator, nil); err != nil {
		return platform.Result{}, err
	}
	setStatus(p, "https://"+internalHost, &operatorv1alpha1.ServiceReference{Name: service, Port: int32(port)})

	// The front proxy mounts the internal authority to verify the hub.
	if _, err := r.pki.EnsureCAConfigMap(ctx, p); err != nil {
		return platform.Result{}, err
	}
	// The shards mount the client certificate they present to the
	// add-ons' servers, which believe what kcp forwards over it alone.
	if _, err := r.pki.EnsureClientCert(ctx, p, resources.ClientCertRequest{
		SecretName: resources.KCPAddonClientCertSecretName(p),
		Component:  resources.ComponentKCP,
		CommonName: resources.KCPAddonClientName,
	}); err != nil {
		return platform.Result{}, err
	}
	// And the bundle they verify those servers by.
	domains, err := resources.AddonDomains(ctx, r.deps.Client, p)
	if err != nil {
		return platform.Result{}, err
	}
	trust, err := r.pki.EnsureAddonEndpointTrust(ctx, p, domains)
	if err != nil {
		return platform.Result{}, err
	}

	// Every shard mounts what has it call metering.
	config, err := r.meteringConfig(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	meteringHash, err := r.applyMeteringShardConfig(ctx, p, config)
	if err != nil {
		return platform.Result{}, err
	}

	shards := p.Spec.KCP.Operator.Shards
	if shards < 1 {
		shards = 1
	}
	image, problem := imageSpec(p)
	if problem != "" {
		return platform.NotReady(ReasonKCPImageInvalid, problem), nil
	}

	var objects []*desired
	// Without an issuer of the administrator's, kcp's PKI starts from a
	// self-signed one made here. One from before the spec named an issuer
	// is left where it is: it is owned by the Platform and goes with it.
	if ownsIssuer(p) {
		objects = append(objects, &desired{gvk: issuerGVK, name: resources.KCPIssuerName(p), spec: map[string]any{"selfSigned": map[string]any{}}})
	}
	// Without metering the hash annotation goes, with the rest of the
	// wiring.
	var removePaths [][]string
	if meteringHash == "" {
		removePaths = [][]string{meteringHashAnnotationPath}
	}
	objects = append(objects, &desired{
		gvk: rootShardGVK, name: resources.KCPRootShardName(p), available: true, removePaths: removePaths,
		spec: withMetering(withImage(rootShardSpec(p, external.Hostname(), host, port, trust.Hash), image), p, meteringHash),
	})
	wanted := map[string]bool{}
	for i := int32(1); i < shards; i++ {
		name := resources.KCPShardName(p, i)
		wanted[name] = true
		objects = append(objects, &desired{
			gvk: shardGVK, name: name, available: true, removePaths: removePaths,
			spec: withMetering(withImage(shardSpec(p, name, trust.Hash), image), p, meteringHash),
		})
	}
	objects = append(objects,
		&desired{gvk: frontProxyGVK, name: resources.KCPFrontProxyName(p), spec: withImage(frontProxySpec(p), image), available: true},
		&desired{gvk: kubeconfigGVK, name: resources.KCPKubeconfigName(p), spec: kubeconfigSpec(p)},
	)

	var waiting []string
	for _, d := range objects {
		obj := newObject(d.gvk, p.Namespace, d.name)
		if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, obj, func() error {
			obj.SetLabels(resources.MergeLabels(obj.GetLabels(), resources.Labels(p, resources.ComponentKCP)))
			spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
			obj.Object["spec"] = merge(spec, d.spec)
			for _, path := range d.removePaths {
				unstructured.RemoveNestedField(obj.Object, append([]string{"spec"}, path...)...)
			}
			return nil
		}); err != nil {
			return platform.Result{}, fmt.Errorf("%s %s: %w", d.gvk.Kind, d.name, err)
		}
		if d.available {
			if why := notAvailable(obj); why != "" {
				waiting = append(waiting, fmt.Sprintf("%s %s (%s)", d.gvk.Kind, d.name, why))
			}
		}
	}
	if len(waiting) > 0 {
		return r.waitingOnOperator(platform.NotReady(ReasonKCPNotAvailable,
			"Waiting for kcp-operator to bring up "+strings.Join(waiting, ", "))), nil
	}

	var source corev1.Secret
	sourceName := resources.KCPSourceKubeconfigSecretName(p)
	err = r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: sourceName}, &source)
	if err != nil && !apierrors.IsNotFound(err) {
		return platform.Result{}, fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, sourceName, err)
	}
	raw := source.Data[sourceKubeconfigKey]
	if len(raw) == 0 {
		return r.waitingOnOperator(platform.NotReady(ReasonAdminKubeconfigNotReady, fmt.Sprintf(
			"Waiting for kcp-operator to write the kubeconfig of Kubeconfig %s to Secret %s/%s", resources.KCPKubeconfigName(p), p.Namespace, sourceName))), nil
	}
	kubeconfig, problem := normalizeKubeconfig(raw, internalHost)
	if problem == "" && len(kubeconfig.caData) == 0 {
		problem = "it has no certificate-authority-data to verify the front proxy against"
	}
	if problem != "" {
		return platform.NotReady(ReasonAdminKubeconfigNotReady, fmt.Sprintf(
			"The kubeconfig kcp-operator wrote to Secret %s/%s cannot be used: %s", p.Namespace, sourceName, problem)), nil
	}
	if err := r.applyAdminSecret(ctx, p, modeOperator, kubeconfig.data); err != nil {
		return platform.Result{}, err
	}

	route := publicRoute{service: service, port: int32(port), hostname: host}
	if resources.RoutesManaged(p) {
		// The front proxy serves a certificate of kcp's own authority, not
		// of the internal one. The kubeconfig carries it.
		configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.KCPServerCAConfigMapName(p)}}
		if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, configMap, func() error {
			configMap.Labels = resources.MergeLabels(configMap.Labels, resources.Labels(p, resources.ComponentKCP))
			configMap.Data = map[string]string{resources.CACertKey: string(kubeconfig.caData)}
			return nil
		}); err != nil {
			return platform.Result{}, fmt.Errorf("ConfigMap %s: %w", configMap.Name, err)
		}
		route.caConfigMap = configMap.Name
	}
	// Called whether the routes are managed or not: with manageRoutes
	// turned off it deletes the route and the policy an earlier pass made.
	if blocked, err := r.ensurePublicRoute(ctx, p, route); err != nil {
		return platform.Result{}, err
	} else if blocked != nil {
		return *blocked, nil
	}

	result := platform.Ready()
	if result.Message, err = r.surplusShards(ctx, p, wanted); err != nil {
		return platform.Result{}, err
	}
	return result, nil
}

// waitingOnOperator is result for a wait on an object of kcp-operator. The
// object's change reconciles the Platform when it is watched. It is not when
// kcp-operator was installed after this process started, and then the
// Platform is looked at again after a while.
func (r *reconciler) waitingOnOperator(result platform.Result) platform.Result {
	if r.watchesOperatorKinds {
		return result
	}
	return result.After(crdPollInterval)
}

// desired is one object of kcp-operator or cert-manager as it should be.
type desired struct {
	gvk  schema.GroupVersionKind
	name string
	spec map[string]any

	// available is whether KCPReady waits for the object's Available
	// condition.
	available bool

	// removePaths are fields, under spec, that are removed after spec is
	// merged in: entries of maps that merge would leave alone.
	removePaths [][]string
}

// rootShardSpec is the RootShard: kcp's first shard and the root of its PKI.
func rootShardSpec(p *operatorv1alpha1.Platform, externalHostname, frontProxyHost string, port int64, trustHash string) map[string]any {
	return map[string]any{
		"external": map[string]any{
			"hostname": externalHostname,
			"port":     port,
			// The public hostname is answered by the Gateway, with a
			// certificate kcp does not trust. The shards reach the
			// front proxy at its Service, and kcp-operator adds this
			// name to the front proxy's certificate.
			"privateHostname": frontProxyHost,
			"privatePort":     port,
		},
		"certificates": map[string]any{"issuerRef": issuerRef(p)},
		// Nothing set: the cache server embedded in the root shard.
		"cache":              map[string]any{},
		"etcd":               etcdConfig(p, ""),
		"auth":               authSpec(p),
		"extraArgs":          append([]any{cacheAPIsFeatureGate}, addonClientArgs()...),
		"extraVolumes":       addonClientVolumes(p),
		"extraVolumeMounts":  addonClientVolumeMounts(),
		"deploymentTemplate": addonTrustTemplate(trustHash),
	}
}

// addonClientArgs, addonClientVolumes and addonClientVolumeMounts give a
// shard the client certificate it presents to an add-on's server when it
// forwards a request there (the hub's --kcp-addon-client-cert-file for
// embedded kcp), and the bundle the server's certificate is verified
// against: the internal CA, which signs the Platform's own add-ons', and the
// add-on endpoint CA, which signs those of add-ons run as Instances.
func addonClientArgs() []any {
	return []any{
		"--virtual-resource-endpoint-client-cert-file=" + addonClientDir + "/" + resources.TLSCertKey,
		"--virtual-resource-endpoint-client-key-file=" + addonClientDir + "/" + resources.TLSKeyKey,
		"--virtual-resource-endpoint-ca-file=" + addonTrustDir + "/" + resources.CACertKey,
	}
}

func addonClientVolumes(p *operatorv1alpha1.Platform) []any {
	return []any{
		map[string]any{
			"name":   addonClientVolume,
			"secret": map[string]any{"secretName": resources.KCPAddonClientCertSecretName(p)},
		},
		map[string]any{
			"name":      addonTrustVolume,
			"configMap": map[string]any{"name": resources.KCPAddonTrustConfigMapName(p)},
		},
	}
}

func addonClientVolumeMounts() []any {
	return []any{
		map[string]any{
			"name":      addonClientVolume,
			"mountPath": addonClientDir,
			"readOnly":  true,
		},
		map[string]any{
			"name":      addonTrustVolume,
			"mountPath": addonTrustDir,
			"readOnly":  true,
		},
	}
}

// addonTrustTemplate is the deploymentTemplate that puts the trust bundle's
// hash on a shard's pods: kcp reads the bundle once, at start, so a new one
// has to start the pods again.
func addonTrustTemplate(trustHash string) map[string]any {
	return map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]any{resources.AnnotationKCPAddonTrustHash: trustHash},
	}}}}
}

// issuerRef is the cert-manager issuer kcp's PKI starts from:
// spec.kcp.operator.certificates.issuerRef, or the self-signed Issuer this
// package creates when the spec names none.
func issuerRef(p *operatorv1alpha1.Platform) map[string]any {
	if certificates := p.Spec.KCP.Operator.Certificates; certificates != nil && certificates.IssuerRef != nil {
		ref := certificates.IssuerRef
		group, kind := ref.Group, ref.Kind
		// The API server's defaults, for a Platform that did not pass
		// through one.
		if group == "" {
			group = CertManagerGroup
		}
		if kind == "" {
			kind = issuerGVK.Kind
		}
		return map[string]any{"group": group, "kind": kind, "name": ref.Name}
	}
	return map[string]any{"group": CertManagerGroup, "kind": issuerGVK.Kind, "name": resources.KCPIssuerName(p)}
}

// ownsIssuer is whether kcp's PKI starts from the self-signed Issuer this
// package creates: the spec names no issuer of the administrator's.
func ownsIssuer(p *operatorv1alpha1.Platform) bool {
	certificates := p.Spec.KCP.Operator.Certificates
	return certificates == nil || certificates.IssuerRef == nil
}

// imageSpec is the kcp image as kcp-operator takes one: spec.images["kcp"],
// or the fork build the hub embeds (resources.DefaultKCPImage), which has the
// flags the shards are started with. problem says why the image cannot be
// given to kcp-operator.
func imageSpec(p *operatorv1alpha1.Platform) (image map[string]any, problem string) {
	repository, tag, _, err := resources.KCPImage(p)
	if err != nil {
		return nil, err.Error()
	}
	return map[string]any{"repository": repository, "tag": tag}, ""
}

// withImage sets the kcp image on the spec of a RootShard, a Shard or a
// FrontProxy.
func withImage(spec, image map[string]any) map[string]any {
	spec["image"] = image
	return spec
}

// shardSpec is a further Shard. The Platform names one etcd for all of kcp,
// so every shard but the root one keeps its data under a prefix of its own.
func shardSpec(p *operatorv1alpha1.Platform, name, trustHash string) map[string]any {
	return map[string]any{
		"rootShard":          map[string]any{"ref": map[string]any{"name": resources.KCPRootShardName(p)}},
		"etcd":               etcdConfig(p, "/"+name),
		"auth":               authSpec(p),
		"extraArgs":          append([]any{cacheAPIsFeatureGate}, addonClientArgs()...),
		"extraVolumes":       addonClientVolumes(p),
		"extraVolumeMounts":  addonClientVolumeMounts(),
		"deploymentTemplate": addonTrustTemplate(trustHash),
	}
}

// frontProxySpec is the FrontProxy: kcp's entry point, which forwards the
// hub's paths to the hub.
// corsAllowedOrigin is the console's origin as kcp's --cors-allowed-origins
// takes it: an anchored regular expression matching that one origin.
func corsAllowedOrigin(p *operatorv1alpha1.Platform) string {
	u, err := url.Parse(p.Spec.ExternalURL)
	if err != nil || u.Host == "" {
		return "^$"
	}
	return "^" + regexp.QuoteMeta(u.Scheme+"://"+u.Host) + "$"
}

func frontProxySpec(p *operatorv1alpha1.Platform) map[string]any {
	mappings := []any{}
	for _, m := range hubMappings(resources.HubBackendURL(p), internalCADir+"/"+resources.CACertKey, frontProxyClientCert, frontProxyClientKey) {
		mappings = append(mappings, map[string]any{
			"path":              m.Path,
			"backend":           m.Backend,
			"backend_server_ca": m.BackendServerCA,
			"proxy_client_cert": m.ProxyClientCert,
			"proxy_client_key":  m.ProxyClientKey,
		})
	}
	return map[string]any{
		"rootShard":              map[string]any{"ref": map[string]any{"name": resources.KCPRootShardName(p)}},
		"auth":                   authSpec(p),
		"additionalPathMappings": mappings,
		"extraArgs": []any{
			"--shard-peer-kubeconfig=" + frontProxyShardPeerKubeconfig,
			// The hub authenticates the callers of every one of its paths
			// itself, with kcp (see hubPathPrefixes); authenticated here,
			// a request would lose the bearer the hub needs for that, and
			// a browser that has no token yet would be refused before the
			// sign-in. The mapping entries cannot say it: kcp-operator
			// renders them from a spec of its own with no such field.
			"--unauthenticated-paths=" + strings.Join(hubPathPrefixes, ","),
			// The console, on spec.externalURL, calls the API across
			// origins: the proxy answers its preflights and marks its
			// responses for that one origin, and no other.
			"--cors-allowed-origins=" + corsAllowedOrigin(p),
		},
		"extraVolumes": []any{map[string]any{
			"name":      internalCAVolume,
			"configMap": map[string]any{"name": resources.InternalCAConfigMapName(p)},
		}},
		"extraVolumeMounts": []any{map[string]any{
			"name":      internalCAVolume,
			"mountPath": internalCADir,
			"readOnly":  true,
		}},
	}
}

// kubeconfigSpec is the Kubeconfig kcp-operator issues the admin's client
// certificate for.
func kubeconfigSpec(p *operatorv1alpha1.Platform) map[string]any {
	return map[string]any{
		"target":    map[string]any{"frontProxyRef": map[string]any{"name": resources.KCPFrontProxyName(p)}},
		"username":  adminUsername,
		"groups":    []any{adminGroup},
		"validity":  adminValidity,
		"secretRef": map[string]any{"name": resources.KCPSourceKubeconfigSecretName(p)},
	}
}

// authSpec is the authentication of a shard and of the front proxy alike:
// the platform's issuer with the hub's claims and prefixes. The front proxy
// authenticates the users, and a shard answers the TokenReview the hub
// identifies its callers with, so both verify the same tokens the same way.
// kcp-operator admits OIDC only with ServiceAccount authentication on.
func authSpec(p *operatorv1alpha1.Platform) map[string]any {
	auth := map[string]any{
		"serviceAccount": map[string]any{"enabled": true},
		"oidc":           nil,
	}
	identity := p.Status.Identity
	if identity == nil {
		return auth
	}
	oidc := map[string]any{
		"issuerURL":      identity.IssuerURL,
		"clientID":       identity.ClientID,
		"usernameClaim":  oidcUsernameClaim,
		"usernamePrefix": oidcUsernamePrefix,
		"groupsClaim":    oidcGroupsClaim,
		"groupsPrefix":   oidcGroupsPrefix,
		"caFileRef":      nil,
	}
	if ref := identity.CASecretRef; ref != nil {
		oidc["caFileRef"] = map[string]any{"name": ref.Name, "key": ref.Key}
	}
	auth["oidc"] = oidc
	return auth
}

// etcdConfig is spec.kcp.operator.etcd in kcp-operator's form. The Secret of
// tlsSecretRef is the one kcp-operator expects: tls.crt, tls.key and ca.crt.
func etcdConfig(p *operatorv1alpha1.Platform, prefix string) map[string]any {
	etcd := p.Spec.KCP.Operator.Etcd
	endpoints := make([]any, 0, len(etcd.Endpoints))
	for _, endpoint := range etcd.Endpoints {
		endpoints = append(endpoints, endpoint)
	}
	config := map[string]any{"endpoints": endpoints, "tlsConfig": nil}
	if etcd.TLSSecretRef != nil {
		config["tlsConfig"] = map[string]any{"secretRef": map[string]any{"name": etcd.TLSSecretRef.Name}}
	}
	if prefix != "" {
		config["prefix"] = prefix
	}
	return config
}

// merge sets every field of want on have and returns the result. A nested
// object is merged field by field, anything else is replaced, and a nil
// removes the field. What is left alone is what the API server or another
// writer added: replacing the whole spec would undo it on every pass.
func merge(have, want map[string]any) map[string]any {
	if have == nil {
		have = map[string]any{}
	}
	for key, value := range want {
		switch value := value.(type) {
		case nil:
			delete(have, key)
		case map[string]any:
			existing, _ := have[key].(map[string]any)
			have[key] = merge(existing, value)
		default:
			have[key] = value
		}
	}
	return have
}

// notAvailable says why an object of kcp-operator is not Available yet;
// empty when it is.
func notAvailable(obj *unstructured.Unstructured) string {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		condition, ok := c.(map[string]any)
		if !ok || condition["type"] != conditionAvailable {
			continue
		}
		if condition["status"] == string(metav1.ConditionTrue) {
			return ""
		}
		if reason, _ := condition["reason"].(string); reason != "" {
			return reason
		}
	}
	if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "" {
		return phase
	}
	return "not reported yet"
}

// surplusShards names the Shards of this Platform beyond
// spec.kcp.operator.shards, for the condition's message. They are not
// deleted: a shard holds the workspaces scheduled onto it.
func (r *reconciler) surplusShards(ctx context.Context, p *operatorv1alpha1.Platform, wanted map[string]bool) (string, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(shardGVK.GroupVersion().WithKind(shardGVK.Kind + "List"))
	if err := r.deps.Client.List(ctx, list, client.InNamespace(p.Namespace), client.MatchingLabels{
		resources.LabelPlatform:  p.Name,
		resources.LabelManagedBy: resources.ManagedBy,
	}); err != nil {
		return "", fmt.Errorf("listing Shards: %w", err)
	}
	var surplus []string
	for i := range list.Items {
		if item := &list.Items[i]; metav1.IsControlledBy(item, p) && !wanted[item.GetName()] {
			surplus = append(surplus, item.GetName())
		}
	}
	if len(surplus) == 0 {
		return "", nil
	}
	sort.Strings(surplus)
	return fmt.Sprintf("spec.kcp.operator.shards is %d and these Shards are beyond it: %s. They are left running, with the workspaces on them; "+
		"removing a shard is not something the operator does", p.Spec.KCP.Operator.Shards, strings.Join(surplus, ", ")), nil
}

// kindList names kinds for a message.
func kindList(gvks []schema.GroupVersionKind) string {
	names := make([]string, 0, len(gvks))
	for _, gvk := range gvks {
		names = append(names, gvk.GroupVersion().String()+" "+gvk.Kind)
	}
	return strings.Join(names, ", ")
}
