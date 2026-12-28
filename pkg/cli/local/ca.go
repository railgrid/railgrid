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

package local

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The files of the local CA, in the CA directory, and of the Gateway's
// serving certificate, in the state directory. ca.crt is what the browser
// and the railgrid command line are told to trust.
const (
	caCertFile  = "ca.crt"
	caKeyFile   = "ca.key"
	tlsCertFile = "tls.crt"
	tlsKeyFile  = "tls.key"
	// caCommonName names the CA in trust stores, where people look for it.
	caCommonName = "railgrid local CA"
)

// renewal says what gatewayCertificate made anew.
type renewal struct {
	// ca says the CA was made anew: whatever trusted the old one has to
	// be told to trust this one.
	ca bool
}

// ensureCA makes the CA of caDir when there is none, or none that is good for
// another month.
func ensureCA(caDir string) (made bool, err error) {
	if err := os.MkdirAll(caDir, 0o700); err != nil {
		return false, err
	}
	caCert, _, err := loadCA(caDir)
	if err != nil || caCert != nil {
		return false, err
	}
	if _, _, err := newCA(caDir); err != nil {
		return false, err
	}
	return true, nil
}

// gatewayCertificate makes a serving certificate for names in dir, signed by
// the CA of caDir, which it makes when there is none. A certificate already
// there is kept while it chains to that CA, is good for another day, covers
// every name and has its key. The CA outlives the clusters (local down keeps
// it), so that trusting it once is enough.
func gatewayCertificate(caDir, dir string, names []string) (renewal, error) {
	var r renewal
	for _, d := range []string{caDir, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return r, err
		}
	}
	if certificateCovers(caDir, dir, names) {
		return r, nil
	}

	caCert, caKey, err := loadCA(caDir)
	if err != nil {
		return r, err
	}
	if caCert == nil {
		if caCert, caKey, err = newCA(caDir); err != nil {
			return r, err
		}
		r.ca = true
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return r, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: names[0]},
		DNSNames:     names,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
	if err != nil {
		return r, err
	}
	// The key first: a certificate whose key is not there yet does not
	// count (certificateCovers), so a run stopped between the two writes
	// makes both again.
	if err := writeKey(filepath.Join(dir, tlsKeyFile), key); err != nil {
		return r, err
	}
	return r, writePEM(filepath.Join(dir, tlsCertFile), "CERTIFICATE", der, 0o644)
}

func newCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: caCommonName, Organization: []string{"railgrid local"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		// Trusted as a root, it could otherwise sign for any name: a
		// stolen ca.key would then be good for every site. It signs for
		// the local names only.
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         []string{localDomain},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	if err := writeKey(filepath.Join(dir, caKeyFile), key); err != nil {
		return nil, nil, err
	}
	if err := writePEM(filepath.Join(dir, caCertFile), "CERTIFICATE", der, 0o644); err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

// loadCA reads the CA of dir; nil when there is none, when it expires within
// a month, or when its key is not the certificate's (a run stopped between
// writing the two).
func loadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, err := readCertificate(filepath.Join(dir, caCertFile))
	if err != nil || cert == nil {
		return nil, nil, err
	}
	key, err := readKey(filepath.Join(dir, caKeyFile))
	if err != nil || key == nil {
		return nil, nil, err
	}
	// A CA made before the name constraint is replaced too.
	if time.Now().AddDate(0, 1, 0).After(cert.NotAfter) || !key.PublicKey.Equal(cert.PublicKey) ||
		!slices.Equal(cert.PermittedDNSDomains, []string{localDomain}) {
		return nil, nil, nil
	}
	return cert, key, nil
}

// readCertificate reads a PEM certificate; nil when the file is not there or
// does not parse.
func readCertificate(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil //nolint:nilerr // an unusable certificate is replaced
	}
	return cert, nil
}

// readKey reads a PEM EC key; nil when the file is not there or does not
// parse.
func readKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, nil
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, nil //nolint:nilerr // an unusable key is replaced
	}
	return key, nil
}

// servingCertificate is the CA of caDir and the serving certificate of dir;
// ok is false when either is missing, does not parse, or the serving
// certificate's key is not there.
func servingCertificate(caDir, dir string) (ca, cert *x509.Certificate, ok bool) {
	ca, _, err := loadCA(caDir)
	if err != nil || ca == nil {
		return nil, nil, false
	}
	cert, err = readCertificate(filepath.Join(dir, tlsCertFile))
	if err != nil || cert == nil {
		return nil, nil, false
	}
	key, err := readKey(filepath.Join(dir, tlsKeyFile))
	if err != nil || key == nil || !key.PublicKey.Equal(cert.PublicKey) {
		return nil, nil, false
	}
	return ca, cert, true
}

// certificateCovers says whether the serving certificate of dir chains to
// the CA of caDir and is valid for another day and for every one of names.
func certificateCovers(caDir, dir string, names []string) bool {
	ca, cert, ok := servingCertificate(caDir, dir)
	if !ok || time.Now().Add(24*time.Hour).After(cert.NotAfter) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, name := range names {
		// A wildcard name is checked as one host below it.
		if rest, ok := strings.CutPrefix(name, "*."); ok {
			name = "probe." + rest
		}
		if _, err := cert.Verify(x509.VerifyOptions{DNSName: name, Roots: roots}); err != nil {
			return false
		}
	}
	return true
}

// certificateTrusted says whether this machine's trust store accepts the
// serving certificate of dir for host: whether the CA of caDir was added to
// it. The verification is the system's (the keychain's trust settings on
// macOS, the certificate bundle on Linux), so a yes is the system's yes; a
// no may also be a file that is missing, and then the trust step is shown to
// someone who does not need it, which costs them nothing.
func certificateTrusted(caDir, dir, host string) bool {
	ca, cert, ok := servingCertificate(caDir, dir)
	if !ok {
		return false
	}
	// The CA is offered for building the chain only. No Roots: the
	// system's.
	chain := x509.NewCertPool()
	chain.AddCert(ca)
	_, err := cert.Verify(x509.VerifyOptions{DNSName: host, Intermediates: chain})
	return err == nil
}

// caTrusted says whether this machine's trust store has the CA of caDir.
func caTrusted(caDir string) bool {
	ca, _, err := loadCA(caDir)
	if err != nil || ca == nil {
		return false
	}
	_, err = ca.Verify(x509.VerifyOptions{})
	return err == nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("reading random bytes: %v", err))
	}
	return n
}

func writeKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePEM(path, "EC PRIVATE KEY", der, 0o600)
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return writeFileAtomic(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
