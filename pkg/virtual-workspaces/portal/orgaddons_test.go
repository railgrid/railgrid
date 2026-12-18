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
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestOrganizationAddonETagRevalidationAndGzip(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		script   = strings.Repeat("console.log('worksuite-v1');\n", 120)
		fullHits int
		condHits int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		sum := sha256.Sum256([]byte(script))
		etag := fmt.Sprintf("\"%x\"", sum[:16])
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			condHits++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fullHits++
		_, _ = w.Write([]byte(script))
	}))
	t.Cleanup(srv.Close)

	files := func(_ context.Context, org, name string) (*AddonUIFiles, error) {
		if org != "o1" || name != "addon-1" {
			return nil, nil
		}
		base, err := url.Parse(srv.URL + "/clusters/root:o1:addon-1/apis/widgets.example.com/v1/ui")
		if err != nil {
			return nil, err
		}
		return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
	}

	addons := NewOrganizationAddons(files, staticKey)
	now := time.Unix(1_800_000_000, 0)
	addons.now = func() time.Time { return now }
	handler, err := New(Options{DevURL: "http://127.0.0.1:1", OrganizationAddons: addons})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Initial Bundle() does one full fetch.
	b1, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || b1 == nil {
		t.Fatalf("initial bundle: %+v %v", b1, err)
	}
	path, err := addons.ScriptPath(ctx, "o1", "addon-1", b1.Digest)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Serving main.js revalidates with If-None-Match -> 304 (no second full read),
	//    and returns gzip when Accept-Encoding: gzip is set.
	req := httptest.NewRequest(http.MethodGet, "http://kcp"+path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" ||
		rec.Header().Get("Vary") != "Accept-Encoding" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("gzip response: %d headers=%v", rec.Code, rec.Header())
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	gotBody, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(gotBody) != script {
		t.Fatalf("gzip body mismatch: %v", err)
	}

	// 3. After TTL expires, Bundle() revalidates via 304 without full re-transfer.
	now = now.Add(addonBundleTTL + time.Second)
	b2, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || b2 == nil || b2.Digest != b1.Digest {
		t.Fatalf("post-TTL bundle: %+v %v", b2, err)
	}
	mu.Lock()
	if fullHits != 1 || condHits != 2 {
		t.Fatalf("upstream fetches: full=%d cond304=%d, want full=1 cond304=2", fullHits, condHits)
	}
	script = strings.Repeat("console.log('worksuite-v2');\n", 120)
	mu.Unlock()

	// 4. Once upstream changes bytes/ETag, old grant 404s and new Bundle() fetches v2.
	recOld := httptest.NewRecorder()
	handler.ServeHTTP(recOld, httptest.NewRequest(http.MethodGet, "http://kcp"+path, nil))
	if recOld.Code != http.StatusNotFound {
		t.Fatalf("old grant after rebuild: %d, want 404", recOld.Code)
	}
	now = now.Add(addonBundleTTL + time.Second)
	b3, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || b3 == nil || b3.Digest == b1.Digest {
		t.Fatalf("rebuilt bundle: %+v %v", b3, err)
	}
}

func TestOrganizationAddonSiblingChunks(t *testing.T) {
	t.Parallel()
	chunkJS := strings.Repeat("export const v = 1;\n", 40)
	coverWebp := []byte("RIFF\x00\x00\x00\x00WEBP")
	manifest, _ := json.Marshal(map[string]string{
		"chunk-1.js":                        ScriptDigest([]byte(chunkJS)),
		"__vite-browser-external-abc123.js": ScriptDigest([]byte("export default {};")),
		"cover.webp":                        ScriptDigest(coverWebp),
	})
	mainScript := fmt.Sprintf("/* railgrid-ui-chunks:%s */\nconsole.log('boot');", manifest)

	var (
		mu       sync.Mutex
		filesMap = map[string][]byte{
			"main.js":                           []byte(mainScript),
			"chunk-1.js":                        []byte(chunkJS),
			"__vite-browser-external-abc123.js": []byte("export default {};"),
			"cover.webp":                        coverWebp,
			"evil.js":                           []byte("evil()"),
			"evil.html":                         []byte("<h1>x</h1>"),
		}
		chunkHits = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		prefix := "/clusters/root:o1:addon-1/apis/widgets.example.com/v1/ui/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		file := strings.TrimPrefix(r.URL.Path, prefix)
		data, ok := filesMap[file]
		if !ok {
			http.NotFound(w, r)
			return
		}
		chunkHits[file]++
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)

	files := func(_ context.Context, org, name string) (*AddonUIFiles, error) {
		if org != "o1" || name != "addon-1" {
			return nil, nil
		}
		base, err := url.Parse(srv.URL + "/clusters/root:o1:addon-1/apis/widgets.example.com/v1/ui")
		if err != nil {
			return nil, err
		}
		return &AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
	}

	addons := NewOrganizationAddons(files, staticKey)
	now := time.Unix(1_800_000_000, 0)
	addons.now = func() time.Time { return now }
	handler, err := New(Options{DevURL: "http://127.0.0.1:1", OrganizationAddons: addons})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	bundle, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil || bundle == nil {
		t.Fatalf("bundle: %+v %v", bundle, err)
	}
	mainPath, err := addons.ScriptPath(ctx, "o1", "addon-1", bundle.Digest)
	if err != nil {
		t.Fatal(err)
	}
	grantDir := strings.TrimSuffix(mainPath, "main.js")

	// 1. Listed JS chunk returns 200 with gzip and caches verified chunk across repeated requests.
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://kcp"+grantDir+"chunk-1.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
			rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Cache-Control") != "no-store" ||
			rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Fatalf("chunk-1.js attempt %d: %d headers=%v", i, rec.Code, rec.Header())
		}
		gr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		body, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil || string(body) != chunkJS {
			t.Fatalf("chunk-1.js body mismatch: %v", err)
		}
	}
	mu.Lock()
	if hits := chunkHits["chunk-1.js"]; hits != 1 {
		t.Fatalf("chunk-1.js upstream hits=%d, want 1 (cached by digest)", hits)
	}
	mu.Unlock()

	// 2. Listed WebP asset and leading-underscore Vite virtual chunk return 200.
	recWebp := httptest.NewRecorder()
	handler.ServeHTTP(recWebp, httptest.NewRequest(http.MethodGet, "http://kcp"+grantDir+"cover.webp", nil))
	if recWebp.Code != http.StatusOK || recWebp.Header().Get("Content-Type") != "image/webp" || recWebp.Body.String() != string(coverWebp) {
		t.Fatalf("cover.webp: %d ct=%q body=%q", recWebp.Code, recWebp.Header().Get("Content-Type"), recWebp.Body.String())
	}
	recViteVirt := httptest.NewRecorder()
	handler.ServeHTTP(recViteVirt, httptest.NewRequest(http.MethodGet, "http://kcp"+grantDir+"__vite-browser-external-abc123.js", nil))
	if recViteVirt.Code != http.StatusOK || recViteVirt.Body.String() != "export default {};" {
		t.Fatalf("leading underscore Vite chunk: %d body=%q", recViteVirt.Code, recViteVirt.Body.String())
	}

	// 3. Unlisted file, invalid leading character, traversal, or disallowed extension returns 404.
	for _, blocked := range []string{"evil.js", "evil.html", "missing.js", ".hidden.js", "../escape.js", "-dash.js"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://kcp"+grantDir+blocked, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", blocked, rec.Code)
		}
	}

	// 4. Tampered chunk bytes (sha384 mismatch) return 404.
	badManifest, _ := json.Marshal(map[string]string{
		"tampered.js": ScriptDigest([]byte("expected bytes")),
	})
	tamperedMain := fmt.Sprintf("/* railgrid-ui-chunks:%s */\nconsole.log('boot2');", badManifest)
	mu.Lock()
	filesMap["main.js"] = []byte(tamperedMain)
	filesMap["tampered.js"] = []byte("tampered bytes!")
	mu.Unlock()
	now = now.Add(addonBundleTTL + time.Second)
	b2, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil {
		t.Fatal(err)
	}
	newPath, _ := addons.ScriptPath(ctx, "o1", "addon-1", b2.Digest)
	newGrantDir := strings.TrimSuffix(newPath, "main.js")
	recTampered := httptest.NewRecorder()
	handler.ServeHTTP(recTampered, httptest.NewRequest(http.MethodGet, "http://kcp"+newGrantDir+"tampered.js", nil))
	if recTampered.Code != http.StatusNotFound {
		t.Fatalf("tampered chunk: %d, want 404", recTampered.Code)
	}

	// 5. Old grant's chunk returns 404 after main.js rebuild.
	recOldGrant := httptest.NewRecorder()
	handler.ServeHTTP(recOldGrant, httptest.NewRequest(http.MethodGet, "http://kcp"+grantDir+"chunk-1.js", nil))
	if recOldGrant.Code != http.StatusNotFound {
		t.Fatalf("old grant chunk after rebuild: %d, want 404", recOldGrant.Code)
	}

	// 6. Expired grant's chunk returns 404.
	now = now.Add(addonScriptGrantTTL + time.Second)
	recExpired := httptest.NewRecorder()
	handler.ServeHTTP(recExpired, httptest.NewRequest(http.MethodGet, "http://kcp"+newGrantDir+"tampered.js", nil))
	if recExpired.Code != http.StatusNotFound {
		t.Fatalf("expired grant chunk: %d, want 404", recExpired.Code)
	}

	// 7. Concurrent cold chunk fetches coalesce into a single upstream request.
	concurrentJS := strings.Repeat("export const concurrent = 1;\n", 40)
	concurrentGate := make(chan struct{})
	mu.Lock()
	filesMap["concurrent-chunk.js"] = []byte(concurrentJS)
	cManifest, _ := json.Marshal(map[string]string{
		"concurrent-chunk.js": ScriptDigest([]byte(concurrentJS)),
	})
	filesMap["main.js"] = []byte(fmt.Sprintf("/* railgrid-ui-chunks:%s */\nconsole.log('boot3');", cManifest))
	mu.Unlock()
	now = now.Add(addonBundleTTL + time.Second)
	b3, err := addons.Bundle(ctx, "o1", "addon-1")
	if err != nil {
		t.Fatal(err)
	}
	p3, _ := addons.ScriptPath(ctx, "o1", "addon-1", b3.Digest)
	g3 := strings.TrimSuffix(p3, "main.js")
	baseFiles := addons.files
	addons.files = func(ctx context.Context, org, name string) (*AddonUIFiles, error) {
		<-concurrentGate
		return baseFiles(ctx, org, name)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://kcp"+g3+"concurrent-chunk.js", nil))
			if rec.Code != http.StatusOK || rec.Body.String() != concurrentJS {
				t.Errorf("concurrent chunk: %d len=%d", rec.Code, rec.Body.Len())
			}
		}()
	}
	close(concurrentGate)
	wg.Wait()
	mu.Lock()
	cHits := chunkHits["concurrent-chunk.js"]
	mu.Unlock()
	if cHits != 1 {
		t.Fatalf("concurrent chunk upstream hits=%d, want 1", cHits)
	}

	// 8. Accept-Encoding q=0.0000 and multi-header Accept-Encoding obey Vary & q parsing.
	reqQZero := httptest.NewRequest(http.MethodGet, "http://kcp"+g3+"concurrent-chunk.js", nil)
	reqQZero.Header.Set("Accept-Encoding", "gzip;q=0.0000")
	recQZero := httptest.NewRecorder()
	handler.ServeHTTP(recQZero, reqQZero)
	if recQZero.Code != http.StatusOK || recQZero.Body.String() != concurrentJS {
		t.Fatalf("q=0.0000 chunk: %d len=%d", recQZero.Code, recQZero.Body.Len())
	}
	if ce := recQZero.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("q=0.0000 Content-Encoding=%q, want empty", ce)
	}
	if vary := recQZero.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Fatalf("q=0.0000 Vary=%q, want Accept-Encoding", vary)
	}

	reqMultiHeader := httptest.NewRequest(http.MethodGet, "http://kcp"+g3+"concurrent-chunk.js", nil)
	reqMultiHeader.Header.Add("Accept-Encoding", "deflate")
	reqMultiHeader.Header.Add("Accept-Encoding", "br;q=1, gzip;level=5;q=0.8")
	recMulti := httptest.NewRecorder()
	handler.ServeHTTP(recMulti, reqMultiHeader)
	if recMulti.Code != http.StatusOK || recMulti.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("multi-header chunk: %d Content-Encoding=%q, want gzip", recMulti.Code, recMulti.Header().Get("Content-Encoding"))
	}
	if vary := recMulti.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Fatalf("multi-header Vary=%q, want Accept-Encoding", vary)
	}
}
