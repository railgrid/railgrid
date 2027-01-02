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

// Package turnauth signs and verifies short-lived Ed25519 turn-identity JWTs
// attached to agent MCP tool calls (X-Railgrid-Turn-Assertion).
//
// Add-ons verify assertions locally against the hub's JWKS endpoint
// (GET /services/authentication/turns/jwks) with no cross-addon RPC and no
// dependency on the agents add-on.
package turnauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"
)

const (
	// HeaderTurnAssertion carries the signed compact JWS on MCP requests.
	HeaderTurnAssertion = "X-Railgrid-Turn-Assertion"
	// PathTurnsJWKS is the hub route serving the Ed25519 public JWKS.
	PathTurnsJWKS = "/services/authentication/turns/jwks"
	// TokenType is the JWT "typ" header value for turn assertions.
	TokenType = "railgrid-turn+jwt"
	// Algorithm is the only JWS signing algorithm accepted.
	Algorithm = "EdDSA"
	// Issuer is the expected "iss" claim for hub-issued turn assertions.
	Issuer = "railgrid:turns"

	// ModeInteractive marks a turn started by a workspace human in chat.
	ModeInteractive = "interactive"
	// ModeAutonomous marks an unattended/background turn or system run.
	ModeAutonomous = "autonomous"

	// VisibilityPrivate marks a private interactive chat session.
	VisibilityPrivate = "private"
	// VisibilityShared marks a shared interactive chat session.
	VisibilityShared = "shared"

	// DefaultTTL is the lifetime of a signed turn assertion.
	DefaultTTL = 60 * time.Second
	// MaxTTL is the maximum lifetime accepted for a turn assertion in Sign and Verify.
	MaxTTL = 2 * DefaultTTL
	// ClockSkew is the allowed clock skew when validating iat/exp.
	ClockSkew = 5 * time.Second
	// JWKSCacheTTL is how long a verified JWKS document is cached.
	JWKSCacheTTL = 5 * time.Minute
	// jwksRefreshBackoff rate-limits forced JWKS refreshes on unknown kid or fetch failure.
	jwksRefreshBackoff = 10 * time.Second
	// jwksLoadTimeout bounds outbound JWKS and key-source refreshes.
	jwksLoadTimeout = 10 * time.Second
	// signerKeyCacheTTL is how long a Signer caches the active KeySet.
	// Rotation must account for signerKeyCacheTTL (+ DefaultTTL grace) when
	// retiring an old key from signing.previous.
	signerKeyCacheTTL = time.Minute
	// maxJWKSBytes bounds JWKS response reads.
	maxJWKSBytes = 256 << 10
	// maxJWKSKeys bounds the number of keys accepted from a KeySet or JWKS document.
	maxJWKSKeys = 32
	// maxPreviousKeys bounds signing.previous entries read from a Secret.
	maxPreviousKeys = 8
	// maxActGroups bounds the number of act_groups accepted in a turn assertion.
	maxActGroups = 64
	// maxTokenBytes bounds incoming compact JWT sizes.
	maxTokenBytes = 16 << 10
	// agentSAPrefix matches workloadidentity.Name("agent", name, uid) in default namespace.
	agentSAPrefix = "system:serviceaccount:default:agent-"
	// agentUIDSuffixLen matches workloadidentity's 10 lowercase hex UID hash suffix.
	agentUIDSuffixLen = 10
	// saUsernamePrefix is the Kubernetes ServiceAccount username prefix.
	saUsernamePrefix = "system:serviceaccount:"
)

var (
	// ErrInvalidToken indicates a malformed, expired, forged, or mismatched assertion.
	ErrInvalidToken = errors.New("turnauth: invalid turn assertion")
	// ErrKeysUnavailable indicates the signer or verifier could not load keys.
	ErrKeysUnavailable = errors.New("turnauth: signing keys unavailable")
)

// Claims are the JWT payload claims of a Railgrid turn assertion.
type Claims struct {
	Issuer            string   `json:"iss"`
	Audience          string   `json:"aud"`
	Subject           string   `json:"sub"`
	Cluster           string   `json:"cluster"`
	TurnID            string   `json:"turn_id"`
	Mode              string   `json:"mode"`
	ActUser           string   `json:"act_user,omitempty"`
	ActGroups         []string `json:"act_groups,omitempty"`
	SessionVisibility string   `json:"session_visibility,omitempty"`
	IssuedAt          int64    `json:"iat"`
	ExpiresAt         int64    `json:"exp"`
}

// Actor is the verified turn-actor identity extracted from a turn assertion.
type Actor struct {
	Mode       string
	User       user.Info
	Visibility string
	TurnID     string
}

// KeySet holds the active Ed25519 signing key and previously rotated public keys.
type KeySet struct {
	Signing  ed25519.PrivateKey
	Previous []ed25519.PublicKey
}

// KeySource loads the current turn-identity KeySet.
type KeySource interface {
	Keys(ctx context.Context) (KeySet, error)
}

// Signer signs turn assertions.
type Signer interface {
	Sign(ctx context.Context, claims Claims) (string, error)
}

// JWK represents an Ed25519 public key in JSON Web Key format.
type JWK struct {
	KeyType   string `json:"kty"`
	Curve     string `json:"crv"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
	KeyID     string `json:"kid"`
	X         string `json:"x"`
}

// JWKS is the JSON Web Key Set payload returned by PathTurnsJWKS.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// KeyID derives the stable key identifier for an Ed25519 public key
// (base64url of the first 16 bytes of SHA-256).
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// PublicJWKs returns the JWK entries for a KeySet (signing key first, then previous keys).
// The returned list is capped at maxJWKSKeys.
func PublicJWKs(keys KeySet) []JWK {
	var publics []ed25519.PublicKey
	if len(keys.Signing) == ed25519.PrivateKeySize {
		publics = append(publics, keys.Signing.Public().(ed25519.PublicKey))
	}
	publics = append(publics, keys.Previous...)
	out := make([]JWK, 0, min(len(publics), maxJWKSKeys))
	seen := make(map[string]bool, len(publics))
	for _, pub := range publics {
		if len(out) >= maxJWKSKeys {
			break
		}
		if len(pub) != ed25519.PublicKeySize {
			continue
		}
		kid := KeyID(pub)
		if seen[kid] {
			continue
		}
		seen[kid] = true
		out = append(out, JWK{
			KeyType:   "OKP",
			Curve:     "Ed25519",
			Use:       "sig",
			Algorithm: Algorithm,
			KeyID:     kid,
			X:         base64.RawURLEncoding.EncodeToString(pub),
		})
	}
	return out
}

// IsAgentServiceAccount reports whether username is an agent workload identity
// ServiceAccount generated by workloadidentity.Name("agent", name, uid) in the
// default namespace (system:serviceaccount:default:agent-<slug>-<10 hex chars>).
// Workspace Tokens (system:serviceaccount:default:<user-token>) do not match.
func IsAgentServiceAccount(username string) bool {
	if !strings.HasPrefix(username, agentSAPrefix) {
		return false
	}
	rest := username[len(agentSAPrefix):]
	lastDash := strings.LastIndexByte(rest, '-')
	if lastDash <= 0 {
		return false
	}
	slug := rest[:lastDash]
	suffix := rest[lastDash+1:]
	if len(suffix) != agentUIDSuffixLen {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		isAlnum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')
		if !isAlnum && c != '-' && c != '.' {
			return false
		}
		if (i == 0 || i == len(slug)-1) && !isAlnum {
			return false
		}
	}
	return true
}

func isValidServiceAccount(sub string) bool {
	if !strings.HasPrefix(sub, saUsernamePrefix) {
		return false
	}
	rest := sub[len(saUsernamePrefix):]
	ns, name, ok := strings.Cut(rest, ":")
	if !ok || strings.Contains(name, ":") || ns == "" || name == "" {
		return false
	}
	return !hasWhitespaceOrControl(ns) && !hasWhitespaceOrControl(name)
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasWhitespaceOrControl(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func isValidActUser(actUser string) bool {
	if actUser == "" || actUser != strings.TrimSpace(actUser) || hasControlChar(actUser) {
		return false
	}
	if actUser == "system" || strings.HasPrefix(actUser, "system:") {
		return false
	}
	return true
}

func validateActGroups(groups []string) error {
	if len(groups) > maxActGroups {
		return fmt.Errorf("%w: act_groups exceeds maximum of %d", ErrInvalidToken, maxActGroups)
	}
	for _, g := range groups {
		if g == "" || g != strings.TrimSpace(g) || hasControlChar(g) {
			return fmt.Errorf("%w: act_groups contains invalid group entry", ErrInvalidToken)
		}
		if strings.HasPrefix(g, "system:") && g != "system:authenticated" {
			return fmt.Errorf("%w: act_groups contains disallowed system group", ErrInvalidToken)
		}
	}
	return nil
}

type jwsHeader struct {
	Algorithm string `json:"alg"`
	Type      string `json:"typ"`
	KeyID     string `json:"kid"`
}

var allowedHeaderFields = map[string]bool{
	"alg": true,
	"typ": true,
	"kid": true,
}

var allowedClaimFields = map[string]bool{
	"iss":                true,
	"aud":                true,
	"sub":                true,
	"cluster":            true,
	"turn_id":            true,
	"mode":               true,
	"act_user":           true,
	"act_groups":         true,
	"session_visibility": true,
	"iat":                true,
	"exp":                true,
}

func decodeStrictJSONObject(data []byte, allowed map[string]bool, dst any) error {
	if err := validateStrictJSONObject(data, allowed, true); err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func validateStrictJSONObject(data []byte, allowed map[string]bool, rejectUnknown bool) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("expected JSON object")
	}
	if err := walkStrictObject(dec, allowed, rejectUnknown); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func walkStrictObject(dec *json.Decoder, allowed map[string]bool, rejectUnknown bool) error {
	seen := make(map[string]bool)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("expected object key string")
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seen[key] = true
		if allowed != nil && !allowed[key] {
			if rejectUnknown {
				return fmt.Errorf("unexpected JSON key %q", key)
			}
		}
		if err := walkStrictValue(dec); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return errors.New("expected closing brace")
	}
	return nil
}

func walkStrictValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		return walkStrictObject(dec, nil, false)
	case '[':
		for dec.More() {
			if err := walkStrictValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if ed, ok := end.(json.Delim); !ok || ed != ']' {
			return errors.New("expected closing bracket")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func validateClaimsForSign(c *Claims) error {
	c.Audience = strings.TrimSpace(c.Audience)
	c.Subject = strings.TrimSpace(c.Subject)
	c.Cluster = strings.TrimSpace(c.Cluster)
	c.TurnID = strings.TrimSpace(c.TurnID)
	c.Mode = strings.TrimSpace(c.Mode)
	c.ActUser = strings.TrimSpace(c.ActUser)
	c.SessionVisibility = strings.TrimSpace(c.SessionVisibility)

	if c.Audience == "" || c.Subject == "" || c.Cluster == "" || c.TurnID == "" {
		return fmt.Errorf("%w: aud, sub, cluster, and turn_id are required", ErrInvalidToken)
	}
	if !isValidServiceAccount(c.Subject) {
		return fmt.Errorf("%w: sub must be a ServiceAccount", ErrInvalidToken)
	}
	switch c.Mode {
	case ModeInteractive:
		if !isValidActUser(c.ActUser) {
			return fmt.Errorf("%w: interactive mode requires a non-system act_user", ErrInvalidToken)
		}
		if err := validateActGroups(c.ActGroups); err != nil {
			return err
		}
		if c.SessionVisibility != VisibilityPrivate && c.SessionVisibility != VisibilityShared {
			return fmt.Errorf("%w: interactive mode requires session_visibility private or shared", ErrInvalidToken)
		}
	case ModeAutonomous:
		if c.ActUser != "" {
			return fmt.Errorf("%w: autonomous mode must not set act_user", ErrInvalidToken)
		}
		c.ActGroups = nil
		c.SessionVisibility = ""
	default:
		return fmt.Errorf("%w: mode must be %q or %q", ErrInvalidToken, ModeInteractive, ModeAutonomous)
	}
	return nil
}

// Sign encodes and signs claims with priv as a compact EdDSA JWS.
func Sign(priv ed25519.PrivateKey, claims Claims, now time.Time) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("%w: invalid Ed25519 private key", ErrKeysUnavailable)
	}
	if err := validateClaimsForSign(&claims); err != nil {
		return "", err
	}
	issued := now.UTC().Truncate(time.Second)
	claims.Issuer = Issuer
	if claims.IssuedAt < 0 {
		return "", fmt.Errorf("%w: iat must be non-negative", ErrInvalidToken)
	}
	if claims.IssuedAt == 0 {
		claims.IssuedAt = issued.Unix()
	}
	if claims.ExpiresAt == 0 {
		claims.ExpiresAt = claims.IssuedAt + int64(DefaultTTL/time.Second)
	}
	if claims.ExpiresAt <= claims.IssuedAt {
		return "", fmt.Errorf("%w: exp must be after iat", ErrInvalidToken)
	}
	if claims.ExpiresAt-claims.IssuedAt > int64(MaxTTL/time.Second) {
		return "", fmt.Errorf("%w: token lifetime exceeds MaxTTL", ErrInvalidToken)
	}
	if len(claims.ActGroups) > 0 {
		claims.ActGroups = slices.Clone(claims.ActGroups)
	}

	pub := priv.Public().(ed25519.PublicKey)
	hdrBytes, err := json.Marshal(jwsHeader{
		Algorithm: Algorithm,
		Type:      TokenType,
		KeyID:     KeyID(pub),
	})
	if err != nil {
		return "", err
	}
	claimsBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimsBytes)
	sig := ed25519.Sign(priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

type cachedSigner struct {
	source KeySource
	now    func() time.Time

	loads     singleflight.Group
	mu        sync.Mutex
	keys      KeySet
	keysUntil time.Time
}

// NewSigner returns a Signer that caches keys read from source.
func NewSigner(source KeySource, now func() time.Time) Signer {
	if now == nil {
		now = time.Now
	}
	return &cachedSigner{source: source, now: now}
}

func (s *cachedSigner) Sign(ctx context.Context, claims Claims) (string, error) {
	if s.source == nil {
		return "", ErrKeysUnavailable
	}
	keys, err := s.loadKeys(ctx)
	if err != nil {
		return "", err
	}
	return Sign(keys.Signing, claims, s.now())
}

func (s *cachedSigner) loadKeys(ctx context.Context) (KeySet, error) {
	now := s.now()
	s.mu.Lock()
	if len(s.keys.Signing) == ed25519.PrivateKeySize && now.Before(s.keysUntil) {
		keys := s.keys
		s.mu.Unlock()
		return keys, nil
	}
	s.mu.Unlock()

	result := s.loads.DoChan("keys", func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jwksLoadTimeout)
		defer cancel()
		keys, err := s.source.Keys(loadCtx)

		s.mu.Lock()
		defer s.mu.Unlock()
		now := s.now()
		if err != nil {
			if len(s.keys.Signing) == ed25519.PrivateKeySize && now.Before(s.keysUntil.Add(DefaultTTL)) {
				return s.keys, nil
			}
			return KeySet{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
		}
		if len(keys.Signing) != ed25519.PrivateKeySize {
			return KeySet{}, fmt.Errorf("%w: malformed signing key", ErrKeysUnavailable)
		}
		s.keys = keys
		s.keysUntil = now.Add(signerKeyCacheTTL)
		return keys, nil
	})
	select {
	case loaded := <-result:
		if loaded.Err != nil {
			return KeySet{}, loaded.Err
		}
		keys, ok := loaded.Val.(KeySet)
		if !ok {
			return KeySet{}, fmt.Errorf("%w: invalid key set", ErrKeysUnavailable)
		}
		return keys, nil
	case <-ctx.Done():
		return KeySet{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, ctx.Err())
	}
}

// Verifier verifies signed turn assertions against a static key set or a JWKS endpoint.
type Verifier struct {
	jwksURL    string
	httpClient *http.Client
	timeout    time.Duration

	refreshLoads           singleflight.Group
	mu                     sync.Mutex
	now                    func() time.Time
	keys                   map[string]ed25519.PublicKey
	cacheUntil             time.Time
	unknownKidRefreshUntil time.Time
	refreshFailureUntil    time.Time
	refreshInFlight        bool
	static                 bool
}

// NewStaticVerifier returns a Verifier trusting the given Ed25519 public keys.
func NewStaticVerifier(keys ...ed25519.PublicKey) *Verifier {
	m := make(map[string]ed25519.PublicKey, len(keys))
	for _, pub := range keys {
		if len(pub) == ed25519.PublicKeySize {
			m[KeyID(pub)] = slices.Clone(pub)
		}
	}
	return &Verifier{keys: m, static: true, now: time.Now}
}

func noRedirectClient(httpClient *http.Client) *http.Client {
	var c http.Client
	if httpClient != nil {
		c = *httpClient
	} else {
		c.Timeout = jwksLoadTimeout
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &c
}

// NewVerifierWithURL returns a Verifier that fetches public keys from jwksURL.
func NewVerifierWithURL(jwksURL string, httpClient *http.Client) *Verifier {
	return &Verifier{
		jwksURL:    strings.TrimSpace(jwksURL),
		httpClient: noRedirectClient(httpClient),
		timeout:    jwksLoadTimeout,
		keys:       make(map[string]ed25519.PublicKey),
		now:        time.Now,
	}
}

// NewVerifier returns a Verifier deriving PathTurnsJWKS from baseConfig.Host.
// The HTTP client is anonymous (no bearer token or client credential sent to JWKS),
// preserving only the cluster TLS configuration from baseConfig.
func NewVerifier(baseConfig *rest.Config) (*Verifier, error) {
	if baseConfig == nil {
		return nil, errors.New("turnauth: rest config is required")
	}
	origin, err := hubOrigin(baseConfig.Host)
	if err != nil {
		return nil, err
	}
	anon := rest.AnonymousClientConfig(baseConfig)
	transport, err := rest.TransportFor(anon)
	if err != nil {
		return nil, fmt.Errorf("turnauth: building JWKS transport: %w", err)
	}
	client := &http.Client{Transport: transport, Timeout: jwksLoadTimeout}
	return NewVerifierWithURL(origin+PathTurnsJWKS, client), nil
}

// SetClock overrides the verifier's clock (used in tests).
func (v *Verifier) SetClock(now func() time.Time) {
	if now == nil {
		return
	}
	v.mu.Lock()
	v.now = now
	v.mu.Unlock()
}

func (v *Verifier) clockNow() time.Time {
	v.mu.Lock()
	fn := v.now
	v.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

func hubOrigin(rawHost string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawHost))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("turnauth: invalid hub host %q", rawHost)
	}
	cutAt := len(u.Path)
	if i := strings.Index(u.Path, "/services/"); i >= 0 && i < cutAt {
		cutAt = i
	}
	if i := strings.Index(u.Path, "/clusters/"); i >= 0 && i < cutAt {
		cutAt = i
	}
	u.Path = strings.TrimRight(u.Path[:cutAt], "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// Verify checks token's signature, freshness, and expected audience/cluster/subject bindings.
// Errors never include the raw token value.
func (v *Verifier) Verify(ctx context.Context, token, expectedAudience, expectedCluster, expectedSubject string) (*Actor, error) {
	if v == nil {
		return nil, ErrKeysUnavailable
	}
	if token == "" || len(token) > maxTokenBytes || hasWhitespaceOrControl(token) {
		return nil, fmt.Errorf("%w: empty, oversized, or malformed token", ErrInvalidToken)
	}
	expectedAudience = strings.TrimSpace(expectedAudience)
	expectedCluster = strings.TrimSpace(expectedCluster)
	expectedSubject = strings.TrimSpace(expectedSubject)
	if expectedAudience == "" || expectedCluster == "" || expectedSubject == "" {
		return nil, fmt.Errorf("%w: missing expected binding", ErrInvalidToken)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, fmt.Errorf("%w: malformed compact JWS", ErrInvalidToken)
	}
	hdrBytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid header encoding", ErrInvalidToken)
	}
	var hdr jwsHeader
	if err := decodeStrictJSONObject(hdrBytes, allowedHeaderFields, &hdr); err != nil {
		return nil, fmt.Errorf("%w: invalid header JSON", ErrInvalidToken)
	}
	if hdr.Algorithm != Algorithm || hdr.Type != TokenType || hdr.KeyID == "" {
		return nil, fmt.Errorf("%w: unsupported header alg/typ/kid", ErrInvalidToken)
	}

	sig, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: invalid signature encoding", ErrInvalidToken)
	}

	pub, err := v.keyForID(ctx, hdr.KeyID)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return nil, fmt.Errorf("%w: signature mismatch", ErrInvalidToken)
	}

	claimsBytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid payload encoding", ErrInvalidToken)
	}
	var claims Claims
	if err := decodeStrictJSONObject(claimsBytes, allowedClaimFields, &claims); err != nil {
		return nil, fmt.Errorf("%w: invalid payload JSON", ErrInvalidToken)
	}

	nowUnix := v.clockNow().UTC().Unix()
	skew := int64(ClockSkew / time.Second)
	if claims.Issuer != Issuer {
		return nil, fmt.Errorf("%w: unexpected issuer", ErrInvalidToken)
	}
	if claims.Audience != expectedAudience {
		return nil, fmt.Errorf("%w: audience mismatch", ErrInvalidToken)
	}
	if claims.Cluster != expectedCluster {
		return nil, fmt.Errorf("%w: cluster mismatch", ErrInvalidToken)
	}
	if !isValidServiceAccount(expectedSubject) || claims.Subject != expectedSubject {
		return nil, fmt.Errorf("%w: subject mismatch", ErrInvalidToken)
	}
	if claims.TurnID == "" || strings.TrimSpace(claims.TurnID) != claims.TurnID || hasControlChar(claims.TurnID) {
		return nil, fmt.Errorf("%w: missing or invalid turn_id", ErrInvalidToken)
	}
	if claims.IssuedAt <= 0 || claims.ExpiresAt <= claims.IssuedAt {
		return nil, fmt.Errorf("%w: invalid iat/exp", ErrInvalidToken)
	}
	if claims.ExpiresAt-claims.IssuedAt > int64(MaxTTL/time.Second) {
		return nil, fmt.Errorf("%w: token lifetime exceeds MaxTTL", ErrInvalidToken)
	}
	if nowUnix > claims.ExpiresAt+skew {
		return nil, fmt.Errorf("%w: expired", ErrInvalidToken)
	}
	if nowUnix+skew < claims.IssuedAt {
		return nil, fmt.Errorf("%w: not yet valid", ErrInvalidToken)
	}

	switch claims.Mode {
	case ModeInteractive:
		if !isValidActUser(claims.ActUser) {
			return nil, fmt.Errorf("%w: invalid interactive act_user", ErrInvalidToken)
		}
		if err := validateActGroups(claims.ActGroups); err != nil {
			return nil, err
		}
		if claims.SessionVisibility != VisibilityPrivate && claims.SessionVisibility != VisibilityShared {
			return nil, fmt.Errorf("%w: invalid session_visibility", ErrInvalidToken)
		}
		return &Actor{
			Mode: ModeInteractive,
			User: &user.DefaultInfo{
				Name:   claims.ActUser,
				Groups: slices.Clone(claims.ActGroups),
			},
			Visibility: claims.SessionVisibility,
			TurnID:     claims.TurnID,
		}, nil
	case ModeAutonomous:
		if claims.ActUser != "" {
			return nil, fmt.Errorf("%w: autonomous assertion must not carry act_user", ErrInvalidToken)
		}
		if len(claims.ActGroups) > 0 {
			return nil, fmt.Errorf("%w: autonomous assertion must not carry act_groups", ErrInvalidToken)
		}
		if claims.SessionVisibility != "" {
			return nil, fmt.Errorf("%w: autonomous assertion must not carry session_visibility", ErrInvalidToken)
		}
		return &Actor{
			Mode:   ModeAutonomous,
			TurnID: claims.TurnID,
		}, nil
	default:
		return nil, fmt.Errorf("%w: unknown mode", ErrInvalidToken)
	}
}

func (v *Verifier) keyForID(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	v.mu.Lock()
	if v.static {
		pub, ok := v.keys[kid]
		v.mu.Unlock()
		if !ok {
			return nil, fmt.Errorf("%w: unknown key id", ErrInvalidToken)
		}
		return pub, nil
	}
	now := v.now()
	pub, known := v.keys[kid]
	if known && now.Before(v.cacheUntil) {
		v.mu.Unlock()
		return pub, nil
	}
	if !known && now.Before(v.unknownKidRefreshUntil) {
		v.mu.Unlock()
		return nil, fmt.Errorf("%w: unknown key id", ErrInvalidToken)
	}
	if known && v.refreshInFlight && !now.After(v.cacheUntil.Add(MaxTTL)) {
		v.mu.Unlock()
		return pub, nil
	}
	if now.Before(v.refreshFailureUntil) {
		fallback, fallbackErr := v.cachedKeyAfterRefreshFailureLocked(kid, now)
		v.mu.Unlock()
		return fallback, fallbackErr
	}
	v.mu.Unlock()

	keys, err := v.refreshJWKS(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, ctxErr)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.cachedKeyAfterRefreshFailureLocked(kid, v.now())
	}
	pub, ok := keys[kid]
	if !ok {
		v.mu.Lock()
		v.unknownKidRefreshUntil = v.now().Add(jwksRefreshBackoff)
		v.mu.Unlock()
		return nil, fmt.Errorf("%w: unknown key id", ErrInvalidToken)
	}
	return pub, nil
}

func (v *Verifier) cachedKeyAfterRefreshFailureLocked(kid string, now time.Time) (ed25519.PublicKey, error) {
	if pub, ok := v.keys[kid]; ok && !v.cacheUntil.IsZero() && now.Before(v.cacheUntil.Add(MaxTTL)) {
		return pub, nil
	}
	return nil, ErrKeysUnavailable
}

func (v *Verifier) refreshJWKS(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	result := v.refreshLoads.DoChan("jwks", func() (any, error) {
		v.mu.Lock()
		v.refreshInFlight = true
		v.mu.Unlock()
		timeout := v.timeout
		if timeout <= 0 || timeout > jwksLoadTimeout {
			timeout = jwksLoadTimeout
		}
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		keys, err := v.fetchJWKS(refreshCtx)

		v.mu.Lock()
		defer v.mu.Unlock()
		v.refreshInFlight = false
		now := v.now()
		if err != nil {
			v.refreshFailureUntil = now.Add(jwksRefreshBackoff)
			return nil, err
		}
		v.keys = keys
		v.cacheUntil = now.Add(JWKSCacheTTL)
		v.refreshFailureUntil = time.Time{}
		v.unknownKidRefreshUntil = time.Time{}
		return keys, nil
	})
	select {
	case loaded := <-result:
		if loaded.Err != nil {
			return nil, loaded.Err
		}
		keys, ok := loaded.Val.(map[string]ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("%w: invalid key set from refresh", ErrKeysUnavailable)
		}
		return keys, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, ctx.Err())
	}
}

func (v *Verifier) fetchJWKS(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	if v.jwksURL == "" || v.httpClient == nil {
		return nil, ErrKeysUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: building JWKS request: %w", ErrKeysUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: fetching JWKS: %w", ErrKeysUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%w: JWKS returned HTTP %d", ErrKeysUnavailable, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil || len(body) > maxJWKSBytes {
		return nil, fmt.Errorf("%w: invalid JWKS body", ErrKeysUnavailable)
	}
	if err := validateStrictJSONObject(body, map[string]bool{"keys": true}, true); err != nil {
		return nil, fmt.Errorf("%w: decoding JWKS: %w", ErrKeysUnavailable, err)
	}
	var doc JWKS
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%w: decoding JWKS: %w", ErrKeysUnavailable, err)
	}
	if len(doc.Keys) > maxJWKSKeys {
		return nil, fmt.Errorf("%w: JWKS exceeds maximum key count %d", ErrKeysUnavailable, maxJWKSKeys)
	}
	out := make(map[string]ed25519.PublicKey, len(doc.Keys))
	for _, jwk := range doc.Keys {
		if jwk.KeyType != "OKP" || jwk.Curve != "Ed25519" || jwk.Algorithm != Algorithm || jwk.Use != "sig" || jwk.KeyID == "" {
			continue
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(jwk.X)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			continue
		}
		if _, exists := out[jwk.KeyID]; exists {
			return nil, fmt.Errorf("%w: JWKS contained duplicate key id %q", ErrKeysUnavailable, jwk.KeyID)
		}
		out[jwk.KeyID] = ed25519.PublicKey(raw)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: JWKS contained no usable Ed25519 keys", ErrKeysUnavailable)
	}
	return out, nil
}
