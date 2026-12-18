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

package portal

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
)

// OrganizationAddonsPrefix is where the console loads an organization's own
// add-on's micro-frontend from:
//
//	OrganizationAddonsPrefix + "<organization>/<add-on>/<grant>/main.js"
//
// Like AddonsPrefix it is the console's own origin and path, so the
// console's Content-Security-Policy ('self') covers it and no other address
// is ever allowed to run script there. The organization is part of the path:
// two organizations' add-ons share no address, and a grant names both.
//
// The console's <script> element sends no credential, so the request cannot
// say who is asking. The grant does: the extensions virtual workspace, which
// knows the caller, decides whether they may run the add-on's code and, if
// so, answers with an address carrying a grant (AddonBinding status.ui).
// A grant is an HMAC under a key only the hub holds, over the organization,
// the add-on, the digest of the exact main.js it was issued for, and a short
// expiry. The handler serves main.js only while the add-on's current bytes
// still have that digest, so the address serves those bytes and no others,
// and the console pins them again with Subresource Integrity.
//
// Only main.js is served for an organization's add-on: it is the one file
// the approval names, and a second script file would be code nobody
// approved. The bundle carries everything else (styles, images) inside it.
const OrganizationAddonsPrefix = "/organization-addons/"

const (
	// addonScriptGrantTTL is how long an address the extensions virtual
	// workspace hands out stays good. It is long enough to load the script,
	// and short, because an address cannot be revoked: a withdrawn approval
	// takes effect for new loads once the addresses given out expire.
	addonScriptGrantTTL = 5 * time.Minute
	// addonBundleTTL is how long a read of an add-on's main.js is reused. A
	// development add-on is rebuilt often, and the next look at its binding
	// sees the new build after at most this long.
	addonBundleTTL = 3 * time.Second
	// maxAddonScriptBytes bounds main.js: the hub holds it in memory to
	// digest and serve it.
	maxAddonScriptBytes = 16 << 20
	// grantMAC is the domain of the grant's HMAC.
	grantMAC = "railgrid-addon-ui-grant-v1"
	// maxCachedBundles bounds how many org/add-on bundles stay in memory for
	// TTL reuse and conditional If-None-Match revalidation.
	maxCachedBundles = 256
)

// AddonBundle is an add-on's main.js as the hub read it.
type AddonBundle struct {
	Script     []byte
	ScriptGzip []byte
	// Digest is the Subresource Integrity digest of Script,
	// "sha384-<base64>".
	Digest string
	ETag   string
}

type cachedBundleEntry struct {
	bundle     *AddonBundle
	expiresAt  time.Time
	lastAccess time.Time
}

type bundleCall struct {
	done   chan struct{}
	bundle *AddonBundle
	err    error
}

// OrganizationAddonUI says where an organization's add-on reads its
// micro-frontend from: nil for one that is no add-on of the organization
// with a micro-frontend.
type OrganizationAddonUI func(ctx context.Context, org, name string) (*AddonUIFiles, error)

// OrganizationAddons reads and serves the micro-frontends of organizations'
// own add-ons. It exists only when the platform allows them (the hub's
// --organization-addon-ui); who may run one is the extensions virtual
// workspace's decision, carried here as a grant.
type OrganizationAddons struct {
	files OrganizationAddonUI
	// key returns the key grants are signed with. Every replica of the hub
	// reads the same one, so an address issued by one is served by all.
	key      func(ctx context.Context) ([]byte, error)
	now      func() time.Time
	mu       sync.Mutex
	bundles  map[string]cachedBundleEntry
	inflight map[string]*bundleCall
}

// NewOrganizationAddons returns the organizations' add-on micro-frontends,
// read through files and granted under key.
func NewOrganizationAddons(files OrganizationAddonUI, key func(ctx context.Context) ([]byte, error)) *OrganizationAddons {
	return &OrganizationAddons{
		files:    files,
		key:      key,
		now:      time.Now,
		bundles:  make(map[string]cachedBundleEntry),
		inflight: make(map[string]*bundleCall),
	}
}

// Bundle reads the add-on's main.js as it is now: nil for an add-on without
// a micro-frontend.
func (o *OrganizationAddons) Bundle(ctx context.Context, org, name string) (*AddonBundle, error) {
	return o.bundle(ctx, org, name, true)
}

func (o *OrganizationAddons) bundle(ctx context.Context, org, name string, cached bool) (*AddonBundle, error) {
	key := org + "/" + name
	now := o.now()

	o.mu.Lock()
	entry, hasPrev := o.bundles[key]
	if cached && hasPrev && now.Before(entry.expiresAt) {
		entry.lastAccess = now
		o.bundles[key] = entry
		o.mu.Unlock()
		return entry.bundle, nil
	}
	if call, ok := o.inflight[key]; ok {
		o.mu.Unlock()
		select {
		case <-call.done:
			return call.bundle, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &bundleCall{done: make(chan struct{})}
	o.inflight[key] = call
	o.mu.Unlock()

	var prev *AddonBundle
	if hasPrev {
		prev = entry.bundle
	}
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	var b *AddonBundle
	files, err := o.files(fetchCtx, org, name)
	if err == nil && files != nil {
		b, err = readAddonScript(fetchCtx, files, prev)
	}

	o.mu.Lock()
	if err == nil {
		if b != nil {
			o.storeBundleLocked(key, b, o.now())
		} else {
			delete(o.bundles, key)
		}
	}
	call.bundle, call.err = b, err
	delete(o.inflight, key)
	close(call.done)
	o.mu.Unlock()

	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return b, err
}

func (o *OrganizationAddons) storeBundleLocked(key string, b *AddonBundle, now time.Time) {
	if _, exists := o.bundles[key]; !exists && len(o.bundles) >= maxCachedBundles {
		var oldestKey string
		var oldestTime time.Time
		for k, e := range o.bundles {
			if oldestKey == "" || e.lastAccess.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.lastAccess
			}
		}
		if oldestKey != "" {
			delete(o.bundles, oldestKey)
		}
	}
	o.bundles[key] = cachedBundleEntry{
		bundle:     b,
		expiresAt:  now.Add(addonBundleTTL),
		lastAccess: now,
	}
}

// readAddonScript reads main.js, as the hub. nil when there is none.
func readAddonScript(ctx context.Context, files *AddonUIFiles, prev *AddonBundle) (*AddonBundle, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, files.URL.JoinPath(addonScript).String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if prev != nil && prev.ETag != "" {
		req.Header.Set("If-None-Match", prev.ETag)
	}
	resp, err := (&http.Client{Transport: files.Transport, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("reading the add-on's %s: %w", addonScript, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified && prev != nil:
		return prev, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("reading the add-on's %s: HTTP %d", addonScript, resp.StatusCode)
	}
	script, err := io.ReadAll(io.LimitReader(resp.Body, maxAddonScriptBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the add-on's %s: %w", addonScript, err)
	}
	if len(script) > maxAddonScriptBytes {
		return nil, fmt.Errorf("the add-on's %s is larger than %d bytes", addonScript, maxAddonScriptBytes)
	}
	return &AddonBundle{
		Script:     script,
		ScriptGzip: compressGzipBytes(script),
		Digest:     ScriptDigest(script),
		ETag:       strings.TrimSpace(resp.Header.Get("ETag")),
	}, nil
}

func compressGzipBytes(raw []byte) []byte {
	if len(raw) < 256 {
		return nil
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		return nil
	}
	if err := gw.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(raw) {
		return nil
	}
	return buf.Bytes()
}

func requestAcceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if q, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok && (q == "0" || q == "0.0" || q == "0.00" || q == "0.000") {
			return false
		}
		return true
	}
	return false
}

// addonScript is the one file of an organization's add-on the hub serves.
const addonScript = "main.js"

// ScriptDigest is the Subresource Integrity digest of script, as the
// console's integrity attribute names it.
func ScriptDigest(script []byte) string {
	sum := sha512.Sum384(script)
	return "sha384-" + base64.StdEncoding.EncodeToString(sum[:])
}

// ScriptPath is the address, below the console's origin, at which the
// caller's console loads the add-on's main.js of the given digest. The
// caller decides who gets one: whoever holds it may load those bytes until
// it expires.
func (o *OrganizationAddons) ScriptPath(ctx context.Context, org, name, digest string) (string, error) {
	sum, ok := digestSum(digest)
	if !ok {
		return "", fmt.Errorf("%q is no sha384 digest", digest)
	}
	key, err := o.key(ctx)
	if err != nil {
		return "", err
	}
	token := make([]byte, 8, 8+len(sum)+sha256.Size)
	binary.BigEndian.PutUint64(token, uint64(o.now().Add(addonScriptGrantTTL).Unix()))
	token = append(token, sum...)
	token = append(token, grantSignature(key, org, name, token)...)
	return OrganizationAddonsPrefix + org + "/" + name + "/" + base64.RawURLEncoding.EncodeToString(token) + "/" + addonScript, nil
}

// grantSignature signs a grant's expiry and digest for org's add-on name.
func grantSignature(key []byte, org, name string, expiryAndSum []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(grantMAC + "\x00" + org + "\x00" + name + "\x00"))
	mac.Write(expiryAndSum)
	return mac.Sum(nil)
}

// verifyGrant returns the digest a grant for org's add-on name was issued
// for, or false for one that is malformed, forged, for another add-on or
// expired.
func (o *OrganizationAddons) verifyGrant(ctx context.Context, org, name, grant string) (string, bool, error) {
	token, err := base64.RawURLEncoding.DecodeString(grant)
	if err != nil || len(token) != 8+sha512.Size384+sha256.Size {
		return "", false, nil
	}
	key, err := o.key(ctx)
	if err != nil {
		return "", false, err
	}
	signed, signature := token[:8+sha512.Size384], token[8+sha512.Size384:]
	if !hmac.Equal(signature, grantSignature(key, org, name, signed)) {
		return "", false, nil
	}
	if expiry := int64(binary.BigEndian.Uint64(signed[:8])); o.now().Unix() > expiry {
		return "", false, nil
	}
	return "sha384-" + base64.StdEncoding.EncodeToString(signed[8:]), true, nil
}

// digestSum is the hash a "sha384-<base64>" digest names.
func digestSum(digest string) ([]byte, bool) {
	encoded, ok := strings.CutPrefix(digest, "sha384-")
	if !ok {
		return nil, false
	}
	sum, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sum) != sha512.Size384 {
		return nil, false
	}
	return sum, true
}

// handler serves OrganizationAddonsPrefix: main.js of an organization's
// add-on, to whoever holds a grant for its current bytes. Everything that is
// not such a request is NotFound, saying nothing about why.
func (o *OrganizationAddons) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, OrganizationAddonsPrefix), "/")
		if len(parts) != 4 || parts[3] != addonScript ||
			len(validation.IsDNS1123Label(parts[0])) > 0 || len(validation.IsDNS1123Label(parts[1])) > 0 {
			http.NotFound(w, r)
			return
		}
		org, name, grant := parts[0], parts[1], parts[2]
		logger := klog.FromContext(r.Context()).WithValues("organization", org, "addon", name)
		digest, ok, err := o.verifyGrant(r.Context(), org, name, grant)
		if err != nil {
			logger.Error(err, "Verifying an add-on script grant")
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		// Read now, not remembered: what is served is the add-on's current
		// main.js, and only if it is the granted build.
		bundle, err := o.bundle(r.Context(), org, name, false)
		if err != nil {
			logger.Error(err, "Reading an add-on's micro-frontend")
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			return
		}
		// A build other than the granted one is not what the caller may run.
		if bundle == nil || bundle.Digest != digest {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		// The address is the grant: nothing is to keep it, or the bytes.
		w.Header().Set("Cache-Control", "no-store")
		// Only the console's own document loads it.
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		if r.Method == http.MethodGet && r.Header.Get("Range") == "" && requestAcceptsGzip(r) && len(bundle.ScriptGzip) > 0 {
			w.Header().Set("Vary", "Accept-Encoding")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(bundle.ScriptGzip)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bundle.ScriptGzip)
			return
		}
		http.ServeContent(w, r, addonScript, time.Time{}, bytes.NewReader(bundle.Script))
	})
}
