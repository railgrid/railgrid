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
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"golang.org/x/oauth2"
	jose "gopkg.in/go-jose/go-jose.v2"
	"gopkg.in/go-jose/go-jose.v2/jwt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/sharedstore"
)

func TestDeviceLoginAcrossHubReplicas(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}

	const (
		consoleURL = "https://console.example.test"
		apiURL     = "https://api.example.test"
	)
	config := DefaultOIDCConfig()
	config.ClientID = "railgrid"
	config.RedirectURL = apiURL + PathCallback

	var issuer *httptest.Server
	var challenge atomic.Pointer[string]
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer.URL,
				"authorization_endpoint": issuer.URL + "/authorize",
				"token_endpoint":         issuer.URL + "/token",
				"jwks_uri":               issuer.URL + "/keys",
			})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
		case "/token":
			expectedChallenge := challenge.Load()
			if err := r.ParseForm(); err != nil || r.PostForm.Get("code") != "upstream-code" ||
				expectedChallenge == nil || oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != *expectedChallenge {
				http.Error(w, "invalid exchange", http.StatusBadRequest)
				return
			}
			idToken, err := jwt.Signed(signer).Claims(map[string]any{
				"iss":   issuer.URL,
				"aud":   config.ClientID,
				"sub":   "device-user",
				"email": "device@example.test",
				"exp":   time.Now().Add(time.Hour).Unix(),
			}).CompactSerialize()
			if err != nil {
				t.Error(err)
				http.Error(w, "signing failed", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "upstream-access",
				"token_type":    "bearer",
				"expires_in":    3600,
				"id_token":      idToken,
				"refresh_token": "upstream-refresh",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer issuer.Close()
	config.IssuerURL = issuer.URL

	user := boundAlice()
	user.Spec.Email = "device@example.test"
	user.Spec.DefaultCluster = "device-home"
	user.Spec.OIDCProviders[0].ProviderID = "device-user"
	user.Spec.OIDCProviders[0].Email = user.Spec.Email
	user.Labels = map[string]string{identity.LabelSubject: identity.OIDCSubjectHash(issuer.URL, "device-user")}
	_, users := newSeedTestHandler(t, nil, user)

	clientset := kubefake.NewClientset()
	newReplica := func() (*Handler, *mux.Router) {
		store, err := sharedstore.NewWithClient(clientset, "railgrid-hub", "railgrid-device-login")
		if err != nil {
			t.Fatal(err)
		}
		handler, err := NewHandler(t.Context(), config, users, consoleURL, apiURL, false)
		if err != nil {
			t.Fatal(err)
		}
		handler.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")})
		handler.SetDeviceLoginStore(store)
		router := mux.NewRouter()
		handler.RegisterRoutes(router)
		return handler, router
	}
	_, startReplica := newReplica()
	_, browserReplica := newReplica()

	keyPair, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := hpke.NewDHKEMPrivateKey(keyPair)
	if err != nil {
		t.Fatal(err)
	}
	startForm := url.Values{"recipient_key": {base64.RawURLEncoding.EncodeToString(keyPair.PublicKey().Bytes())}}

	var requestIP atomic.Int32
	requestIP.Store(40)
	clientIP := "198.51.100.40"
	nextClientIP := func() {
		clientIP = fmt.Sprintf("198.51.100.%d", requestIP.Add(1))
	}

	request := func(router http.Handler, method, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, apiURL+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = "10.0.0.1:443"
		req.Header.Set("X-Forwarded-For", clientIP)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			if c != nil {
				req.AddCookie(c)
			}
		}
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, req)
		return reply
	}

	startLogin := func(t *testing.T) oauth2.DeviceAuthResponse {
		t.Helper()
		nextClientIP()
		reply := request(startReplica, http.MethodPost, PathDeviceStart, startForm)
		if reply.Code != http.StatusOK {
			t.Fatalf("start: HTTP %d: %s", reply.Code, reply.Body.String())
		}
		var device oauth2.DeviceAuthResponse
		if err := json.Unmarshal(reply.Body.Bytes(), &device); err != nil {
			t.Fatal(err)
		}
		if device.VerificationURI != apiURL+PathDeviceVerify {
			t.Fatalf("verification URI = %q, want %q", device.VerificationURI, apiURL+PathDeviceVerify)
		}
		return device
	}

	poll := func(t *testing.T, router http.Handler, deviceCode string) *httptest.ResponseRecorder {
		t.Helper()
		return request(router, http.MethodPost, PathDevicePoll, url.Values{"device_code": {deviceCode}})
	}

	pollError := func(t *testing.T, reply *httptest.ResponseRecorder) string {
		t.Helper()
		if reply.Code != http.StatusBadRequest {
			t.Fatalf("poll status = %d, want 400: %s", reply.Code, reply.Body.String())
		}
		var errResp struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(reply.Body.Bytes(), &errResp); err != nil {
			t.Fatal(err)
		}
		return errResp.Error
	}

	confirm := func(t *testing.T, preview *httptest.ResponseRecorder, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		if preview.Code != http.StatusOK {
			t.Fatalf("preview: HTTP %d: %s", preview.Code, preview.Body.String())
		}
		if !strings.Contains(preview.Body.String(), "198.51.100.0/24") {
			t.Fatalf("confirm page did not show masked requester network: %s", preview.Body.String())
		}
		if !strings.Contains(preview.Body.String(), `href="/services/authentication/device"`) {
			t.Fatalf("confirm page cancel link should target %s: %s", PathDeviceVerify, preview.Body.String())
		}
		// Extract confirmation hidden field.
		const marker = `name="confirmation" value="`
		idx := strings.Index(preview.Body.String(), marker)
		if idx < 0 {
			t.Fatalf("missing confirmation field in %s", preview.Body.String())
		}
		rest := preview.Body.String()[idx+len(marker):]
		end := strings.IndexByte(rest, '"')
		confirmForm := url.Values{
			"user_code":    {form.Get("user_code")},
			"confirmation": {rest[:end]},
			"confirm":      {"1"},
		}
		return request(browserReplica, http.MethodPost, PathDeviceVerify, confirmForm, preview.Result().Cookies()...)
	}

	oidcCallback := func(t *testing.T, redirect *httptest.ResponseRecorder, extra url.Values) (string, *http.Cookie) {
		t.Helper()
		if redirect.Code != http.StatusSeeOther {
			t.Fatalf("authorize redirect = HTTP %d, want 303: %s", redirect.Code, redirect.Body.String())
		}
		if got := redirect.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("authorize redirect Cache-Control = %q, want no-store", got)
		}
		if got := redirect.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Fatalf("authorize redirect Referrer-Policy = %q, want no-referrer", got)
		}
		if got := redirect.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("authorize redirect X-Content-Type-Options = %q, want nosniff", got)
		}
		authURL, err := url.Parse(redirect.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := authURL.Query()
		c := q.Get("code_challenge")
		challenge.Store(&c)
		cbQuery := url.Values{"state": {q.Get("state")}}
		for k, v := range extra {
			cbQuery[k] = v
		}
		var stateCookie *http.Cookie
		for _, ck := range redirect.Result().Cookies() {
			if strings.HasPrefix(ck.Name, "__Host-railgrid-device-") && ck.MaxAge > 0 {
				stateCookie = ck
			}
		}
		if stateCookie == nil {
			t.Fatal("missing browser-binding device cookie on redirect")
		}
		return PathCallback + "?" + cbQuery.Encode(), stateCookie
	}

	decrypt := func(t *testing.T, reply *httptest.ResponseRecorder) deviceResult {
		t.Helper()
		if reply.Code != http.StatusOK {
			t.Fatalf("poll result: HTTP %d: %s", reply.Code, reply.Body.String())
		}
		plain, err := hpke.Open(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), []byte(DeviceLoginHPKEInfo), reply.Body.Bytes())
		if err != nil {
			t.Fatalf("decrypting HPKE result: %v", err)
		}
		var res deviceResult
		if err := json.Unmarshal(plain, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}

	t.Run("full flow across replicas with slow_down and ack", func(t *testing.T) {
		device := startLogin(t)

		// GET code page renders CSP + form.
		getPage := request(browserReplica, http.MethodGet, PathDeviceVerify, nil)
		if getPage.Code != http.StatusOK || !strings.Contains(getPage.Body.String(), `name="user_code"`) {
			t.Fatalf("GET device page: HTTP %d: %s", getPage.Code, getPage.Body.String())
		}
		if got := getPage.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
			t.Fatalf("unexpected CSP: %q", got)
		}

		// First poll on replica A returns authorization_pending; immediate second poll returns slow_down.
		if errCode := pollError(t, poll(t, startReplica, device.DeviceCode)); errCode != "authorization_pending" {
			t.Fatalf("first poll = %q, want authorization_pending", errCode)
		}
		if errCode := pollError(t, poll(t, browserReplica, device.DeviceCode)); errCode != "slow_down" {
			t.Fatalf("rapid poll = %q, want slow_down", errCode)
		}

		// Submit code + confirm on replica B.
		form := url.Values{"user_code": {device.UserCode}}
		preview := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		redirect := confirm(t, preview, form)
		cbPath, cookie := oidcCallback(t, redirect, url.Values{"code": {"upstream-code"}})

		// Missing or wrong browser-binding cookie must not consume the state.
		noCookie := request(startReplica, http.MethodGet, cbPath, nil)
		if noCookie.Code != http.StatusBadRequest {
			t.Fatalf("callback without cookie = HTTP %d, want 400", noCookie.Code)
		}
		wrongCookie := request(startReplica, http.MethodGet, cbPath, nil, &http.Cookie{Name: cookie.Name, Value: "wrong"})
		if wrongCookie.Code != http.StatusBadRequest {
			t.Fatalf("callback with wrong cookie = HTTP %d, want 400", wrongCookie.Code)
		}

		// Legitimate callback completes on replica B and seals the HPKE result.
		cbReply := request(browserReplica, http.MethodGet, cbPath, nil, cookie)
		if cbReply.Code != http.StatusOK || !strings.Contains(cbReply.Body.String(), "CLI sign-in approved") {
			t.Fatalf("callback reply = HTTP %d: %s", cbReply.Code, cbReply.Body.String())
		}

		// Clear last-used annotation window by setting a fresh device store interval or testing on a fresh pending secret?
		// Since AllowInterval enforces 5s using time.Now, wait? No: let's advance by clearing last-used annotation on the pending secret via clientset? Or wait?
		// Even simpler: inspect the pending Secret in clientset and remove its last-used annotation to avoid sleeping 5s!
		secrets, err := clientset.CoreV1().Secrets("railgrid-hub").List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for i := range secrets.Items {
			sec := &secrets.Items[i]
			if sec.Annotations != nil {
				delete(sec.Annotations, "railgrid.ai/shared-store-last-used")
				if _, err := clientset.CoreV1().Secrets("railgrid-hub").Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
		}

		// Poll on replica A now returns the HPKE ciphertext.
		pollReply := poll(t, startReplica, device.DeviceCode)
		res := decrypt(t, pollReply)
		if res.Error != "" {
			t.Fatalf("unexpected result error: %q", res.Error)
		}
		if res.Email != "device@example.test" || res.IssuerURL != issuer.URL || res.ClientID != config.ClientID {
			t.Fatalf("unexpected login response: %+v", res.LoginResponse)
		}
		kc, err := clientcmd.Load(res.Kubeconfig)
		if err != nil || len(kc.Clusters) == 0 {
			t.Fatalf("invalid kubeconfig: %v", err)
		}
		for _, c := range kc.Clusters {
			if c.Server != apiURL+"/clusters/device-home" {
				t.Fatalf("kubeconfig server = %q, want %q", c.Server, apiURL+"/clusters/device-home")
			}
		}

		// Ack deletes pending and result so a subsequent poll sees expired_token.
		ackReply := request(startReplica, http.MethodPost, PathDeviceAck, url.Values{
			"device_code": {device.DeviceCode},
			"ack_nonce":   {res.AckNonce},
		})
		if ackReply.Code != http.StatusNoContent {
			t.Fatalf("ack = HTTP %d, want 204: %s", ackReply.Code, ackReply.Body.String())
		}
		if errCode := pollError(t, poll(t, startReplica, device.DeviceCode)); errCode != "expired_token" {
			t.Fatalf("poll after ack = %q, want expired_token", errCode)
		}
	})

	t.Run("access_denied seals error and renders declined status page", func(t *testing.T) {
		device := startLogin(t)
		form := url.Values{"user_code": {device.UserCode}}
		preview := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		redirect := confirm(t, preview, form)
		cbPath, cookie := oidcCallback(t, redirect, url.Values{"error": {"access_denied"}})

		cbReply := request(startReplica, http.MethodGet, cbPath, nil, cookie)
		if cbReply.Code != http.StatusOK || !strings.Contains(cbReply.Body.String(), "CLI sign-in declined") {
			t.Fatalf("access_denied reply = HTTP %d: %s", cbReply.Code, cbReply.Body.String())
		}
		res := decrypt(t, poll(t, startReplica, device.DeviceCode))
		if res.Error != "access_denied" {
			t.Fatalf("result error = %q, want access_denied", res.Error)
		}
	})

	t.Run("cross-origin POST is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, apiURL+PathDeviceStart, strings.NewReader(startForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Origin", "https://evil.example")
		reply := httptest.NewRecorder()
		startReplica.ServeHTTP(reply, req)
		if reply.Code != http.StatusForbidden {
			t.Fatalf("cross-origin POST = HTTP %d, want 403", reply.Code)
		}
	})

	t.Run("start rejects all-zero recipient key", func(t *testing.T) {
		nextClientIP()
		zeroKey := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
		reply := request(startReplica, http.MethodPost, PathDeviceStart, url.Values{"recipient_key": {zeroKey}})
		if reply.Code != http.StatusBadRequest {
			t.Fatalf("all-zero recipient key = HTTP %d, want 400", reply.Code)
		}
	})

	t.Run("confirm rejects missing or wrong confirmation cookie without consuming user code", func(t *testing.T) {
		device := startLogin(t)
		form := url.Values{"user_code": {device.UserCode}}
		preview := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		const marker = `name="confirmation" value="`
		idx := strings.Index(preview.Body.String(), marker)
		if idx < 0 {
			t.Fatalf("missing confirmation field")
		}
		rest := preview.Body.String()[idx+len(marker):]
		confirmation := rest[:strings.IndexByte(rest, '"')]

		noCookie := request(browserReplica, http.MethodPost, PathDeviceVerify, url.Values{
			"user_code": {device.UserCode}, "confirmation": {confirmation}, "confirm": {"1"},
		})
		if noCookie.Code != http.StatusBadRequest {
			t.Fatalf("confirm without cookie = HTTP %d, want 400", noCookie.Code)
		}
		wrongCookie := request(browserReplica, http.MethodPost, PathDeviceVerify, url.Values{
			"user_code": {device.UserCode}, "confirmation": {confirmation}, "confirm": {"1"},
		}, &http.Cookie{Name: "__Host-railgrid-device-wrong", Value: confirmation})
		if wrongCookie.Code != http.StatusBadRequest {
			t.Fatalf("confirm with wrong cookie = HTTP %d, want 400", wrongCookie.Code)
		}

		// The user code was not consumed; a legitimate preview + confirm still succeeds.
		preview2 := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		redirect := confirm(t, preview2, form)
		if redirect.Code != http.StatusSeeOther {
			t.Fatalf("legitimate confirm after rejected attempts = HTTP %d, want 303", redirect.Code)
		}
	})

	t.Run("non-access_denied OAuth error and server failure seal server_error", func(t *testing.T) {
		// 1. Upstream IdP returns error=login_required.
		device := startLogin(t)
		form := url.Values{"user_code": {device.UserCode}}
		preview := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		redirect := confirm(t, preview, form)
		cbPath, cookie := oidcCallback(t, redirect, url.Values{"error": {"login_required"}})

		cbReply := request(startReplica, http.MethodGet, cbPath, nil, cookie)
		if cbReply.Code != http.StatusOK || !strings.Contains(cbReply.Body.String(), "CLI sign-in failed") {
			t.Fatalf("login_required reply = HTTP %d: %s", cbReply.Code, cbReply.Body.String())
		}
		if res := decrypt(t, poll(t, startReplica, device.DeviceCode)); res.Error != "server_error" {
			t.Fatalf("result error = %q, want server_error", res.Error)
		}

		// 2. Callback missing authorization code triggers deferred recordDeviceLoginFailure.
		device2 := startLogin(t)
		form2 := url.Values{"user_code": {device2.UserCode}}
		preview2 := request(browserReplica, http.MethodPost, PathDeviceVerify, form2)
		redirect2 := confirm(t, preview2, form2)
		cbPath2, cookie2 := oidcCallback(t, redirect2, url.Values{})

		cbReply2 := request(startReplica, http.MethodGet, cbPath2, nil, cookie2)
		if cbReply2.Code != http.StatusBadRequest {
			t.Fatalf("missing code reply = HTTP %d, want 400", cbReply2.Code)
		}
		if res := decrypt(t, poll(t, startReplica, device2.DeviceCode)); res.Error != "server_error" {
			t.Fatalf("deferred failure result error = %q, want server_error", res.Error)
		}
	})

	t.Run("ack validates nonce and preserves pending before result exists", func(t *testing.T) {
		device := startLogin(t)
		// Early ack before result exists returns 204 and keeps pending alive.
		earlyAck := request(startReplica, http.MethodPost, PathDeviceAck, url.Values{
			"device_code": {device.DeviceCode},
			"ack_nonce":   {oauth2.GenerateVerifier()},
		})
		if earlyAck.Code != http.StatusNoContent {
			t.Fatalf("early ack = HTTP %d, want 204", earlyAck.Code)
		}
		if errCode := pollError(t, poll(t, startReplica, device.DeviceCode)); errCode != "authorization_pending" {
			t.Fatalf("poll after early ack = %q, want authorization_pending", errCode)
		}

		// Complete flow, then send wrong ack_nonce: must get 400 and result remains readable.
		form := url.Values{"user_code": {device.UserCode}}
		preview := request(browserReplica, http.MethodPost, PathDeviceVerify, form)
		redirect := confirm(t, preview, form)
		cbPath, cookie := oidcCallback(t, redirect, url.Values{"code": {"upstream-code"}})
		if cb := request(browserReplica, http.MethodGet, cbPath, nil, cookie); cb.Code != http.StatusOK {
			t.Fatalf("callback = HTTP %d", cb.Code)
		}
		badAck := request(startReplica, http.MethodPost, PathDeviceAck, url.Values{
			"device_code": {device.DeviceCode},
			"ack_nonce":   {oauth2.GenerateVerifier()},
		})
		if badAck.Code != http.StatusBadRequest {
			t.Fatalf("wrong ack_nonce = HTTP %d, want 400", badAck.Code)
		}
		secrets, err := clientset.CoreV1().Secrets("railgrid-hub").List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for i := range secrets.Items {
			sec := &secrets.Items[i]
			if sec.Annotations != nil {
				delete(sec.Annotations, "railgrid.ai/shared-store-last-used")
				if _, err := clientset.CoreV1().Secrets("railgrid-hub").Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
		}
		res := decrypt(t, poll(t, startReplica, device.DeviceCode))
		if res.Email != "device@example.test" {
			t.Fatalf("result lost after rejected ack: %+v", res)
		}
	})
}

func TestDeviceStartCleansUpPendingOnUserWriteFailure(t *testing.T) {
	clientset := kubefake.NewClientset()
	var creates atomic.Int32
	clientset.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if creates.Add(1) == 2 {
			return true, nil, errors.New("injected user-code write failure")
		}
		return false, nil, nil
	})
	store, err := sharedstore.NewWithClient(clientset, "railgrid-hub", "railgrid-device-login")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		apiURL:      "https://api.example.test",
		deviceStore: store,
	}
	keyPair, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"recipient_key": {base64.RawURLEncoding.EncodeToString(keyPair.PublicKey().Bytes())}}
	req := httptest.NewRequest(http.MethodPost, "https://api.example.test"+PathDeviceStart, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reply := httptest.NewRecorder()
	h.startDeviceLogin(reply, req)
	if reply.Code != http.StatusServiceUnavailable {
		t.Fatalf("start = HTTP %d, want 503", reply.Code)
	}
	secrets, err := clientset.CoreV1().Secrets("railgrid-hub").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 0 {
		t.Fatalf("leftover secrets after failed start = %d, want 0", len(secrets.Items))
	}
}

func TestDeviceRateLimits(t *testing.T) {
	store, err := sharedstore.NewWithClient(kubefake.NewClientset(), "railgrid-hub", "railgrid-device-login")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		apiURL:      "https://api.example.test",
		deviceStore: store,
	}
	router := mux.NewRouter()
	h.RegisterRoutes(router)

	startFrom := func(remoteAddr string) int {
		req := httptest.NewRequest(http.MethodPost, PathDeviceStart, nil)
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	// Single IPv4 hits its 6/min cap on the 7th request.
	for i := 0; i <= deviceStartsPerMinute; i++ {
		want := http.StatusBadRequest
		if i == deviceStartsPerMinute {
			want = http.StatusTooManyRequests
		}
		if got := startFrom("198.51.100.10:1234"); got != want {
			t.Fatalf("device start %d = HTTP %d, want %d", i, got, want)
		}
	}

	// Excess requests from an already-throttled client must not drain the global budget.
	for range deviceGlobalStartsPerMinute {
		if got := startFrom("198.51.100.10:1234"); got != http.StatusTooManyRequests {
			t.Fatalf("throttled client start = HTTP %d, want 429", got)
		}
	}

	// Rotating IPv6 addresses within one /64 share a single 6/min bucket.
	for i := 0; i <= deviceStartsPerMinute; i++ {
		want := http.StatusBadRequest
		if i == deviceStartsPerMinute {
			want = http.StatusTooManyRequests
		}
		addr := fmt.Sprintf("[2001:db8:abcd:1234::%d]:1234", i+1)
		if got := startFrom(addr); got != want {
			t.Fatalf("ipv6 /64 device start %d (%s) = HTTP %d, want %d", i, addr, got, want)
		}
	}

	// Distinct clients exhaust the remaining global budget (60 - 6 - 6 = 48).
	remaining := deviceGlobalStartsPerMinute - 2*deviceStartsPerMinute
	for i := range remaining {
		addr := fmt.Sprintf("203.0.113.%d:1234", i+1)
		if got := startFrom(addr); got != http.StatusBadRequest {
			t.Fatalf("global budget start %d (%s) = HTTP %d, want 400", i, addr, got)
		}
	}
	if got := startFrom("192.0.2.99:1234"); got != http.StatusTooManyRequests {
		t.Fatalf("device start past global budget = HTTP %d, want 429", got)
	}

	poll := func(remoteAddr string) int {
		req := httptest.NewRequest(http.MethodPost, PathDevicePoll, nil)
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	for i := range deviceRequestsPerMinute {
		addr := fmt.Sprintf("[2001:db8:9999:1::%d]:1234", i+1)
		if status := poll(addr); status != http.StatusBadRequest {
			t.Fatalf("invalid device poll %d (%s) = HTTP %d, want 400", i, addr, status)
		}
	}
	if status := poll("[2001:db8:9999:1::ffff]:1234"); status != http.StatusTooManyRequests {
		t.Fatalf("device poll above ipv6 /64 budget = HTTP %d, want 429", status)
	}
}

func TestDeviceConfigAndNonHTTPS(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer.URL,
				"authorization_endpoint": issuer.URL + "/authorize",
				"token_endpoint":         issuer.URL + "/token",
				"jwks_uri":               issuer.URL + "/keys",
			})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer issuer.Close()

	_, users := newSeedTestHandler(t, nil)
	store, err := sharedstore.NewWithClient(kubefake.NewClientset(), "railgrid-hub", "railgrid-device-login")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("https apiURL advertises deviceLogin", func(t *testing.T) {
		vw, err := New(t.Context(), Options{
			ExternalURL: "https://console.example.test",
			APIURL:      "https://api.example.test",
			OIDC:        OIDCConfig{IssuerURL: issuer.URL, ClientID: "railgrid"},
			DeviceStore: store,
		}, users)
		if err != nil {
			t.Fatal(err)
		}
		router := mux.NewRouter()
		router.HandleFunc(PathConfig, vw.handleConfig).Methods(http.MethodGet)
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, PathConfig, nil))
		var cfg Config
		if err := json.Unmarshal(reply.Body.Bytes(), &cfg); err != nil {
			t.Fatal(err)
		}
		if !cfg.DeviceLogin {
			t.Fatalf("config.DeviceLogin = false, want true (%+v)", cfg)
		}
	})

	t.Run("non-https apiURL disables deviceLogin, hides routes, and rejects direct start", func(t *testing.T) {
		vw, err := New(t.Context(), Options{
			ExternalURL: "http://console.example.test",
			APIURL:      "http://api.example.test",
			OIDC:        OIDCConfig{IssuerURL: issuer.URL, ClientID: "railgrid"},
			DeviceStore: store,
		}, users)
		if err != nil {
			t.Fatal(err)
		}
		if vw.oidc.deviceLoginEnabled() {
			t.Fatal("deviceLoginEnabled = true for non-HTTPS apiURL")
		}
		router := mux.NewRouter()
		vw.oidc.RegisterRoutes(router)
		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, PathDeviceStart},
			{http.MethodGet, PathDeviceVerify},
		} {
			reply := httptest.NewRecorder()
			router.ServeHTTP(reply, httptest.NewRequest(tc.method, tc.path, nil))
			if reply.Code != http.StatusNotFound {
				t.Fatalf("%s %s on non-HTTPS = HTTP %d, want 404", tc.method, tc.path, reply.Code)
			}
		}
		direct := httptest.NewRecorder()
		vw.oidc.startDeviceLogin(direct, httptest.NewRequest(http.MethodPost, PathDeviceStart, nil))
		if direct.Code != http.StatusServiceUnavailable {
			t.Fatalf("direct startDeviceLogin on non-HTTPS = HTTP %d, want 503", direct.Code)
		}
	})
}

func TestDeviceRequesterNetwork(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	for _, test := range []struct {
		name, peer, forwarded, want string
		trusted                     []netip.Prefix
	}{
		{"unconfigured", "10.0.0.1:80", "192.0.2.5", "Unavailable", nil},
		{"missing forwarding header", "10.0.0.1:80", "", "Unavailable", trusted},
		{"invalid forwarding header", "10.0.0.1:80", "invalid", "Unavailable", trusted},
		{"unparseable peer", "invalid", "", "Unavailable", trusted},
		{"ipv4", "10.0.0.1:80", "192.0.2.5", "192.0.2.0/24", trusted},
		{"mapped ipv4", "10.0.0.1:80", "::ffff:192.0.2.5", "192.0.2.0/24", trusted},
		{"ipv6", "10.0.0.1:80", "2001:db8:1234:5678::1", "2001:db8:1234::/48", trusted},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, PathDeviceStart, nil)
			req.RemoteAddr = test.peer
			if test.forwarded != "" {
				req.Header.Set("X-Forwarded-For", test.forwarded)
			}
			if got := deviceRequesterNetwork(req, test.trusted); got != test.want {
				t.Fatalf("network = %q, want %q", got, test.want)
			}
		})
	}
}

type stubDeviceStore struct {
	entries map[string][]byte
}

func (s *stubDeviceStore) CreateIfAbsent(_ context.Context, key string, value []byte, _ time.Time) (bool, error) {
	if _, ok := s.entries[key]; ok {
		return false, nil
	}
	s.entries[key] = value
	return true, nil
}

func (s *stubDeviceStore) Get(_ context.Context, key string) ([]byte, error) {
	v, ok := s.entries[key]
	if !ok {
		return nil, sharedstore.ErrNotFound
	}
	return v, nil
}

func (s *stubDeviceStore) Take(ctx context.Context, key string) ([]byte, error) {
	v, err := s.Get(ctx, key)
	delete(s.entries, key)
	return v, err
}

func (s *stubDeviceStore) Delete(_ context.Context, key string) error {
	delete(s.entries, key)
	return nil
}

func (s *stubDeviceStore) AllowInterval(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}

func TestDeviceApproveExpiredRequestDoesNotEmitSessionCookie(t *testing.T) {
	const code = "ABCD2345"
	expiredPayload, err := json.Marshal(deviceRequest{
		PollKey:   "poll",
		StartedAt: time.Now().Add(-15 * time.Minute),
		ExpiresAt: time.Now().Add(-1 * time.Minute),
		Network:   "198.51.100.0/24",
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &stubDeviceStore{entries: map[string][]byte{"user:" + code: expiredPayload}}
	h := &Handler{apiURL: "https://api.example.test", deviceStore: store}

	previewReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{"user_code": {code}}.Encode()))
	previewReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	previewReply := httptest.NewRecorder()
	h.approveDeviceLogin(previewReply, previewReq)
	if previewReply.Code != http.StatusBadRequest {
		t.Fatalf("expired preview = HTTP %d, want 400", previewReply.Code)
	}
	if len(previewReply.Result().Cookies()) != 0 {
		t.Fatalf("expired preview must not set cookies, got %+v", previewReply.Result().Cookies())
	}

	confirmation := oauth2.GenerateVerifier()
	confirmCookie := deviceBrowserCookie("confirm:"+code, confirmation, 60)
	confirmReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{
		"user_code": {code}, "confirmation": {confirmation}, "confirm": {"1"},
	}.Encode()))
	confirmReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	confirmReq.AddCookie(confirmCookie)
	confirmReply := httptest.NewRecorder()
	h.approveDeviceLogin(confirmReply, confirmReq)
	if confirmReply.Code != http.StatusGone {
		t.Fatalf("expired confirm = HTTP %d, want 410", confirmReply.Code)
	}
	cleared := false
	for _, ck := range confirmReply.Result().Cookies() {
		if ck.Name == confirmCookie.Name && ck.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expired confirm must clear confirmation cookie, got %+v", confirmReply.Result().Cookies())
	}
	assertBrandedStatusError(t, confirmReply, "CLI sign-in expired")
}

func assertBrandedStatusError(t *testing.T, reply *httptest.ResponseRecorder, wantHeading string) {
	t.Helper()
	if got := reply.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := reply.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") || !strings.Contains(got, "default-src 'none'") {
		t.Fatalf("unexpected CSP header: %q", got)
	}
	if got := reply.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	body := reply.Body.String()
	for _, want := range []string{`class="railgrid-status railgrid-status--error"`, wantHeading, `role="alert"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("status error page missing %q: %s", want, body)
		}
	}
}

func TestDevicePagesBrandingEscapingAndErrors(t *testing.T) {
	const code = "ABCD2345"
	requestPayload, err := json.Marshal(deviceRequest{
		PollKey:   "poll",
		StartedAt: time.Date(2026, 12, 19, 1, 2, 3, 0, time.UTC),
		ExpiresAt: time.Now().Add(10 * time.Minute),
		Network:   `<script>alert(1)</script>`,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := &stubDeviceStore{entries: map[string][]byte{"user:" + code: requestPayload}}
	h := &Handler{apiURL: "https://api.example.test", deviceStore: store}

	// Code entry page branding, theme tokens, and strict CSP.
	getReply := httptest.NewRecorder()
	h.showDeviceCodePage(getReply, httptest.NewRequest(http.MethodGet, PathDeviceVerify, nil))
	if getReply.Code != http.StatusOK {
		t.Fatalf("GET device page = HTTP %d, want 200", getReply.Code)
	}
	if got := getReply.Header().Get("Content-Security-Policy"); got != "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'" {
		t.Fatalf("unexpected CSP: %q", got)
	}
	if got := getReply.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("code page X-Content-Type-Options = %q, want nosniff", got)
	}
	getBody := getReply.Body.String()
	for _, want := range []string{
		`<span>Railgrid</span>`,
		`class="railgrid-brand__mark"`,
		`--railgrid-surface: #0a0b12`,
		`@media (prefers-color-scheme: light)`,
		`--railgrid-surface: #f1f1f6`,
		`name="user_code"`,
		`aria-describedby="code-hint"`,
	} {
		if !strings.Contains(getBody, want) {
			t.Fatalf("code page missing %q: %s", want, getBody)
		}
	}
	for _, forbid := range []string{`<script`, `url(`, `fonts.googleapis.com`} {
		if strings.Contains(getBody, forbid) {
			t.Fatalf("code page contains forbidden token %q", forbid)
		}
	}

	// Invalid code renders accessible error state.
	errReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{"user_code": {"INVALID1"}}.Encode()))
	errReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	errReply := httptest.NewRecorder()
	h.approveDeviceLogin(errReply, errReq)
	if errReply.Code != http.StatusBadRequest {
		t.Fatalf("invalid code = HTTP %d, want 400", errReply.Code)
	}
	errBody := errReply.Body.String()
	for _, want := range []string{
		`role="alert" aria-live="assertive"`,
		`aria-invalid="true"`,
		`aria-describedby="code-error code-hint"`,
		`That code is invalid, expired, or already used.`,
	} {
		if !strings.Contains(errBody, want) {
			t.Fatalf("code error page missing %q: %s", want, errBody)
		}
	}

	// Confirm page renders escaped metadata, security notice, and approve/cancel controls.
	confirmReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{"user_code": {code}}.Encode()))
	confirmReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	confirmReply := httptest.NewRecorder()
	h.approveDeviceLogin(confirmReply, confirmReq)
	if confirmReply.Code != http.StatusOK {
		t.Fatalf("confirm preview = HTTP %d, want 200", confirmReply.Code)
	}
	if got := confirmReply.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("confirm page X-Content-Type-Options = %q, want nosniff", got)
	}
	confirmBody := confirmReply.Body.String()
	if strings.Contains(confirmBody, `<script>alert(1)</script>`) {
		t.Fatalf("confirm page did not escape network: %s", confirmBody)
	}
	for _, want := range []string{
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`ABCD-2345`,
		`2026-12-19 01:02:03 UTC`,
		`class="notice"`,
		`name="confirm" value="1"`,
		`Approve CLI sign-in`,
		`href="/services/authentication/device"`,
	} {
		if !strings.Contains(confirmBody, want) {
			t.Fatalf("confirm page missing %q: %s", want, confirmBody)
		}
	}

	// Malformed form body returns branded 400 status error.
	badFormReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader("%zz"))
	badFormReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badFormReply := httptest.NewRecorder()
	h.approveDeviceLogin(badFormReply, badFormReq)
	if badFormReply.Code != http.StatusBadRequest {
		t.Fatalf("bad form = HTTP %d, want 400", badFormReply.Code)
	}
	assertBrandedStatusError(t, badFormReply, "Invalid sign-in request")

	// Missing/invalid browser cookie on callback returns branded 400 status error.
	badStateReply := httptest.NewRecorder()
	_, ok := h.takeDeviceBrowserState(badStateReply, httptest.NewRequest(http.MethodGet, PathCallback+"?state=device.invalid", nil), "device.invalid")
	if ok || badStateReply.Code != http.StatusBadRequest {
		t.Fatalf("bad callback state = ok:%v HTTP %d, want false/400", ok, badStateReply.Code)
	}
	assertBrandedStatusError(t, badStateReply, "Invalid or expired sign-in")

	// Missing OIDC authorization code on device callback returns branded 400 status error.
	validState := deviceStatePrefix + oauth2.GenerateVerifier()
	browserSecret := oauth2.GenerateVerifier()
	recordPayload, err := json.Marshal(deviceBrowserState{
		deviceRequest: deviceRequest{
			PollKey:   "poll2",
			StartedAt: time.Now(),
			ExpiresAt: time.Now().Add(5 * time.Minute),
		},
		Verifier:    oauth2.GenerateVerifier(),
		BrowserHash: deviceDigest(browserSecret),
	})
	if err != nil {
		t.Fatal(err)
	}
	store.entries["oidc:"+validState] = recordPayload
	cbReq := httptest.NewRequest(http.MethodGet, PathCallback+"?state="+validState, nil)
	cbReq.AddCookie(deviceBrowserCookie(validState, browserSecret, 300))
	cbReply := httptest.NewRecorder()
	h.HandleCallback(cbReply, cbReq)
	if cbReply.Code != http.StatusBadRequest {
		t.Fatalf("missing code callback = HTTP %d, want 400", cbReply.Code)
	}
	assertBrandedStatusError(t, cbReply, "CLI sign-in failed")

	// Space-separated, padded, and lowercase user codes normalize cleanly.
	for _, rawCode := range []string{"abcd 2345", "  abcd - 2345  ", "abcd2345"} {
		req := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{"user_code": {rawCode}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reply := httptest.NewRecorder()
		h.approveDeviceLogin(reply, req)
		if reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), "ABCD-2345") {
			t.Fatalf("normalized code %q = HTTP %d, body missing ABCD-2345", rawCode, reply.Code)
		}
	}

	// Empty requester network renders "Unavailable" rather than a blank field.
	emptyNetPayload, err := json.Marshal(deviceRequest{
		PollKey:   "poll3",
		StartedAt: time.Date(2026, 12, 19, 1, 2, 3, 0, time.UTC),
		ExpiresAt: time.Now().Add(10 * time.Minute),
		Network:   "",
	})
	if err != nil {
		t.Fatal(err)
	}
	store.entries["user:EFGH6789"] = emptyNetPayload
	emptyNetReq := httptest.NewRequest(http.MethodPost, PathDeviceVerify, strings.NewReader(url.Values{"user_code": {"EFGH-6789"}}.Encode()))
	emptyNetReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	emptyNetReply := httptest.NewRecorder()
	h.approveDeviceLogin(emptyNetReply, emptyNetReq)
	if emptyNetReply.Code != http.StatusOK || !strings.Contains(emptyNetReply.Body.String(), `<dd class="mono-value">Unavailable</dd>`) {
		t.Fatalf("empty network confirm = HTTP %d, missing Unavailable: %s", emptyNetReply.Code, emptyNetReply.Body.String())
	}
}
