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
	"context"
	"encoding/base64"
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
