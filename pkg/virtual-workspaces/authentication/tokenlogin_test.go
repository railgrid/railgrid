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

package authentication

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// newTokenLogin has one static token and nothing else: a wrong
// bearer is rejected by HandleTokenLogin before any User lookup, which is
// exactly the brute-force path under test.
func newTokenLogin() *TokenLogin {
	return NewTokenLogin(nil, []string{"the-real-token"}, "https://kcp.example", false)
}

func tokenLogin(p *TokenLogin, remoteAddr, xff, bearer string) int {
	req := httptest.NewRequest(http.MethodPost, PathTokenLogin, strings.NewReader(fmt.Sprintf(`{"token":%q}`, bearer)))
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rr := httptest.NewRecorder()
	p.HandleTokenLoginRateLimited(rr, req)
	return rr.Code
}

// TestTokenLoginBruteForceCannotRotateXFF is the regression for the
// client-supplied X-Forwarded-For hole: twenty guesses from one connection
// peer, each carrying a fresh X-Forwarded-For, must share a single bucket,
// so the eleventh is throttled. Before the fix every request minted its own
// bucket from the header's first hop and none were ever throttled.
func TestTokenLoginBruteForceCannotRotateXFF(t *testing.T) {
	p := newTokenLogin()

	for i := 1; i <= 20; i++ {
		xff := fmt.Sprintf("10.%d.%d.%d", i, i, i)
		code := tokenLogin(p, "203.0.113.7:4242", xff, fmt.Sprintf("guess-%d", i))
		switch {
		case i <= defaultStaticTokenRateLimit && code != http.StatusUnauthorized:
			t.Fatalf("guess %d: status = %d, want 401 (wrong token, within budget)", i, code)
		case i > defaultStaticTokenRateLimit && code != http.StatusTooManyRequests:
			t.Fatalf("guess %d with X-Forwarded-For %s: status = %d, want 429 — spoofed header minted a fresh bucket", i, xff, code)
		}
	}

	// Another real peer is unaffected by the first one's exhausted bucket.
	if code := tokenLogin(p, "198.51.100.9:4242", "", "guess-x"); code != http.StatusUnauthorized {
		t.Fatalf("second peer: status = %d, want 401", code)
	}
}

// TestTokenLoginTrustedProxySeesClient is the counterpart: from a trusted
// proxy the LAST X-Forwarded-For hop is the client, so two clients behind
// the same proxy get separate buckets while a client-prepended hop is
// ignored.
func TestTokenLoginTrustedProxySeesClient(t *testing.T) {
	p := newTokenLogin()
	p.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})

	for i := 1; i <= defaultStaticTokenRateLimit; i++ {
		// The client prepends a different fake hop every time; the proxy
		// appends the client's real address last.
		xff := fmt.Sprintf("1.1.1.%d, 198.51.100.9", i)
		if code := tokenLogin(p, "10.0.0.5:4242", xff, "guess"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, code)
		}
	}
	if code := tokenLogin(p, "10.0.0.5:4242", "1.1.1.99, 198.51.100.9", "guess"); code != http.StatusTooManyRequests {
		t.Fatalf("over budget: status = %d, want 429", code)
	}
	if code := tokenLogin(p, "10.0.0.5:4242", "198.51.100.10", "guess"); code != http.StatusUnauthorized {
		t.Fatalf("different client behind the same proxy: status = %d, want 401", code)
	}
}
