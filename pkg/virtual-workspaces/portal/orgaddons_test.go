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
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/utils/lru"
)

// orgAddonUpstream is kcp serving one organization add-on's ui resource:
// o1's addon-1, whose main.js the test rewrites.
type orgAddonUpstream struct {
	mu     sync.Mutex
	script string
	seen   http.Header
	server *httptest.Server
}

func newOrgAddonUpstream(t *testing.T) *orgAddonUpstream {
	u := &orgAddonUpstream{script: "build 1"}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.seen = r.Header.Clone()
		if r.URL.Path != "/clusters/root:o1:addon-1/apis/widgets.example.com/v1/ui/main.js" {
			http.Error(w, `{"kind":"Status","message":"not found detail"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(u.script))
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *orgAddonUpstream) set(script string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.script = script
}

func (u *orgAddonUpstream) files(_ context.Context, org, name string) (*AddonUIFiles, error) {
	if org != "o1" || name != "addon-1" {
		return nil, nil
	}
	base, err := url.Parse(u.server.URL + "/clusters/root:o1:addon-1/apis/widgets.example.com/v1/ui")
	if err != nil {
		return nil, err
	}
	return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
}

func staticKey(context.Context) ([]byte, error) { return []byte(strings.Repeat("k", 32)), nil }

// An organization's add-on's main.js is served only at an address the hub
// granted, only while its bytes are the granted ones, and only for the
// organization and add-on the grant names.
func TestOrganizationAddonScript(t *testing.T) {
	t.Parallel()
	upstream := newOrgAddonUpstream(t)
	addons := NewOrganizationAddons(upstream.files, staticKey)
	now := time.Unix(1_800_000_000, 0)
	addons.now = func() time.Time { return now }
	handler, err := New(Options{DevURL: "http://127.0.0.1:1", OrganizationAddons: addons})
	if err != nil {
		t.Fatal(err)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://kcp"+path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	ctx := context.Background()

	bundle, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || bundle == nil || string(bundle.Script) != "build 1" || bundle.Digest != ScriptDigest([]byte("build 1")) {
		t.Fatalf("the bundle: %+v %v", bundle, err)
	}
	if !strings.HasPrefix(bundle.Digest, "sha384-") {
		t.Fatalf("the digest %q is no Subresource Integrity digest", bundle.Digest)
	}
	if none, err := addons.Bundle(ctx, "o2", "addon-1"); none != nil || err != nil {
		t.Fatalf("another organization's add-on of the name: %+v %v", none, err)
	}
	path, err := addons.ScriptPath(ctx, "o1", "addon-1", bundle.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, OrganizationAddonsPrefix+"o1/addon-1/") || !strings.HasSuffix(path, "/main.js") {
		t.Fatalf("the address %q", path)
	}

	got := get(http.MethodGet, path)
	if got.Code != http.StatusOK || got.Body.String() != "build 1" {
		t.Fatalf("the granted script: %d %q", got.Code, got.Body.String())
	}
	if ct := got.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Fatalf("Content-Type %q", ct)
	}
	if got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("Content-Security-Policy") == "" ||
		got.Header().Get("X-Content-Type-Options") != "nosniff" || got.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("response headers: %v", got.Header())
	}
	if upstream.seen.Get("Authorization") != "" {
		t.Fatalf("the caller's credential went upstream: %v", upstream.seen)
	}
	if got := get(http.MethodHead, path); got.Code != http.StatusOK {
		t.Fatalf("HEAD: %d", got.Code)
	}

	grant := strings.Split(strings.TrimPrefix(path, OrganizationAddonsPrefix), "/")[2]
	token, _ := base64.RawURLEncoding.DecodeString(grant)
	forged := append([]byte{}, token...)
	forged[len(forged)-1] ^= 1
	for what, p := range map[string]string{
		"another organization":        OrganizationAddonsPrefix + "o2/addon-1/" + grant + "/main.js",
		"another add-on":              OrganizationAddonsPrefix + "o1/addon-2/" + grant + "/main.js",
		"another file":                OrganizationAddonsPrefix + "o1/addon-1/" + grant + "/chunk.js",
		"a forged grant":              OrganizationAddonsPrefix + "o1/addon-1/" + base64.RawURLEncoding.EncodeToString(forged) + "/main.js",
		"no grant":                    OrganizationAddonsPrefix + "o1/addon-1/main.js",
		"a garbled grant":             OrganizationAddonsPrefix + "o1/addon-1/!!/main.js",
		"a dot segment":               OrganizationAddonsPrefix + "o1/addon-1/" + grant + "/../main.js",
		"a deeper path":               OrganizationAddonsPrefix + "o1/addon-1/" + grant + "/x/main.js",
		"an organization not a label": OrganizationAddonsPrefix + "O1/addon-1/" + grant + "/main.js",
	} {
		if got := get(http.MethodGet, p); got.Code != http.StatusNotFound || strings.Contains(got.Body.String(), "build") {
			t.Errorf("%s: %d %q, want 404", what, got.Code, got.Body.String())
		}
	}
	if code := get(http.MethodPost, path).Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", code)
	}

	// A new build: the grant was for the old bytes, which are gone.
	upstream.set("build 2")
	if got := get(http.MethodGet, path); got.Code != http.StatusNotFound {
		t.Fatalf("the old grant after a new build: %d %q", got.Code, got.Body.String())
	}
	bundle, err = addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || string(bundle.Script) != "build 2" {
		t.Fatalf("the new bundle: %+v %v", bundle, err)
	}
	newPath, _ := addons.ScriptPath(ctx, "o1", "addon-1", bundle.Digest)
	if got := get(http.MethodGet, newPath); got.Code != http.StatusOK || got.Body.String() != "build 2" {
		t.Fatalf("the new grant: %d %q", got.Code, got.Body.String())
	}

	// Expired.
	now = now.Add(addonScriptGrantTTL + time.Second)
	if got := get(http.MethodGet, newPath); got.Code != http.StatusNotFound {
		t.Fatalf("an expired grant: %d", got.Code)
	}
	if _, err := addons.ScriptPath(ctx, "o1", "addon-1", "sha256-abc"); err == nil {
		t.Fatal("a grant for no sha384 digest")
	}
}

// Without the platform switch the prefix is still the hub's: it never falls
// through to the console's router.
func TestOrganizationAddonsOff(t *testing.T) {
	t.Parallel()
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("console")) }))
	t.Cleanup(console.Close)
	handler, err := New(Options{DevURL: console.URL})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://kcp"+OrganizationAddonsPrefix+"o1/addon-1/g/main.js", nil))
	if recorder.Code != http.StatusNotFound || strings.Contains(recorder.Body.String(), "console") {
		t.Fatalf("%d %q, want 404", recorder.Code, recorder.Body.String())
	}
}

func TestOrganizationAddonRevalidationSingleflightAndGzip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	script := strings.Repeat("console.log('worksuite');\n", 40)
	etag := `W/"rev-1"`

	var (
		mu          sync.Mutex
		hits        int
		ifNoneMatch []string
		gate        = make(chan struct{})
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		inm := r.Header.Get("If-None-Match")
		ifNoneMatch = append(ifNoneMatch, inm)
		mu.Unlock()

		<-gate
		if inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(script))
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	addons := NewOrganizationAddons(func(_ context.Context, org, name string) (*AddonUIFiles, error) {
		if org != "o1" || name != "addon-1" {
			return nil, nil
		}
		return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
	}, staticKey)
	now := time.Unix(1_800_000_000, 0)
	addons.now = func() time.Time { return now }

	handler, err := New(Options{DevURL: "http://127.0.0.1:1", OrganizationAddons: addons})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent cold Bundle calls coalesce into one upstream fetch.
	var wg sync.WaitGroup
	var b0 *AddonBundle
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			b, err := addons.Bundle(ctx, "o1", "addon-1")
			if err != nil || b == nil || string(b.Script) != script {
				t.Errorf("bundle %d: err=%v", idx, err)
				return
			}
			if idx == 0 {
				b0 = b
			}
		}(i)
	}
	close(gate)
	wg.Wait()
	gate = make(chan struct{})
	close(gate)

	mu.Lock()
	if hits != 1 {
		mu.Unlock()
		t.Fatalf("concurrent cold Bundle hits=%d, want 1", hits)
	}
	mu.Unlock()

	grantPath, err := addons.ScriptPath(ctx, "o1", "addon-1", b0.Digest)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Grant GET revalidates with If-None-Match -> 304 reused and serves gzip with Vary.
	reqGz := httptest.NewRequest(http.MethodGet, "http://kcp"+grantPath, nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	handler.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK {
		t.Fatalf("gzip grant GET: %d", recGz.Code)
	}
	if recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", recGz.Header().Get("Content-Encoding"))
	}
	if recGz.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("Vary=%q, want Accept-Encoding", recGz.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || string(decoded) != script {
		t.Fatalf("decoded gzip mismatch: err=%v len=%d", err, len(decoded))
	}

	mu.Lock()
	if len(ifNoneMatch) < 2 || ifNoneMatch[1] != etag {
		t.Fatalf("expected second upstream fetch with If-None-Match=%q, got %v", etag, ifNoneMatch)
	}
	mu.Unlock()

	// 3. gzip;q=0.0000 serves uncompressed bytes with Vary: Accept-Encoding.
	reqQZero := httptest.NewRequest(http.MethodGet, "http://kcp"+grantPath, nil)
	reqQZero.Header.Set("Accept-Encoding", "gzip;q=0.0000")
	recQZero := httptest.NewRecorder()
	handler.ServeHTTP(recQZero, reqQZero)
	if recQZero.Code != http.StatusOK || recQZero.Body.String() != script {
		t.Fatalf("q=0.0000 GET: %d len=%d", recQZero.Code, recQZero.Body.Len())
	}
	if recQZero.Header().Get("Content-Encoding") != "" {
		t.Fatalf("q=0.0000 Content-Encoding=%q, want empty", recQZero.Header().Get("Content-Encoding"))
	}
	if recQZero.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("q=0.0000 Vary=%q, want Accept-Encoding", recQZero.Header().Get("Vary"))
	}
}

func TestOrganizationAddonCacheEvictionRevalidationCancelAndRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. LRU eviction keeps the most recently accessed entry.
	var (
		mu   sync.Mutex
		hits = map[string]int{}
	)
	lruUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		name = strings.TrimSuffix(name, "/main.js")
		mu.Lock()
		hits[name]++
		mu.Unlock()
		w.Header().Set("ETag", `W/"`+name+`"`)
		_, _ = w.Write([]byte("script-" + name))
	}))
	t.Cleanup(lruUpstream.Close)
	lruBase, err := url.Parse(lruUpstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	lruAddons := NewOrganizationAddons(func(_ context.Context, _, name string) (*AddonUIFiles, error) {
		return &AddonUIFiles{URL: lruBase.JoinPath(name), Transport: http.DefaultTransport}, nil
	}, staticKey)
	lruAddons.bundles = lru.New(2)
	now := time.Unix(1_800_000_000, 0)
	lruAddons.now = func() time.Time { return now }

	for _, name := range []string{"addon-a", "addon-b"} {
		if _, err := lruAddons.Bundle(ctx, "o1", name); err != nil {
			t.Fatal(err)
		}
	}
	// Touch addon-a so addon-b becomes the LRU entry.
	if _, err := lruAddons.Bundle(ctx, "o1", "addon-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := lruAddons.Bundle(ctx, "o1", "addon-c"); err != nil {
		t.Fatal(err)
	}
	// addon-a and addon-c must still be cached; addon-b must re-fetch.
	for _, name := range []string{"addon-a", "addon-c", "addon-b"} {
		if _, err := lruAddons.Bundle(ctx, "o1", name); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	if hits["addon-a"] != 1 || hits["addon-c"] != 1 || hits["addon-b"] != 2 {
		mu.Unlock()
		t.Fatalf("unexpected LRU hits: %v (want a=1 c=1 b=2)", hits)
	}
	mu.Unlock()

	// 2. Expired entry revalidates via Bundle (cached=true) with If-None-Match -> 304 and refreshes expiresAt.
	var (
		revalMu   sync.Mutex
		revalHits int
		revalINM  string
		notFound  bool
	)
	revalUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		revalMu.Lock()
		revalHits++
		revalINM = r.Header.Get("If-None-Match")
		nf := notFound
		revalMu.Unlock()
		if nf {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("If-None-Match") == `W/"r1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `W/"r1"`)
		_, _ = w.Write([]byte("revalidated"))
	}))
	t.Cleanup(revalUpstream.Close)
	revalBase, err := url.Parse(revalUpstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	hasUI := true
	revalAddons := NewOrganizationAddons(func(_ context.Context, _, _ string) (*AddonUIFiles, error) {
		revalMu.Lock()
		ok := hasUI
		revalMu.Unlock()
		if !ok {
			return nil, nil
		}
		return &AddonUIFiles{URL: revalBase, Transport: http.DefaultTransport}, nil
	}, staticKey)
	revalNow := time.Unix(1_800_000_000, 0)
	revalAddons.now = func() time.Time { return revalNow }

	b, err := revalAddons.Bundle(ctx, "o1", "addon-r")
	if err != nil || b == nil || string(b.Script) != "revalidated" {
		t.Fatalf("initial bundle: %v %v", b, err)
	}
	revalNow = revalNow.Add(addonBundleTTL + time.Second)
	b, err = revalAddons.Bundle(ctx, "o1", "addon-r")
	if err != nil || b == nil || string(b.Script) != "revalidated" {
		t.Fatalf("revalidated bundle: %v %v", b, err)
	}
	revalMu.Lock()
	if revalHits != 2 || revalINM != `W/"r1"` {
		revalMu.Unlock()
		t.Fatalf("expected 304 revalidation (hits=%d inm=%q)", revalHits, revalINM)
	}
	revalMu.Unlock()
	// Immediate follow-up must reuse refreshed expiresAt without hitting upstream.
	if _, err := revalAddons.Bundle(ctx, "o1", "addon-r"); err != nil {
		t.Fatal(err)
	}
	revalMu.Lock()
	if revalHits != 2 {
		mu2 := revalHits
		revalMu.Unlock()
		t.Fatalf("expected cached hit after 304 refresh, got hits=%d", mu2)
	}
	revalMu.Unlock()

	// 3. Cache entry is removed when files returns nil or upstream returns 404.
	revalMu.Lock()
	hasUI = false
	revalMu.Unlock()
	revalNow = revalNow.Add(addonBundleTTL + time.Second)
	if b, err := revalAddons.Bundle(ctx, "o1", "addon-r"); err != nil || b != nil {
		t.Fatalf("files==nil: b=%v err=%v, want nil,nil", b, err)
	}
	if revalAddons.bundles.Len() != 0 {
		t.Fatalf("expected cache entry removed when files==nil, len=%d", revalAddons.bundles.Len())
	}
	revalMu.Lock()
	hasUI = true
	revalMu.Unlock()
	if b, err := revalAddons.Bundle(ctx, "o1", "addon-r"); err != nil || b == nil {
		t.Fatalf("re-populate before 404: b=%v err=%v", b, err)
	}
	revalMu.Lock()
	notFound = true
	revalMu.Unlock()
	revalNow = revalNow.Add(addonBundleTTL + time.Second)
	if b, err := revalAddons.Bundle(ctx, "o1", "addon-r"); err != nil || b != nil {
		t.Fatalf("404: b=%v err=%v, want nil,nil", b, err)
	}
	if revalAddons.bundles.Len() != 0 {
		t.Fatalf("expected cache entry removed on 404, len=%d", revalAddons.bundles.Len())
	}

	// 4. Both leader and waiter return promptly on ctx cancellation while upstream completes in background.
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	cancelUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		_, _ = w.Write([]byte("completed-after-cancel"))
		close(finished)
	}))
	t.Cleanup(cancelUpstream.Close)
	cancelBase, err := url.Parse(cancelUpstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	cancelAddons := NewOrganizationAddons(func(_ context.Context, _, _ string) (*AddonUIFiles, error) {
		return &AddonUIFiles{URL: cancelBase, Transport: http.DefaultTransport}, nil
	}, staticKey)

	leaderCtx, cancelLeader := context.WithCancel(ctx)
	waiterCtx, cancelWaiter := context.WithCancel(ctx)
	leaderErrCh := make(chan error, 1)
	waiterErrCh := make(chan error, 1)

	go func() {
		_, err := cancelAddons.Bundle(leaderCtx, "o1", "addon-c")
		leaderErrCh <- err
	}()
	<-started
	go func() {
		_, err := cancelAddons.Bundle(waiterCtx, "o1", "addon-c")
		waiterErrCh <- err
	}()

	cancelWaiter()
	cancelLeader()
	if err := <-waiterErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter err=%v, want context.Canceled", err)
	}
	if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err=%v, want context.Canceled", err)
	}
	close(release)
	<-finished
	// Wait briefly for the singleflight goroutine to store the completed result in the cache.
	deadline := time.Now().Add(2 * time.Second)
	for cancelAddons.bundles.Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if cancelAddons.bundles.Len() != 1 {
		t.Fatalf("expected background fetch to populate cache after caller cancellations, len=%d", cancelAddons.bundles.Len())
	}
}
