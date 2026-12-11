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
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// ComponentPKI labels the internal authority's Secret and ConfigMap.
const ComponentPKI = "pki"

// KCPAddonClientName is the common name of the client certificate embedded
// kcp presents to an add-on's server when it forwards a request there
// (the hub's --kcp-addon-client-cert-file). The add-on SDK believes a
// request is kcp's by this name (virtualworkspace.KCPClientName).
const KCPAddonClientName = "kcp-virtual-resources"

const (
	// caLifetime is how long the internal authority is valid. It is never
	// replaced by the operator: replacing it breaks every client that
	// trusts the old one, so that is an administrator's decision.
	caLifetime = 10 * 365 * 24 * time.Hour

	// servingCertLifetime is how long a serving certificate is valid. It is
	// issued again once two thirds of that have passed.
	servingCertLifetime = 365 * 24 * time.Hour

	// clockSkew is how far before now a certificate starts being valid, for
	// the client whose clock is behind.
	clockSkew = 5 * time.Minute
)

// now is the clock, replaced in tests.
var now = time.Now

// PKI is the Platform's internal certificate authority and the serving
// certificates it signs. It keeps nothing in memory: the authority and every
// certificate are Secrets owned by the Platform, read again on every call,
// so a call is safe to repeat and two sub-reconcilers may make the same one
// in one pass.
//
//	pki := resources.PKI{Client: deps.Client, APIReader: deps.APIReader, Scheme: deps.Scheme}
type PKI struct {
	// Client reads from the cache and writes.
	Client client.Client

	// APIReader reads from the API server. It is asked for the authority's
	// Secret when the cache does not have it, so that an authority created
	// a moment ago is found instead of a second one being attempted. Nil,
	// Client is asked.
	APIReader client.Reader

	// Scheme sets the owner references.
	Scheme *runtime.Scheme
}

// ServingCertRequest says which serving certificate is wanted.
type ServingCertRequest struct {
	// SecretName is the Secret the certificate is kept in, one of the name
	// functions of this package.
	SecretName string

	// Component labels the Secret, as in Labels.
	Component string

	// DNSNames and IPs are what the certificate is valid for. Their order
	// does not matter; a change to the set issues the certificate again.
	// At least one of the two is not empty.
	DNSNames []string
	IPs      []net.IP
	// Owner owns the Secret; nil, the Platform does.
	Owner client.Object
}

// ClientCertRequest says which client certificate is wanted.
type ClientCertRequest struct {
	// SecretName is the Secret the certificate is kept in, one of the name
	// functions of this package.
	SecretName string
	// Component labels the Secret, as in Labels.
	Component string
	// CommonName is the client's name, what a server verifies it by. A
	// change issues the certificate again.
	CommonName string
}

// ServingCert describes a serving certificate as its Secret now holds it.
type ServingCert struct {
	// SecretName is the kubernetes.io/tls Secret with TLSCertKey, TLSKeyKey
	// and CACertKey.
	SecretName string

	// CABundle is the internal authority's certificate in PEM.
	CABundle []byte

	// Hash changes when the certificate is issued again. A server that
	// reads its certificate once puts it in a pod template annotation to
	// be restarted with the new one.
	Hash string

	// RenewAt is when the certificate will be issued again by the first
	// call after it. Nothing in the cluster changes at that time, so the
	// caller that wants it renewed on time requeues for it.
	RenewAt time.Time
}

// ServiceDNSNames are the names a Service is reached by from inside the
// cluster, for a ServingCertRequest.
func ServiceDNSNames(serviceName, namespace string) []string {
	return []string{
		serviceName,
		serviceName + "." + namespace,
		serviceName + "." + namespace + ".svc",
		serviceName + "." + namespace + ".svc.cluster.local",
	}
}

// EnsureCA creates the Platform's internal authority when there is none and
// returns its certificate in PEM. An authority that exists is returned as it
// is, also when it is close to expiry, and one that cannot be read is an
// error rather than a reason to make a new one.
func (p PKI) EnsureCA(ctx context.Context, platform *operatorv1alpha1.Platform) ([]byte, error) {
	ca, err := p.ensureCA(ctx, platform)
	if err != nil {
		return nil, err
	}
	return ca.certPEM, nil
}

// CABundle returns the internal authority's certificate in PEM without
// creating anything. The error is a NotFound, as apierrors.IsNotFound sees
// it, while there is no authority yet.
func CABundle(ctx context.Context, reader client.Reader, platform *operatorv1alpha1.Platform) ([]byte, error) {
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: InternalCASecretName(platform)}, secret); err != nil {
		return nil, err
	}
	ca, err := parseCA(secret)
	if err != nil {
		return nil, err
	}
	return ca.certPEM, nil
}

// EnsureCAConfigMap publishes the internal authority's certificate in the
// ConfigMap InternalCAConfigMapName, under CACertKey, creating the authority
// when there is none. It returns the certificate in PEM.
func (p PKI) EnsureCAConfigMap(ctx context.Context, platform *operatorv1alpha1.Platform) ([]byte, error) {
	ca, err := p.ensureCA(ctx, platform)
	if err != nil {
		return nil, err
	}
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Namespace: platform.Namespace, Name: InternalCAConfigMapName(platform),
	}}
	if _, err := Apply(ctx, p.Client, p.Scheme, platform, configMap, func() error {
		configMap.Labels = MergeLabels(configMap.Labels, Labels(platform, ComponentPKI))
		configMap.Data = map[string]string{CACertKey: string(ca.certPEM)}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("publishing the internal CA in ConfigMap %s: %w", configMap.Name, err)
	}
	return ca.certPEM, nil
}

// EnsureServingCert keeps a serving certificate for the requested names in
// the requested Secret, signed by the Platform's internal authority, which
// it creates when there is none. The certificate is issued again when the
// names change, when two thirds of its lifetime have passed, and when what
// the Secret holds is not a certificate of this authority with its key. It
// is left alone otherwise, so a server is not restarted for nothing.
func (p PKI) EnsureServingCert(ctx context.Context, platform *operatorv1alpha1.Platform, req ServingCertRequest) (*ServingCert, error) {
	if req.SecretName == "" {
		return nil, errors.New("a serving certificate needs a Secret name")
	}
	dnsNames, ips := normalizeDNSNames(req.DNSNames), normalizeIPs(req.IPs)
	if len(dnsNames) == 0 && len(ips) == 0 {
		return nil, fmt.Errorf("serving certificate %s is requested for no name", req.SecretName)
	}
	owner := client.Object(platform)
	if req.Owner != nil {
		owner = req.Owner
	}
	fits := func(cert *x509.Certificate) bool {
		return equalStrings(normalizeDNSNames(cert.DNSNames), dnsNames) && equalStrings(ipStrings(cert.IPAddresses), ipStrings(ips))
	}
	issue := func(ca *authority) ([]byte, []byte, *x509.Certificate, error) {
		return issueServingCert(ca, dnsNames, ips)
	}
	cert, err := p.ensureCert(ctx, platform, owner, req.SecretName, req.Component, fits, issue)
	if err != nil {
		return nil, fmt.Errorf("serving certificate %s: %w", req.SecretName, err)
	}
	return cert, nil
}

// EnsureClientCert keeps a client certificate of the internal authority for
// req.CommonName in the kubernetes.io/tls Secret req.SecretName, owned by
// the Platform, with the authority's certificate under CACertKey, and
// issues it again when it is due.
func (p PKI) EnsureClientCert(ctx context.Context, platform *operatorv1alpha1.Platform, req ClientCertRequest) (*ServingCert, error) {
	if req.SecretName == "" || req.CommonName == "" {
		return nil, errors.New("a client certificate needs a Secret name and a common name")
	}
	fits := func(cert *x509.Certificate) bool {
		return cert.Subject.CommonName == req.CommonName && slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageClientAuth)
	}
	issue := func(ca *authority) ([]byte, []byte, *x509.Certificate, error) {
		return issueClientCert(ca, req.CommonName)
	}
	cert, err := p.ensureCert(ctx, platform, platform, req.SecretName, req.Component, fits, issue)
	if err != nil {
		return nil, fmt.Errorf("client certificate %s: %w", req.SecretName, err)
	}
	return cert, nil
}

// ensureCert keeps a certificate of the internal authority in a Secret: the
// one there stays while fits says it is the wanted one and it is not due,
// and issue makes a new one otherwise.
func (p PKI) ensureCert(ctx context.Context, platform *operatorv1alpha1.Platform, owner client.Object, secretName, component string,
	fits func(*x509.Certificate) bool, issue func(*authority) (certPEM, keyPEM []byte, cert *x509.Certificate, err error)) (*ServingCert, error) {
	ca, err := p.ensureCA(ctx, platform)
	if err != nil {
		return nil, err
	}

	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: platform.Namespace, Name: secretName}}
	var leaf *x509.Certificate
	if _, err := Apply(ctx, p.Client, p.Scheme, owner, secret, func() error {
		secret.Labels = MergeLabels(secret.Labels, Labels(platform, component))
		if secret.Type == "" {
			secret.Type = corev1.SecretTypeTLS
		}
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		leaf = currentCert(secret, ca, fits)
		if leaf == nil {
			certPEM, keyPEM, issued, err := issue(ca)
			if err != nil {
				return err
			}
			secret.Data[TLSCertKey], secret.Data[TLSKeyKey] = certPEM, keyPEM
			leaf = issued
		}
		secret.Data[CACertKey] = ca.certPEM
		return nil
	}); err != nil {
		return nil, err
	}

	sum := sha256.Sum256(secret.Data[TLSCertKey])
	return &ServingCert{
		SecretName: secret.Name,
		CABundle:   ca.certPEM,
		Hash:       hex.EncodeToString(sum[:]),
		RenewAt:    renewAt(leaf),
	}, nil
}

// authority is the internal CA as its Secret holds it.
type authority struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
}

// ensureCA reads the authority's Secret and creates it when there is none.
// The Secret is only ever created: an authority is not updated, so a second
// writer loses on the name and nothing that was signed is orphaned.
func (p PKI) ensureCA(ctx context.Context, platform *operatorv1alpha1.Platform) (*authority, error) {
	key := client.ObjectKey{Namespace: platform.Namespace, Name: InternalCASecretName(platform)}
	secret := &corev1.Secret{}
	err := p.Client.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) && p.APIReader != nil {
		// The cache may not have what another caller created in this pass.
		err = p.APIReader.Get(ctx, key, secret)
	}
	switch {
	case err == nil:
		ca, err := parseCA(secret)
		if err != nil {
			return nil, err
		}
		if !now().Before(ca.cert.NotAfter) {
			return nil, fmt.Errorf("the internal CA in Secret %s expired at %s; it is not replaced automatically, delete the Secret to have a new one issued",
				key.Name, ca.cert.NotAfter.Format(time.RFC3339))
		}
		return ca, nil
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("reading the internal CA Secret %s: %w", key.Name, err)
	}

	certPEM, keyPEM, err := issueCA(platform)
	if err != nil {
		return nil, err
	}
	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: Labels(platform, ComponentPKI)},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{TLSCertKey: certPEM, TLSKeyKey: keyPEM, CACertKey: certPEM},
	}
	if err := SetOwner(platform, secret, p.Scheme); err != nil {
		return nil, err
	}
	if err := p.Client.Create(ctx, secret); err != nil {
		// AlreadyExists is another writer having been first. The next pass
		// reads theirs.
		return nil, fmt.Errorf("creating the internal CA Secret %s: %w", key.Name, err)
	}
	return parseCA(secret)
}

// parseCA reads an authority from its Secret.
func parseCA(secret *corev1.Secret) (*authority, error) {
	cert, err := parseCertificate(secret.Data[TLSCertKey])
	if err != nil {
		return nil, fmt.Errorf("internal CA Secret %s: %s: %w", secret.Name, TLSCertKey, err)
	}
	key, err := parseKey(secret.Data[TLSKeyKey])
	if err != nil {
		return nil, fmt.Errorf("internal CA Secret %s: %s: %w", secret.Name, TLSKeyKey, err)
	}
	if !cert.IsCA || !key.PublicKey.Equal(cert.PublicKey) {
		return nil, fmt.Errorf("internal CA Secret %s does not hold a CA certificate with its key", secret.Name)
	}
	return &authority{cert: cert, key: key, certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})}, nil
}

func issueCA(platform *operatorv1alpha1.Platform) (certPEM, keyPEM []byte, err error) {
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
		SerialNumber:          serial,
		Subject:               pkix.Name{Organization: []string{PartOf}, CommonName: commonName(platform.Name + " internal CA")},
		NotBefore:             start,
		NotAfter:              start.Add(caLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	return encode(der, key)
}

func issueServingCert(ca *authority, dnsNames []string, ips []net.IP) (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	subject := ""
	if len(dnsNames) > 0 {
		subject = dnsNames[0]
	} else {
		subject = ips[0].String()
	}
	return issueCert(ca, &x509.Certificate{
		Subject:     pkix.Name{Organization: []string{PartOf}, CommonName: commonName(subject)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    dnsNames,
		IPAddresses: ips,
	})
}

// issueClientCert signs a client certificate for commonName with ca.
func issueClientCert(ca *authority, commonName string) (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	return issueCert(ca, &x509.Certificate{
		Subject:     pkix.Name{Organization: []string{PartOf}, CommonName: commonName},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
}

// issueCert signs template with ca, for a new key, with the lifetime of
// servingCertLifetime cut at the authority's own end.
func issueCert(ca *authority, template *x509.Certificate) (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	serial, err := serialNumber()
	if err != nil {
		return nil, nil, nil, err
	}
	start := now().Add(-clockSkew)
	end := start.Add(servingCertLifetime)
	if end.After(ca.cert.NotAfter) {
		end = ca.cert.NotAfter
	}
	template.SerialNumber = serial
	template.NotBefore, template.NotAfter = start, end
	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.BasicConstraintsValid = true
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, nil, nil, err
	}
	if certPEM, keyPEM, err = encode(der, key); err != nil {
		return nil, nil, nil, err
	}
	if cert, err = x509.ParseCertificate(der); err != nil {
		return nil, nil, nil, err
	}
	return certPEM, keyPEM, cert, nil
}

// currentCert returns the certificate in secret when it can stay: it is
// signed by ca, its key is with it, fits says it is the wanted one, and it
// is not yet due for renewal. It returns nil otherwise.
func currentCert(secret *corev1.Secret, ca *authority, fits func(*x509.Certificate) bool) *x509.Certificate {
	cert, err := parseCertificate(secret.Data[TLSCertKey])
	if err != nil {
		return nil
	}
	key, err := parseKey(secret.Data[TLSKeyKey])
	if err != nil || !key.PublicKey.Equal(cert.PublicKey) {
		return nil
	}
	if err := cert.CheckSignatureFrom(ca.cert); err != nil {
		return nil
	}
	if !fits(cert) {
		return nil
	}
	if !now().Before(renewAt(cert)) {
		return nil
	}
	return cert
}

// renewAt is two thirds into the certificate's lifetime.
func renewAt(cert *x509.Certificate) time.Time {
	return cert.NotBefore.Add(cert.NotAfter.Sub(cert.NotBefore) / 3 * 2)
}

func encode(der []byte, key *ecdsa.PrivateKey) (certPEM, keyPEM []byte, err error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func parseCertificate(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

func parseKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM key")
	}
	if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("key is a %T, not ECDSA", parsed)
	}
	return key, nil
}

func serialNumber() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

// commonName cuts a name to what a certificate's common name holds. The
// names a certificate is checked against are its SANs.
func commonName(name string) string {
	if len(name) > 64 {
		return name[:64]
	}
	return name
}

// normalizeDNSNames lowercases, sorts and deduplicates.
func normalizeDNSNames(names []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// normalizeIPs sorts and deduplicates.
func normalizeIPs(ips []net.IP) []net.IP {
	out := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		if !containsIP(out, ip) {
			out = append(out, ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i], out[j]) < 0 })
	return out
}

func containsIP(ips []net.IP, ip net.IP) bool {
	for _, have := range ips {
		if have.Equal(ip) {
			return true
		}
	}
	return false
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range normalizeIPs(ips) {
		out = append(out, ip.String())
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
