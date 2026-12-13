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

package resources

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// An add-on deployed as an Instance of the infrastructure add-on serves its
// verbs to kcp at a host below the RuntimeCluster's add-on domain, with a
// certificate the infrastructure add-on issues it. kcp dials only a server
// whose certificate it trusts, so the add-on needs a CA to issue from and
// kcp needs to trust that CA. It is a CA of its own, not the internal one:
// whoever holds it can be an add-on's server to kcp, and the infrastructure
// add-on that holds it must not be able to be anything else. It is also
// name-constrained to the add-on domains, so not even that holds outside
// them.
//
// AddonEndpointCASecretName keeps it. KCPAddonTrustConfigMapName is what kcp
// verifies an add-on's server by: the internal CA, which signs the serving
// certificates of the Platform's own add-ons, and the add-on endpoint CA.

// AnnotationKCPAddonTrustHash is the pod template annotation that carries
// AddonEndpointTrust.Hash on kcp's pods, so that they start again with a new
// bundle.
const AnnotationKCPAddonTrustHash = operatorv1alpha1.GroupName + "/kcp-addon-trust-hash"

// AddonEndpointCASecretName is the kubernetes.io/tls Secret of the add-on
// endpoint CA: its certificate under TLSCertKey and CACertKey, its key under
// TLSKeyKey.
func AddonEndpointCASecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "addon-endpoint-ca")
}

// KCPAddonTrustConfigMapName is the ConfigMap with the bundle, under
// CACertKey, kcp verifies an add-on's server certificate against.
func KCPAddonTrustConfigMapName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-addon-trust")
}

// AddonEndpointTrust is the trust bundle as it was published.
type AddonEndpointTrust struct {
	// Bundle is the PEM bundle in KCPAddonTrustConfigMapName.
	Bundle []byte
	// Hash changes when Bundle does. kcp reads the bundle once, at start,
	// so its pods carry the hash to be restarted with a new one.
	Hash string
	// EndpointCA is whether an add-on endpoint CA exists, which it does
	// while some add-on domain does.
	EndpointCA bool
}

// AddonDomains are the domains the Platform's add-ons are served to kcp
// under, sorted: for each RuntimeCluster a PlatformAddon of the Platform
// runs on, spec.addonGateway.baseDomain, or spec.gateway.appBaseDomain
// without an add-on Gateway. A RuntimeCluster that is not there, or names
// neither, serves no add-ons.
func AddonDomains(ctx context.Context, reader client.Reader, platform *operatorv1alpha1.Platform) ([]string, error) {
	var addons operatorv1alpha1.PlatformAddonList
	if err := reader.List(ctx, &addons, client.InNamespace(platform.Namespace)); err != nil {
		return nil, fmt.Errorf("listing PlatformAddons in namespace %s: %w", platform.Namespace, err)
	}
	clusters := map[string]struct{}{}
	for i := range addons.Items {
		spec := addons.Items[i].Spec
		if spec.PlatformRef.Name != platform.Name || spec.RuntimeClusterRef == nil || spec.RuntimeClusterRef.Name == "" {
			continue
		}
		clusters[spec.RuntimeClusterRef.Name] = struct{}{}
	}
	domains := map[string]struct{}{}
	for name := range clusters {
		var cluster operatorv1alpha1.RuntimeCluster
		if err := reader.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: name}, &cluster); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("getting RuntimeCluster %s/%s: %w", platform.Namespace, name, err)
		}
		if domain := AddonDomain(&cluster); domain != "" {
			domains[domain] = struct{}{}
		}
	}
	out := make([]string, 0, len(domains))
	for domain := range domains {
		out = append(out, domain)
	}
	sort.Strings(out)
	return out, nil
}

// AddonDomain is the domain a RuntimeCluster serves add-ons under, lower
// case and without dots at the ends; empty when it serves none.
func AddonDomain(cluster *operatorv1alpha1.RuntimeCluster) string {
	domain := ""
	switch {
	case cluster.Spec.AddonGateway != nil:
		domain = cluster.Spec.AddonGateway.BaseDomain
	case cluster.Spec.Gateway != nil:
		domain = cluster.Spec.Gateway.AppBaseDomain
	}
	return strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
}

// EnsureAddonEndpointTrust keeps the add-on endpoint CA, constrained to
// domains, and publishes the bundle kcp trusts add-on servers by. A CA whose
// constraints are not domains, or that is past two thirds of its life, is
// replaced; the infrastructure add-on then issues every add-on's
// certificate again, and kcp, restarted by the bundle's hash, trusts the new
// CA. Without domains there is no add-on endpoint CA, and the bundle is the
// internal CA alone.
func (p PKI) EnsureAddonEndpointTrust(ctx context.Context, platform *operatorv1alpha1.Platform, domains []string) (*AddonEndpointTrust, error) {
	internal, err := p.ensureCA(ctx, platform)
	if err != nil {
		return nil, err
	}
	domains = normalizeDomains(domains)

	bundle := slices.Clone(internal.certPEM)
	endpoint, err := p.ensureAddonEndpointCA(ctx, platform, domains)
	if err != nil {
		return nil, err
	}
	if endpoint != nil {
		bundle = append(bytes.TrimRight(bundle, "\n"), '\n')
		bundle = append(bundle, endpoint.certPEM...)
	}

	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace: platform.Namespace, Name: KCPAddonTrustConfigMapName(platform),
	}}
	if _, err := Apply(ctx, p.Client, p.Scheme, platform, configMap, func() error {
		configMap.Labels = MergeLabels(configMap.Labels, Labels(platform, ComponentPKI))
		configMap.Data = map[string]string{CACertKey: string(bundle)}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("publishing kcp's add-on trust bundle in ConfigMap %s: %w", configMap.Name, err)
	}
	sum := sha256.Sum256(bundle)
	return &AddonEndpointTrust{Bundle: bundle, Hash: hex.EncodeToString(sum[:8]), EndpointCA: endpoint != nil}, nil
}

// ensureAddonEndpointCA returns the add-on endpoint CA for domains, issuing
// it when there is none or the one there does not fit, and deletes it when
// there are no domains (nil, nil).
func (p PKI) ensureAddonEndpointCA(ctx context.Context, platform *operatorv1alpha1.Platform, domains []string) (*authority, error) {
	key := client.ObjectKey{Namespace: platform.Namespace, Name: AddonEndpointCASecretName(platform)}
	secret := &corev1.Secret{}
	err := p.Client.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) && p.APIReader != nil {
		err = p.APIReader.Get(ctx, key, secret)
	}
	exists := err == nil
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("reading the add-on endpoint CA Secret %s: %w", key.Name, err)
	}

	if len(domains) == 0 {
		if exists {
			if err := p.Client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("deleting the add-on endpoint CA Secret %s, which no add-on domain needs: %w", key.Name, err)
			}
		}
		return nil, nil
	}

	if exists {
		if ca, err := parseCA(secret); err == nil && addonEndpointCAFits(ca.cert, domains) {
			return ca, nil
		}
	}

	certPEM, keyPEM, err := issueAddonEndpointCA(platform, domains)
	if err != nil {
		return nil, err
	}
	secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
	if _, err := Apply(ctx, p.Client, p.Scheme, platform, secret, func() error {
		secret.Labels = MergeLabels(secret.Labels, Labels(platform, ComponentPKI))
		secret.Type = corev1.SecretTypeTLS
		secret.Data = map[string][]byte{TLSCertKey: certPEM, TLSKeyKey: keyPEM, CACertKey: certPEM}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("writing the add-on endpoint CA Secret %s: %w", key.Name, err)
	}
	return parseCA(secret)
}

// addonEndpointCAFits is whether cert may stay the add-on endpoint CA for
// domains: constrained to exactly them, and not yet due for renewal.
func addonEndpointCAFits(cert *x509.Certificate, domains []string) bool {
	if !cert.PermittedDNSDomainsCritical || !slices.Equal(normalizeDomains(cert.PermittedDNSDomains), domains) {
		return false
	}
	return now().Before(renewAt(cert))
}

func issueAddonEndpointCA(platform *operatorv1alpha1.Platform, domains []string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, nil, err
	}
	start := now().Add(-clockSkew)
	template := &x509.Certificate{
		SerialNumber:                serial,
		Subject:                     pkix.Name{Organization: []string{PartOf}, CommonName: commonName(platform.Name + " add-on endpoint CA")},
		NotBefore:                   start,
		NotAfter:                    start.Add(caLifetime),
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         domains,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	return encode(der, key)
}

// normalizeDomains lower-cases, trims, de-duplicates and sorts domains.
func normalizeDomains(domains []string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, d := range domains {
		d = strings.ToLower(strings.Trim(strings.TrimSpace(d), "."))
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}
