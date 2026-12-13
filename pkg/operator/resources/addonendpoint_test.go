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
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// bundleCerts parses every certificate of a PEM bundle.
func bundleCerts(t *testing.T, bundle []byte) []*x509.Certificate {
	t.Helper()
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, bundle = pem.Decode(bundle)
		if block == nil {
			return certs
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("bundle: %v", err)
		}
		certs = append(certs, cert)
	}
}

// signLeaf issues a serving certificate for host from the CA in secret, the
// way the infrastructure add-on does.
func signLeaf(t *testing.T, secret *corev1.Secret, host string) *x509.Certificate {
	t.Helper()
	ca, err := parseCA(secret)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestAddonEndpointTrust(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	pki := PKI{Client: c, APIReader: c, Scheme: scheme}
	internal, err := pki.EnsureCA(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}
	trustMap := func() string {
		var configMap corev1.ConfigMap
		if err := c.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: KCPAddonTrustConfigMapName(platform)}, &configMap); err != nil {
			t.Fatal(err)
		}
		if !controlledBy(&configMap, platform) {
			t.Error("the trust bundle ConfigMap is not owned by the Platform")
		}
		return configMap.Data[CACertKey]
	}

	// No add-on domain: no endpoint CA, kcp trusts the internal CA alone.
	none, err := pki.EnsureAddonEndpointTrust(ctx, platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	if none.EndpointCA || string(none.Bundle) != string(internal) || trustMap() != string(internal) {
		t.Fatalf("without add-on domains the bundle is not the internal CA alone: %+v", none)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: AddonEndpointCASecretName(platform)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("an add-on endpoint CA exists without add-on domains: %v", err)
	}

	// A domain: a CA of its own, constrained to it, next to the internal one.
	first, err := pki.EnsureAddonEndpointTrust(ctx, platform, []string{"Addons.Example.com."})
	if err != nil {
		t.Fatal(err)
	}
	if !first.EndpointCA || first.Hash == none.Hash || trustMap() != string(first.Bundle) {
		t.Fatalf("with a domain: %+v", first)
	}
	certs := bundleCerts(t, first.Bundle)
	if len(certs) != 2 {
		t.Fatalf("the bundle holds %d certificates, want the internal and the endpoint CA", len(certs))
	}
	secret := getSecret(t, c, platform, AddonEndpointCASecretName(platform))
	if !controlledBy(secret, platform) || secret.Type != corev1.SecretTypeTLS {
		t.Errorf("endpoint CA Secret: type %s, owned %v", secret.Type, controlledBy(secret, platform))
	}
	endpoint := bundleCerts(t, secret.Data[TLSCertKey])[0]
	if !endpoint.IsCA || !endpoint.PermittedDNSDomainsCritical || !slices.Equal(endpoint.PermittedDNSDomains, []string{"addons.example.com"}) {
		t.Errorf("endpoint CA: IsCA %v, constraints %v critical %v", endpoint.IsCA, endpoint.PermittedDNSDomains, endpoint.PermittedDNSDomainsCritical)
	}
	if endpoint.Equal(certs[0]) || !endpoint.Equal(certs[1]) {
		t.Error("the bundle is not the internal CA followed by the endpoint CA")
	}

	// What the endpoint CA signs verifies against the bundle below the
	// domain, and nowhere else.
	roots := x509.NewCertPool()
	for _, cert := range certs {
		roots.AddCert(cert)
	}
	inside := signLeaf(t, secret, "my-addon-0123456789ab.addons.example.com")
	if _, err := inside.Verify(x509.VerifyOptions{Roots: roots, DNSName: inside.DNSNames[0]}); err != nil {
		t.Errorf("a certificate below the add-on domain does not verify: %v", err)
	}
	outside := signLeaf(t, secret, "console.example.com")
	if _, err := outside.Verify(x509.VerifyOptions{Roots: roots, DNSName: outside.DNSNames[0]}); err == nil {
		t.Error("the endpoint CA signs a certificate kcp trusts outside the add-on domain")
	}

	// The same domains again change nothing.
	again, err := pki.EnsureAddonEndpointTrust(ctx, platform, []string{"addons.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Hash != first.Hash {
		t.Error("the trust bundle changed although the add-on domains did not")
	}

	// Other domains: a new CA, constrained to them.
	moved, err := pki.EnsureAddonEndpointTrust(ctx, platform, []string{"b.example.com", "a.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Hash == first.Hash {
		t.Error("the trust bundle did not change with the add-on domains")
	}
	replaced := bundleCerts(t, getSecret(t, c, platform, AddonEndpointCASecretName(platform)).Data[TLSCertKey])[0]
	if replaced.Equal(endpoint) || !slices.Equal(replaced.PermittedDNSDomains, []string{"a.example.com", "b.example.com"}) {
		t.Errorf("after the domains changed the endpoint CA is constrained to %v", replaced.PermittedDNSDomains)
	}

	// No domains any more: the CA goes.
	if _, err := pki.EnsureAddonEndpointTrust(ctx, platform, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: AddonEndpointCASecretName(platform)}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("the endpoint CA outlived the last add-on domain: %v", err)
	}
	if trustMap() != string(internal) {
		t.Error("the bundle still names the endpoint CA after it went")
	}
}

func TestAddonDomains(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	addon := func(name, cluster, platformName string) *operatorv1alpha1.PlatformAddon {
		a := &operatorv1alpha1.PlatformAddon{ObjectMeta: metav1.ObjectMeta{Namespace: platform.Namespace, Name: name}}
		a.Spec.PlatformRef.Name = platformName
		if cluster != "" {
			a.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: cluster}
		}
		return a
	}
	cluster := func(name string, spec operatorv1alpha1.RuntimeClusterSpec) *operatorv1alpha1.RuntimeCluster {
		return &operatorv1alpha1.RuntimeCluster{ObjectMeta: metav1.ObjectMeta{Namespace: platform.Namespace, Name: name}, Spec: spec}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		platform,
		addon("infrastructure", "dev", platform.Name),
		addon("edge", "apps-only", platform.Name),
		addon("ai", "", platform.Name),
		addon("other", "foreign", "another-platform"),
		addon("gone", "missing", platform.Name),
		cluster("dev", operatorv1alpha1.RuntimeClusterSpec{
			Gateway:      &operatorv1alpha1.RuntimeClusterGateway{Name: "tunnel", Namespace: "cfgate", AppBaseDomain: "dev.example.app"},
			AddonGateway: &operatorv1alpha1.RuntimeClusterAddonGateway{Name: "addons", Namespace: "envoy", BaseDomain: "addons.dev.example.app."},
		}),
		cluster("apps-only", operatorv1alpha1.RuntimeClusterSpec{
			Gateway: &operatorv1alpha1.RuntimeClusterGateway{Name: "tunnel", Namespace: "cfgate", AppBaseDomain: "Apps.Example.App"},
		}),
		cluster("foreign", operatorv1alpha1.RuntimeClusterSpec{
			Gateway: &operatorv1alpha1.RuntimeClusterGateway{Name: "g", Namespace: "n", AppBaseDomain: "foreign.example.app"},
		}),
	).Build()

	got, err := AddonDomains(ctx, c, platform)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"addons.dev.example.app", "apps.example.app"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("add-on domains %v, want %v", got, want)
	}
}
