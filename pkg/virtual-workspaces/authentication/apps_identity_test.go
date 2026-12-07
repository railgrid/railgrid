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
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const (
	testIdentityIssuer = "https://console.example.test/auth/apps/identity"
	testProjectUID     = "6f0c1d2e-0000-4000-8000-000000000001"
	testDevAppID       = testProjectUID + "/development"
	testProdApp        = "shop-prod"
	testProdHost       = "shop-prod-1a2b.apps.example.test"
	testProdAppID      = testProjectUID + "/production"
	testInstanceUID    = "inst-uid-1"
	testOrigin         = "https://" + testHost + ":10443"
	testVerifier       = "verifier-0123456789-0123456789-0123456789-abcdef"
)

type staticKeys struct {
	keys IdentityKeySet
	err  error
}

func (s *staticKeys) Keys(context.Context) (IdentityKeySet, error) { return s.keys, s.err }

func testKeySet() IdentityKeySet {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	return IdentityKeySet{Signing: ed25519.NewKeyFromSeed(seed), Subject: bytes.Repeat([]byte{9}, 32)}
}

// newIdentityTest is newAppTest with Railgrid Auth on: the development
// preview (testApp) and production (testProdApp) of one project. alice is a
// member, carol was shared production only, bob has nothing.
func newIdentityTest(t *testing.T) (*appTest, *staticKeys) {
	at := newAppTest(t)
	at.kcp.hosts[testProdApp] = testProdHost
	at.kcp.access["railgrid:carol@example.com"] = true
	at.kcp.members = map[string]bool{"railgrid:alice@example.com": true}
	at.kcp.identities = map[string]IdentityApp{
		testApp:     {Enabled: true, AppID: testDevAppID, Environment: "development", InstanceUID: testInstanceUID, Host: testHost},
		testProdApp: {Enabled: true, AppID: testProdAppID, Environment: "production", InstanceUID: "inst-uid-2", Host: testProdHost},
	}
	keys := &staticKeys{keys: testKeySet()}
	accounts := map[string]IdentityAccount{
		"railgrid:alice@example.com": {ID: "u-alice", DisplayName: "Alice"},
		"railgrid:carol@example.com": {ID: "u-carol", DisplayName: "Carol\nInjected"},
	}
	at.access = NewAppAccess(AppAccessOptions{
		KCP: at.kcp, ExternalURL: "https://console.example.test", HandoffIssuer: testAddonPath,
		IdentityIssuer: IdentityIssuer("https://console.example.test/"), IdentityKeys: keys,
		IdentityAccounts: func(_ context.Context, who string) (IdentityAccount, bool, error) {
			account, ok := accounts[who]
			return account, ok, nil
		},
		Now: func() time.Time { return at.now },
	})
	at.router = mux.NewRouter()
	at.access.RegisterRoutes(at.router)
	return at, keys
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func identityQuery(app, host, appID string, mutate func(url.Values)) url.Values {
	q := url.Values{
		"cluster": {testCluster}, "group": {AppGroup}, "resource": {AppResource}, "name": {app},
		"app_id": {appID}, "redirect_uri": {"https://" + host + ":10443" + AppIdentityCallbackPath}, "state": {"state-abc"},
		"code_challenge": {challenge(testVerifier)}, "code_challenge_method": {"S256"},
	}
	if mutate != nil {
		mutate(q)
	}
	return q
}

// signIn is the console's grant for an identity sign-in; it answers the code.
func (at *appTest) identityCode(token string, q url.Values) (string, *httptest.ResponseRecorder) {
	w := at.grant(token, q)
	if w.Code != http.StatusOK {
		return "", w
	}
	var answer struct{ Location string }
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	location, err := url.Parse(answer.Location)
	if err != nil {
		at.t.Fatalf("location %q: %v", answer.Location, err)
	}
	if location.Path != AppIdentityCallbackPath || location.Query().Get("state") != q.Get("state") {
		at.t.Fatalf("sent back to %s", answer.Location)
	}
	return location.Query().Get("code"), w
}

func (at *appTest) exchangeIdentity(body map[string]string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	return at.do(httptest.NewRequest(http.MethodPost, PathAppIdentityExchange, bytes.NewReader(raw)))
}

func exchangeBody(code, app, host, appID string) map[string]string {
	return map[string]string{
		"code": code, "origin": "https://" + host + ":10443", "cluster": testCluster, "group": AppGroup,
		"resource": AppResource, "name": app, "app_id": appID, "code_verifier": testVerifier,
	}
}

// gateVerifier checks an assertion the way the access gate does
// (railgrid-access-proxy, identityVerifier): the key from the JWKS by kid,
// EdDSA, then every claim against what the gate was configured with.
type gateVerifier struct {
	issuer, audience, environment, instanceUID string
	jwks                                       []identityJWK
}

func (g gateVerifier) verify(assertion string, now time.Time) (identityClaims, error) {
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		return identityClaims{}, errors.New("malformed")
	}
	var header struct{ Alg, Kid, Typ string }
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if json.Unmarshal(raw, &header) != nil || header.Alg != "EdDSA" || header.Typ != "JWT" {
		return identityClaims{}, errors.New("header")
	}
	var key ed25519.PublicKey
	for _, jwk := range g.jwks {
		if jwk.KeyID == header.Kid {
			key, _ = base64.RawURLEncoding.DecodeString(jwk.X)
		}
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if key == nil || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), signature) {
		return identityClaims{}, errors.New("signature")
	}
	var claims identityClaims
	raw, _ = base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(raw, &claims); err != nil {
		return identityClaims{}, err
	}
	if claims.Issuer != g.issuer || claims.Audience != g.audience || claims.AppID != g.audience || claims.Environment != g.environment || claims.InstanceUID != g.instanceUID || claims.Subject == "" {
		return identityClaims{}, errors.New("scope")
	}
	if claims.ExpiresAt-claims.IssuedAt > int64(15*time.Minute/time.Second) || !now.Before(time.Unix(claims.ExpiresAt, 0)) || now.Add(30*time.Second).Before(time.Unix(claims.IssuedAt, 0)) {
		return identityClaims{}, errors.New("time")
	}
	return claims, nil
}

func (at *appTest) jwks() []identityJWK {
	w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityJWKS, nil))
	if w.Code != http.StatusOK {
		at.t.Fatalf("jwks answered %d", w.Code)
	}
	var doc struct{ Keys []identityJWK }
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		at.t.Fatal(err)
	}
	return doc.Keys
}

func TestIdentityAuthorizeGoesToTheConsole(t *testing.T) {
	at, _ := newIdentityTest(t)
	q := identityQuery(testApp, testHost, testDevAppID, nil)
	w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityAuthorize+"?"+q.Encode(), nil))
	if w.Code != http.StatusFound {
		t.Fatalf("authorize answered %d: %s", w.Code, w.Body)
	}
	location, _ := url.Parse(w.Header().Get("Location"))
	if location.Path != PortalAppAccessPath {
		t.Fatalf("sent to %s", location)
	}
	for _, key := range []string{"app_id", "code_challenge", "code_challenge_method", "redirect_uri", "state", "name"} {
		if location.Query().Get(key) != q.Get(key) {
			t.Errorf("the console page is not given %s", key)
		}
	}

	for name, mutate := range map[string]func(url.Values){
		"repeated parameter":   func(q url.Values) { q.Add("state", "other") },
		"unknown parameter":    func(q url.Values) { q.Set("next", "https://evil.test") },
		"plain method":         func(q url.Values) { q.Set("code_challenge_method", "plain") },
		"short challenge":      func(q url.Values) { q.Set("code_challenge", "abc") },
		"gate callback":        func(q url.Values) { q.Set("redirect_uri", testCallback) },
		"elsewhere":            func(q url.Values) { q.Set("redirect_uri", "https://evil.test/__railgrid/auth/identity/callback") },
		"query on redirect":    func(q url.Values) { q.Set("redirect_uri", "https://"+testHost+AppIdentityCallbackPath+"?next=x") },
		"http":                 func(q url.Values) { q.Set("redirect_uri", "http://"+testHost+AppIdentityCallbackPath) },
		"app id without slash": func(q url.Values) { q.Set("app_id", testProjectUID) },
		"app id with a path":   func(q url.Values) { q.Set("app_id", testProjectUID+"/a/b") },
	} {
		q := identityQuery(testApp, testHost, testDevAppID, mutate)
		w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityAuthorize+"?"+q.Encode(), nil))
		// "elsewhere" is well formed: the host is checked against the
		// Instance when the code is minted.
		if name == "elsewhere" {
			if w.Code != http.StatusFound {
				t.Errorf("%s: answered %d", name, w.Code)
			}
			continue
		}
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: answered %d, want 400", name, w.Code)
		}
	}
}

func TestIdentitySignInAndExchange(t *testing.T) {
	at, _ := newIdentityTest(t)
	code, w := at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil))
	if code == "" {
		t.Fatalf("grant answered %d: %s", w.Code, w.Body)
	}
	w = at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID))
	if w.Code != http.StatusOK {
		t.Fatalf("exchange answered %d: %s", w.Code, w.Body)
	}
	var answer identityExchangeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.ExpiresIn != 900 || answer.User.Name != "Alice" {
		t.Errorf("exchange answered %+v", answer)
	}
	gate := gateVerifier{issuer: testIdentityIssuer, audience: testDevAppID, environment: "development", instanceUID: testInstanceUID, jwks: at.jwks()}
	claims, err := gate.verify(answer.Assertion, at.now)
	if err != nil {
		t.Fatalf("the gate refuses the assertion: %v", err)
	}
	if !strings.HasPrefix(claims.Subject, "rg1_") || strings.Contains(answer.Assertion, "alice@") || strings.Contains(claims.Subject, "u-alice") {
		t.Errorf("the subject is not opaque: %q", claims.Subject)
	}

	// The same person in another app is someone else to it.
	prod, _ := at.identityCode("alice-token", identityQuery(testProdApp, testProdHost, testProdAppID, nil))
	w = at.exchangeIdentity(exchangeBody(prod, testProdApp, testProdHost, testProdAppID))
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	other, err := gateVerifier{issuer: testIdentityIssuer, audience: testProdAppID, environment: "production", instanceUID: "inst-uid-2", jwks: at.jwks()}.verify(answer.Assertion, at.now)
	if err != nil || other.Subject == claims.Subject {
		t.Errorf("production's subject %q, development's %q (%v)", other.Subject, claims.Subject, err)
	}

	t.Run("wrong audience is refused", func(t *testing.T) {
		wrong := gate
		wrong.audience = testProdAppID
		if _, err := wrong.verify(answer.Assertion, at.now); err == nil {
			t.Error("a gate of another app took the assertion")
		}
	})
	t.Run("expired is refused", func(t *testing.T) {
		prodGate := gateVerifier{issuer: testIdentityIssuer, audience: testProdAppID, environment: "production", instanceUID: "inst-uid-2", jwks: at.jwks()}
		if _, err := prodGate.verify(answer.Assertion, at.now.Add(15*time.Minute)); err == nil {
			t.Error("an assertion is taken after it expired")
		}
	})
	t.Run("another key is refused", func(t *testing.T) {
		parts := strings.Split(answer.Assertion, ".")
		forged := ed25519.Sign(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, 32)), []byte(parts[0]+"."+parts[1]))
		prodGate := gateVerifier{issuer: testIdentityIssuer, audience: testProdAppID, environment: "production", instanceUID: "inst-uid-2", jwks: at.jwks()}
		if _, err := prodGate.verify(parts[0]+"."+parts[1]+"."+base64.RawURLEncoding.EncodeToString(forged), at.now); err == nil {
			t.Error("an assertion signed with another key is taken")
		}
	})
}

func TestIdentityCodeIsOneUseAndBound(t *testing.T) {
	at, _ := newIdentityTest(t)
	fresh := func() string {
		code, w := at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil))
		if code == "" {
			t.Fatalf("grant answered %d: %s", w.Code, w.Body)
		}
		return code
	}
	for name, mutate := range map[string]func(map[string]string){
		"another app id":   func(b map[string]string) { b["app_id"] = testProdAppID },
		"another origin":   func(b map[string]string) { b["origin"] = "https://evil.test" },
		"another instance": func(b map[string]string) { b["name"] = testProdApp },
		"another verifier": func(b map[string]string) { b["code_verifier"] = strings.Repeat("x", 43) },
		"unknown code":     func(b map[string]string) { b["code"] = identityCodePrefix + "nope" },
		"the gate's own code": func(b map[string]string) {
			b["code"] = strings.TrimPrefix(b["code"], identityCodePrefix)
		},
	} {
		code := fresh()
		body := exchangeBody(code, testApp, testHost, testDevAppID)
		mutate(body)
		if w := at.exchangeIdentity(body); w.Code != http.StatusGone && w.Code != http.StatusBadRequest {
			t.Errorf("%s: answered %d", name, w.Code)
		}
		if name == "another verifier" {
			// A wrong verifier spends the code.
			if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusGone {
				t.Errorf("a code survives a wrong verifier: %d", w.Code)
			}
		}
	}

	code := fresh()
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusOK {
		t.Fatalf("exchange answered %d", w.Code)
	}
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusGone {
		t.Errorf("a replayed code answered %d", w.Code)
	}

	code = fresh()
	at.now = at.now.Add(codeTTL)
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusGone {
		t.Errorf("an expired code answered %d", w.Code)
	}

	unknownField := exchangeBody(fresh(), testApp, testHost, testDevAppID)
	unknownField["extra"] = "x"
	if w := at.exchangeIdentity(unknownField); w.Code != http.StatusBadRequest {
		t.Errorf("an exchange with an unknown field answered %d", w.Code)
	}
}

func TestIdentityWhoMaySignIn(t *testing.T) {
	at, _ := newIdentityTest(t)
	for _, tc := range []struct {
		name, token, app, host, appID string
		want                          int
	}{
		{"a member, development", "alice-token", testApp, testHost, testDevAppID, http.StatusOK},
		{"a member, production", "alice-token", testProdApp, testProdHost, testProdAppID, http.StatusOK},
		{"shared, production", "carol-token", testProdApp, testProdHost, testProdAppID, http.StatusOK},
		{"shared, development (members only)", "carol-token", testApp, testHost, testDevAppID, http.StatusForbidden},
		{"nobody", "bob-token", testApp, testHost, testDevAppID, http.StatusForbidden},
		{"no session", "", testApp, testHost, testDevAppID, http.StatusUnauthorized},
		{"app id of another app", "alice-token", testApp, testHost, testProdAppID, http.StatusForbidden},
		{"callback on another host", "alice-token", testApp, testProdHost, testDevAppID, http.StatusBadRequest},
	} {
		_, w := at.identityCode(tc.token, identityQuery(tc.app, tc.host, tc.appID, nil))
		if w.Code != tc.want {
			t.Errorf("%s: answered %d, want %d: %s", tc.name, w.Code, tc.want, w.Body)
		}
	}

	// bob is shared the apps (access) but is not a member.
	at.kcp.access["railgrid:bob@example.com"] = true
	if _, w := at.identityCode("bob-token", identityQuery(testApp, testHost, testDevAppID, nil)); w.Code != http.StatusForbidden {
		t.Errorf("a share signs in to development: %d", w.Code)
	}
	// ... and has no Railgrid account in this test: production refuses too.
	if _, w := at.identityCode("bob-token", identityQuery(testProdApp, testProdHost, testProdAppID, nil)); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "account") {
		t.Errorf("someone without an account signs in: %d %s", w.Code, w.Body)
	}

	// Sign-in turned off on the Instance.
	off := at.kcp.identities[testApp]
	off.Enabled = false
	at.kcp.identities[testApp] = off
	if _, w := at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil)); w.Code != http.StatusForbidden {
		t.Errorf("an app without sign-in mints a code: %d", w.Code)
	}
}

func TestIdentityExchangeAsksAgain(t *testing.T) {
	at, _ := newIdentityTest(t)
	code, _ := at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil))
	// Access revoked between the sign-in and the exchange.
	at.kcp.access["railgrid:alice@example.com"] = false
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusGone {
		t.Errorf("a revoked person is signed: %d", w.Code)
	}
	at.kcp.access["railgrid:alice@example.com"] = true

	code, _ = at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil))
	// The Instance was recreated: another UID.
	app := at.kcp.identities[testApp]
	app.InstanceUID = "inst-uid-9"
	at.kcp.identities[testApp] = app
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusGone {
		t.Errorf("an assertion for a replaced Instance: %d", w.Code)
	}

	code, _ = at.identityCode("alice-token", identityQuery(testApp, testHost, testDevAppID, nil))
	// kcp is away: 503, and the code is kept for the retry.
	at.kcp.failHost = true
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusServiceUnavailable {
		t.Errorf("an unavailable kcp answered %d", w.Code)
	}
	at.kcp.failHost = false
	if w := at.exchangeIdentity(exchangeBody(code, testApp, testHost, testDevAppID)); w.Code != http.StatusOK {
		t.Errorf("the retry answered %d", w.Code)
	}
}

func TestIdentityJWKSPublishesRotatedKeys(t *testing.T) {
	at, keys := newIdentityTest(t)
	first := at.jwks()
	if len(first) != 1 || first[0].KeyType != "OKP" || first[0].Curve != "Ed25519" || first[0].Algorithm != "EdDSA" || first[0].Use != "sig" {
		t.Fatalf("jwks %+v", first)
	}
	old := keys.keys.Signing.Public().(ed25519.PublicKey)
	keys.keys = IdentityKeySet{Signing: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32)), Previous: []ed25519.PublicKey{old}, Subject: keys.keys.Subject}
	// The hub reads the store again after identityKeyCacheTTL.
	if got := at.jwks(); len(got) != 1 {
		t.Errorf("a rotation is seen before the cache expires: %d keys", len(got))
	}
	at.now = at.now.Add(identityKeyCacheTTL)
	got := at.jwks()
	if len(got) != 2 || got[1].KeyID != first[0].KeyID || got[0].KeyID == first[0].KeyID {
		t.Errorf("after a rotation the jwks is %+v", got)
	}

	keys.err = errors.New("kcp is away")
	at.now = at.now.Add(identityKeyCacheTTL)
	if w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityJWKS, nil)); w.Code != http.StatusOK {
		t.Errorf("a short outage of the store fails the jwks: %d", w.Code)
	}
	at.now = at.now.Add(identityAssertionTTL)
	if w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityJWKS, nil)); w.Code != http.StatusServiceUnavailable {
		t.Errorf("keys are served long after the store went away: %d", w.Code)
	}
}

func TestIdentityOffWithoutKeys(t *testing.T) {
	at := newAppTest(t)
	if w := at.do(httptest.NewRequest(http.MethodGet, PathAppIdentityJWKS, nil)); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
		t.Errorf("jwks served without keys: %d", w.Code)
	}
	at.kcp.identities = map[string]IdentityApp{testApp: {Enabled: true, AppID: testDevAppID, Environment: "development", InstanceUID: testInstanceUID, Host: testHost}}
	if w := at.grant("alice-token", identityQuery(testApp, testHost, testDevAppID, nil)); w.Code != http.StatusBadRequest {
		t.Errorf("an identity sign-in is taken with Railgrid Auth off: %d", w.Code)
	}
}

func TestWithRootAppPaths(t *testing.T) {
	var seen string
	handler := WithRootAppPaths(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r.URL.Path + "?" + r.URL.RawQuery }))
	for path, want := range map[string]string{
		"/auth/apps/identity/jwks":     PathAppIdentityJWKS + "?",
		"/auth/apps/authorize?a=b":     PathPrefix + "/auth/apps/authorize?a=b",
		"/auth/appsx/identity":         "/auth/appsx/identity?",
		"/services/authentication/x":   "/services/authentication/x?",
		"/clusters/x/auth/apps/thing":  "/clusters/x/auth/apps/thing?",
		"/auth/apps/../../clusters/xy": "/auth/apps/../../clusters/xy?",
		"/auth/apps//identity/jwks":    "/auth/apps//identity/jwks?",
	} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "https://hub.example.test"+path, nil))
		if seen != want {
			t.Errorf("%s served as %s, want %s", path, seen, want)
		}
	}
}

func TestIdentityIssuer(t *testing.T) {
	for in, want := range map[string]string{
		"https://Console.Example.test:443/":    "https://console.example.test/auth/apps/identity",
		"https://console.example.test:6443":    "https://console.example.test:6443/auth/apps/identity",
		"https://console.example.test/console": "https://console.example.test/auth/apps/identity",
		"http://console.example.test":          "",
		"":                                     "",
	} {
		if got := IdentityIssuer(in); got != want {
			t.Errorf("IdentityIssuer(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKCPIdentityKeys(t *testing.T) {
	client := fake.NewClientset()
	store := &KCPIdentityKeys{client: client, random: bytes.NewReader(bytes.Repeat([]byte{5}, 128))}
	// Reading writes nothing: the keys are made when the hub starts.
	if _, err := store.Keys(context.Background()); err == nil {
		t.Fatal("keys were read before any were made")
	}
	for range 2 {
		if err := store.Ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.Keys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Keys(context.Background())
	if err != nil || !first.Signing.Equal(second.Signing) || !bytes.Equal(first.Subject, second.Subject) {
		t.Fatalf("the keys changed between reads: %v", err)
	}
	creates := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == "create" {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("the Secret was created %d times", creates)
	}

	// Another replica created it first.
	other := fake.NewClientset()
	winner := testKeySet()
	other.PrependReactor("create", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: IdentityKeysSecretName, Namespace: IdentityKeysSecretNamespace},
			Data:       map[string][]byte{identitySigningSeedKey: winner.Signing.Seed(), identitySubjectKey: winner.Subject},
		}
		// The tracker, not the client: a reactor must not call its own client.
		if err := other.Tracker().Add(secret); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewAlreadyExists(corev1.Resource("secrets"), IdentityKeysSecretName)
	})
	loser := &KCPIdentityKeys{client: other, random: bytes.NewReader(bytes.Repeat([]byte{6}, 128))}
	if err := loser.Ensure(context.Background()); err != nil {
		t.Fatalf("the loser of the race fails: %v", err)
	}
	got, err := loser.Keys(context.Background())
	if err != nil || !got.Signing.Equal(winner.Signing) {
		t.Errorf("the loser of the race does not take the winner's keys: %v", err)
	}

	broken := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: IdentityKeysSecretName, Namespace: IdentityKeysSecretNamespace},
		Data:       map[string][]byte{identitySigningSeedKey: []byte("short")},
	})
	brokenStore := &KCPIdentityKeys{client: broken}
	if err := brokenStore.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := brokenStore.Keys(context.Background()); err == nil {
		t.Error("a malformed Secret is used")
	}
}

func TestIdentityAppOf(t *testing.T) {
	instance := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"values": map[string]any{
			"expose": map[string]any{"fqdn": testHost}, identityEnabledField: true, identityAppIDField: testDevAppID,
			identityEnvironmentField: "development", identityInstanceUIDField: testInstanceUID,
		}},
	}}
	app, err := identityAppOf(instance)
	if err != nil || !app.valid() || app.Host != testHost {
		t.Errorf("identityAppOf = %+v, %v", app, err)
	}
	unstructured.RemoveNestedField(instance.Object, "spec", "values", identityInstanceUIDField)
	if app, _ := identityAppOf(instance); app.valid() {
		t.Error("an Instance without the stamped UID is a valid app")
	}
}
