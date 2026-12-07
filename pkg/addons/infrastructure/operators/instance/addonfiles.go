// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package instance

// What an Instance's workload reads as files besides its image, beyond the
// three bridges in bridge.go:
//
//   - Secret files. A Template declares slots under spec.values.secretFiles;
//     each slot's value names a Secret in the workspace's credentials
//     namespace, and the controller copies that Secret, every key, into the
//     runtime namespace as "<instance>-file-<slot>", which the Template
//     mounts. Only Secrets the export's claim reaches can be named (those
//     labelled for this add-on), and a workspace member who may write an
//     Instance may already read every one of them, so a slot hands a
//     workload nothing its author could not have read.
//
//   - The serving certificate of an add-on. A Template that declares
//     spec.values.railgridAddonServingSecret runs a Railgrid add-on that kcp
//     forwards requests to. kcp reaches it over TLS it terminates nowhere on
//     the way (the Template's TLSRoute is passthrough) and believes no
//     server but one whose certificate the add-on endpoint CA signed; the
//     add-on believes kcp only by the client certificate kcp presents. So
//     the controller issues the Instance a certificate for its own hostname
//     (computed here, never read from the values) from that CA, and puts the
//     CA of kcp's client certificate beside it. The key is generated here
//     and written only to the runtime cluster: the workspace never holds it.

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// secretFileAnnotation marks a runtime Secret as the copy of a secret-file
// slot, the slot its value. With the instance annotations it is how a slot
// the Template no longer declares, or the Instance no longer fills, is found
// and withdrawn.
const secretFileAnnotation = "infrastructure.railgrid.ai/secret-file"

const (
	// servingValidity is how long an add-on's serving certificate is valid,
	// and servingRenewBefore how long before it ends a new one is issued.
	// The kubelet swaps the mounted file in place and the add-on's server
	// reloads it, so a renewal restarts nothing.
	servingValidity    = 90 * 24 * time.Hour
	servingRenewBefore = 30 * 24 * time.Hour
)

// AddonEndpointCA is the CA the add-on endpoint certificates are issued from:
// one kcp trusts for the endpoints add-ons advertise (kcp's
// --virtual-resource-endpoint-ca-file, the hub's --kcp-addon-ca-file). It
// should be a CA of its own, never the one that signs kcp's client
// certificate, and name-constrained to the apps domain: whoever holds it can
// be any add-on's server to kcp at a name it permits.
type AddonEndpointCA struct {
	Cert *x509.Certificate
	Key  crypto.Signer
}

// LoadAddonEndpointCA reads the CA from a PEM certificate and its PEM key.
func LoadAddonEndpointCA(certFile, keyFile string) (*AddonEndpointCA, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, fmt.Errorf("add-on endpoint CA certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("add-on endpoint CA key: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("add-on endpoint CA: %w", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("add-on endpoint CA certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, fmt.Errorf("add-on endpoint CA certificate %s is not a CA", certFile)
	}
	key, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("add-on endpoint CA key %s cannot sign", keyFile)
	}
	return &AddonEndpointCA{Cert: cert, Key: key}, nil
}

// bridgeAddonFiles converges the secret-file copies and the serving
// certificate of an Instance. servingHost is the hostname its add-on is
// served on, empty when its Template serves none. The condition, when not
// nil, is a SecretsBridged report; renewAt is when the serving certificate
// must be issued again (zero for none).
func (c *Controller) bridgeAddonFiles(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured, slots []string, servingHost string) (*conditionSpec, time.Time, error) {
	var cond *conditionSpec
	report := func(next *conditionSpec) {
		if cond == nil {
			cond = next
		}
	}
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())

	filled := map[string]bool{}
	for _, slot := range slots {
		ref := strings.TrimSpace(nestedString(inst, "spec", "values", infrav1alpha1.SecretFilesField, slot))
		if ref == "" {
			continue
		}
		next, err := c.bridgeSecretFile(ctx, tenantClient, tenant, inst, slot, ref)
		if err != nil {
			return nil, time.Time{}, err
		}
		if next == nil {
			filled[slot] = true
		}
		report(next)
	}
	if err := c.withdrawSecretFiles(ctx, ns, inst.GetName(), filled); err != nil {
		return nil, time.Time{}, err
	}

	if servingHost == "" {
		return cond, time.Time{}, c.withdrawRuntimeSecret(ctx, ns, kro.AddonServingSecretName(inst.GetName()))
	}
	next, renewAt, err := c.issueAddonServing(ctx, tenant, inst, servingHost)
	if err != nil {
		return nil, time.Time{}, err
	}
	report(next)
	return cond, renewAt, nil
}

// secretFileValues is the field path of a slot in a message.
func secretFileValues(slot string) string {
	return "spec.values." + infrav1alpha1.SecretFilesField + "." + slot
}

// bridgeSecretFile copies the Secret ref, every key, to the slot's runtime
// Secret. A Secret that is not there, or is empty, withdraws the copy and is
// reported. A nil condition means it was copied.
func (c *Controller) bridgeSecretFile(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured, slot, ref string) (*conditionSpec, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	name := kro.SecretFileSecretName(inst.GetName(), slot)
	src := &unstructured.Unstructured{}
	src.SetGroupVersionKind(secretGVK)
	key := types.NamespacedName{Namespace: c.cfg.CredentialsNamespace, Name: ref}
	if err := tenantClient.Get(ctx, key, src); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("reading secret file %s: %w", key, err)
		}
		if err := c.withdrawRuntimeSecret(ctx, ns, name); err != nil {
			return nil, err
		}
		// The add-on's claim reaches only the Secrets labelled for it, so one
		// that exists without the label reads as not found here too.
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefNotFound,
			fmt.Sprintf("%s names Secret %s/%s, which does not exist or is not labelled %s=%s",
				secretFileValues(slot), c.cfg.CredentialsNamespace, ref, infrav1alpha1.OwnerLabel, infrav1alpha1.Owner)), nil
	}
	data, _, _ := unstructured.NestedStringMap(src.Object, "data")
	if len(data) == 0 {
		if err := c.withdrawRuntimeSecret(ctx, ns, name); err != nil {
			return nil, err
		}
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefInvalid,
			fmt.Sprintf("Secret %s/%s, named by %s, holds no data", c.cfg.CredentialsNamespace, ref, secretFileValues(slot))), nil
	}
	return conflictCondition(c.putRuntimeSecret(ctx, tenant, inst, runtimeSecret{
		name: name, secretType: secretTypeOpaque, data: data,
		annotations: map[string]string{secretFileAnnotation: slot},
	}))
}

// withdrawSecretFiles deletes the instance's secret-file copies whose slot is
// not in keep: a slot emptied, a Secret gone, a slot the Template dropped.
// The copies are found by their annotations, never by name: one instance's
// name can be another's prefix.
func (c *Controller) withdrawSecretFiles(ctx context.Context, ns, instance string, keep map[string]bool) error {
	list, err := c.cfg.Runtime.Resource(secretGVR).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(labels.Set{kro.LabelManagedBy: kro.ManagedByValue}).String(),
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing secret files in %s: %w", ns, err)
	}
	for i := range list.Items {
		item := &list.Items[i]
		ann := item.GetAnnotations()
		slot, ok := ann[secretFileAnnotation]
		if !ok || ann[infrav1alpha1.RailgridInstanceNameAnnotation] != instance || keep[slot] {
			continue
		}
		if err := c.withdrawRuntimeSecret(ctx, ns, item.GetName()); err != nil {
			return err
		}
	}
	return nil
}

// issueAddonServing keeps the instance's serving Secret holding a certificate
// for host from the add-on endpoint CA, and the CA of kcp's client
// certificate. A certificate that still names host, chains to the CA, matches
// its key and is not due for renewal is kept. Without the CA or kcp's client
// CA nothing is issued, and the instance says why.
func (c *Controller) issueAddonServing(ctx context.Context, tenant string, inst *unstructured.Unstructured, host string) (*conditionSpec, time.Time, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	name := kro.AddonServingSecretName(inst.GetName())
	if c.cfg.AddonEndpointCA == nil || len(c.cfg.KCPClientCA) == 0 {
		if err := c.withdrawRuntimeSecret(ctx, ns, name); err != nil {
			return nil, time.Time{}, err
		}
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonAddonEndpointUnavailable,
			"this Template serves an add-on to kcp, and this installation cannot issue it a serving certificate kcp trusts: "+
				"set RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE and RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE (a CA kcp's --virtual-resource-endpoint-ca-file trusts) "+
				"and RAILGRID_INFRASTRUCTURE_KCP_CLIENT_CA_FILE on the infrastructure add-on"), time.Time{}, nil
	}

	now := time.Now()
	var certPEM, keyPEM []byte
	existing, err := c.cfg.Runtime.Resource(secretGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, time.Time{}, fmt.Errorf("get serving secret %s/%s: %w", ns, name, err)
	case managedRuntimeSecret(existing):
		data, _, _ := unstructured.NestedStringMap(existing.Object, "data")
		cert, _ := base64.StdEncoding.DecodeString(data[kro.AddonServingCertKey])
		key, _ := base64.StdEncoding.DecodeString(data[kro.AddonServingKeyKey])
		if _, ok := servingCertCurrent(cert, key, c.cfg.AddonEndpointCA, host, now); ok {
			certPEM, keyPEM = cert, key
		}
	}
	if certPEM == nil {
		if certPEM, keyPEM, err = issueServingCert(c.cfg.AddonEndpointCA, host, now); err != nil {
			return nil, time.Time{}, err
		}
	}
	notAfter, ok := servingCertCurrent(certPEM, keyPEM, c.cfg.AddonEndpointCA, host, now)
	if !ok {
		// A certificate that does not verify for the host it was just issued
		// for is one the CA may not issue: its name constraints leave out
		// the apps domain. kcp would refuse it too.
		if err := c.withdrawRuntimeSecret(ctx, ns, name); err != nil {
			return nil, time.Time{}, err
		}
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonAddonEndpointUnavailable,
			fmt.Sprintf("the add-on endpoint CA cannot issue a certificate that verifies for %s (check its name constraints against the apps domain)", host)), time.Time{}, nil
	}
	err = c.putRuntimeSecret(ctx, tenant, inst, runtimeSecret{
		name: name, secretType: secretTypeOpaque,
		data: map[string]string{
			kro.AddonServingCertKey:     base64.StdEncoding.EncodeToString(certPEM),
			kro.AddonServingKeyKey:      base64.StdEncoding.EncodeToString(keyPEM),
			kro.AddonServingKCPClientCA: base64.StdEncoding.EncodeToString(c.cfg.KCPClientCA),
		},
	})
	cond, err := conflictCondition(err)
	if cond != nil || err != nil {
		return cond, time.Time{}, err
	}
	return nil, notAfter.Add(-servingRenewBefore), nil
}

// servingCertCurrent reports whether certPEM and keyPEM are a pair, the
// certificate is a server certificate for host from ca, and it is not due
// for renewal at now. It returns the certificate's end.
func servingCertCurrent(certPEM, keyPEM []byte, ca *AddonEndpointCA, host string, now time.Time) (time.Time, bool) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return time.Time{}, false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return time.Time{}, false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName: host, Roots: roots, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return time.Time{}, false
	}
	if !slices.Equal(leaf.DNSNames, []string{host}) || now.After(leaf.NotAfter.Add(-servingRenewBefore)) {
		return leaf.NotAfter, false
	}
	return leaf.NotAfter, true
}

// issueServingCert issues a server certificate for host, and nothing else,
// from ca, with a new P-256 key. It ends with the CA if the CA ends first.
func issueServingCert(ca *AddonEndpointCA, host string, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	notAfter := now.Add(servingValidity)
	if ca.Cert.NotAfter.Before(notAfter) {
		notAfter = ca.Cert.NotAfter
	}
	if !notAfter.After(now.Add(servingRenewBefore)) {
		return nil, nil, errors.New("the add-on endpoint CA expires too soon to issue a serving certificate")
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("issuing the serving certificate for %s: %w", host, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

// deleteAddonFiles removes the instance's secret-file copies and serving
// Secret at finalize.
func (c *Controller) deleteAddonFiles(ctx context.Context, tenant, srcNamespace, name string) error {
	ns := kro.RuntimeNamespace(tenant, srcNamespace)
	if err := c.withdrawSecretFiles(ctx, ns, name, nil); err != nil {
		return err
	}
	return c.withdrawRuntimeSecret(ctx, ns, kro.AddonServingSecretName(name))
}
