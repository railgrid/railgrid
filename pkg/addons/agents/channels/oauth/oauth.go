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

// Package oauth connects a Channel to its chat service with OAuth instead of
// a pasted token: a person asks for the authorize URL (the channels'
// authorize verb), signs in at the service, and the service sends them back
// to the add-on's public listener (GET /oauth/callback), which exchanges the
// code and writes the token into the Secret the Channel names, under the
// "token" key a Channel reads. Slack is the one channel type that has it.
//
// The OAuth app is the Channel's own (client_id and client_secret in its
// Secret) or the operator's (AGENTS_SLACK_OAUTH_CLIENT_ID and _SECRET). The
// state that travels through the service is signed with the add-on's
// inbound key and expires in 15 minutes: it is the only credential the
// callback has.
package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// CallbackPath is where the service sends the person back, on the public
// listener.
const CallbackPath = "/oauth/callback"

// stateTTL is how long a person has to sign in.
const stateTTL = 15 * time.Minute

// Keys of the Channel's Secret the flow reads and writes, besides "token".
const (
	SecretKeyClientID     = "client_id"
	SecretKeyClientSecret = "client_secret"
	SecretKeyRefreshToken = "refresh_token"
	SecretKeyExpiry       = "expiry"
)

// Keys of the Channel's spec.config that tune the flow.
const (
	// ConfigScopes is the comma-separated scopes to ask for; default
	// DefaultSlackScopes.
	ConfigScopes = "oauthScopes"
	// ConfigAuthorizeURL and ConfigTokenURL override the service's
	// endpoints.
	ConfigAuthorizeURL = "oauthAuthorizeURL"
	ConfigTokenURL     = "oauthTokenURL"
)

// DefaultSlackScopes are what a Slack bot needs to answer where it is
// written to.
const DefaultSlackScopes = "chat:write,channels:history,groups:history,im:history"

// preset is a service's endpoints.
type preset struct {
	AuthorizeURL string
	TokenURL     string
	// ScopeSep joins scopes (Slack's is a comma).
	ScopeSep string
}

var presets = map[string]preset{
	agentsv1alpha1.ChannelSlack: {
		AuthorizeURL: "https://slack.com/oauth/v2/authorize",
		TokenURL:     "https://slack.com/api/oauth.v2.access",
		ScopeSep:     ",",
	},
}

// Supported reports whether a Channel of type typ connects with OAuth.
func Supported(typ string) bool {
	_, ok := presets[typ]
	return ok
}

// App is an OAuth app's credentials.
type App struct {
	ClientID     string
	ClientSecret string
}

// AppsFromEnv are the operator's OAuth apps, by channel type:
// AGENTS_SLACK_OAUTH_CLIENT_ID and AGENTS_SLACK_OAUTH_CLIENT_SECRET.
func AppsFromEnv() map[string]App {
	out := map[string]App{}
	for typ, prefix := range map[string]string{agentsv1alpha1.ChannelSlack: "AGENTS_SLACK_OAUTH"} {
		app := App{ClientID: strings.TrimSpace(os.Getenv(prefix + "_CLIENT_ID")), ClientSecret: strings.TrimSpace(os.Getenv(prefix + "_CLIENT_SECRET"))}
		if app.ClientID != "" && app.ClientSecret != "" {
			out[typ] = app
		}
	}
	return out
}

// Flow is the OAuth flow of the add-on's Channels.
type Flow struct {
	// PublicURL is the add-on's public address, which the callback is on.
	PublicURL string
	// Key signs the state.
	Key []byte
	// Apps are the operator's OAuth apps by channel type.
	Apps map[string]App
	// HTTPClient talks to the token endpoint; nil is a 20s client.
	HTTPClient *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// ErrUnsupported is a Channel that does not connect with OAuth, or is not
// set up to.
var ErrUnsupported = errors.New("the channel cannot connect with OAuth")

func (f *Flow) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// state is what travels through the service and back.
type state struct {
	Cluster  string `json:"c"`
	Channel  string `json:"n"`
	Redirect string `json:"r"`
	Expiry   int64  `json:"e"`
}

func (f *Flow) sign(payload string) string {
	mac := hmac.New(sha256.New, f.Key)
	mac.Write([]byte("oauth-state/" + payload))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

func (f *Flow) encode(st state) string {
	raw, _ := json.Marshal(st)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + f.sign(payload)
}

func (f *Flow) decode(s string) (state, error) {
	payload, sig, ok := strings.Cut(s, ".")
	if !ok || len(f.Key) == 0 || !hmac.Equal([]byte(f.sign(payload)), []byte(sig)) {
		return state{}, errors.New("invalid state")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return state{}, errors.New("invalid state")
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		return state{}, errors.New("invalid state")
	}
	if f.now().Unix() > st.Expiry {
		return state{}, errors.New("the sign-in took too long: start it again")
	}
	return st, nil
}

// endpoints are the Channel's: its type's, with spec.config's overrides.
func endpoints(ch *agentsv1alpha1.Channel) (preset, error) {
	p, ok := presets[ch.Spec.Type]
	if !ok {
		return preset{}, fmt.Errorf("%w: a %s channel has no OAuth sign-in", ErrUnsupported, ch.Spec.Type)
	}
	if v := strings.TrimSpace(ch.Spec.Config[ConfigAuthorizeURL]); v != "" {
		p.AuthorizeURL = v
	}
	if v := strings.TrimSpace(ch.Spec.Config[ConfigTokenURL]); v != "" {
		p.TokenURL = v
	}
	return p, nil
}

// app is the OAuth app of the Channel: its own, from its Secret, else the
// operator's.
func (f *Flow) app(ctx context.Context, c client.Reader, ch *agentsv1alpha1.Channel) (App, error) {
	if ch.Spec.SecretRef != nil && ch.Spec.SecretRef.Name != "" {
		var secret corev1.Secret
		err := c.Get(ctx, types.NamespacedName{Namespace: agentsv1alpha1.SecretNamespace, Name: ch.Spec.SecretRef.Name}, &secret)
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
			return App{}, err
		}
		own := App{ClientID: strings.TrimSpace(string(secret.Data[SecretKeyClientID])), ClientSecret: strings.TrimSpace(string(secret.Data[SecretKeyClientSecret]))}
		if own.ClientID != "" && own.ClientSecret != "" {
			return own, nil
		}
	}
	if app, ok := f.Apps[ch.Spec.Type]; ok {
		return app, nil
	}
	return App{}, fmt.Errorf("%w: no OAuth app: the operator has not configured a %s app, so the channel's secret needs %q and %q", ErrUnsupported, ch.Spec.Type, SecretKeyClientID, SecretKeyClientSecret)
}

// Authorize is the URL a person signs in at to connect ch, in the
// workspace c addresses.
func (f *Flow) Authorize(ctx context.Context, c client.Reader, cluster string, ch *agentsv1alpha1.Channel) (string, error) {
	p, err := endpoints(ch)
	if err != nil {
		return "", err
	}
	if ch.Spec.SecretRef == nil || strings.TrimSpace(ch.Spec.SecretRef.Name) == "" {
		return "", fmt.Errorf("%w: set spec.secretRef to the Secret the token is written to", ErrUnsupported)
	}
	base := strings.TrimRight(strings.TrimSpace(f.PublicURL), "/")
	if base == "" || len(f.Key) == 0 {
		return "", fmt.Errorf("%w: the add-on has no public address to come back to (AGENTS_PUBLIC_URL)", ErrUnsupported)
	}
	app, err := f.app(ctx, c, ch)
	if err != nil {
		return "", err
	}
	redirect := base + CallbackPath
	scopes := strings.TrimSpace(ch.Spec.Config[ConfigScopes])
	if scopes == "" {
		scopes = DefaultSlackScopes
	}
	var list []string
	for _, s := range strings.Split(scopes, ",") {
		if s = strings.TrimSpace(s); s != "" {
			list = append(list, s)
		}
	}
	q := url.Values{
		"client_id":    {app.ClientID},
		"redirect_uri": {redirect},
		"state":        {f.encode(state{Cluster: cluster, Channel: ch.Name, Redirect: redirect, Expiry: f.now().Add(stateTTL).Unix()})},
		"scope":        {strings.Join(list, p.ScopeSep)},
	}
	return p.AuthorizeURL + "?" + q.Encode(), nil
}

// Workspace is the add-on's client in a workspace, as the callback reaches
// it: by the cluster the state names.
type Workspace func(ctx context.Context, cluster string) (client.Client, error)

// Callback completes a sign-in: checks the state, exchanges the code and
// writes the token into the Channel's Secret. It returns the Channel's
// name, for the page the person is shown.
func (f *Flow) Callback(ctx context.Context, workspace Workspace, rawState, code string) (string, error) {
	st, err := f.decode(rawState)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(code) == "" {
		return "", errors.New("the service sent no code")
	}
	c, err := workspace(ctx, st.Cluster)
	if err != nil {
		return "", err
	}
	var ch agentsv1alpha1.Channel
	if err := c.Get(ctx, types.NamespacedName{Name: st.Channel}, &ch); err != nil {
		return "", err
	}
	p, err := endpoints(&ch)
	if err != nil {
		return "", err
	}
	if ch.Spec.SecretRef == nil || ch.Spec.SecretRef.Name == "" {
		return "", fmt.Errorf("%w: the channel names no Secret", ErrUnsupported)
	}
	app, err := f.app(ctx, c, &ch)
	if err != nil {
		return "", err
	}
	tok, err := f.exchange(ctx, p.TokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {app.ClientID},
		"client_secret": {app.ClientSecret},
		"code":          {code},
		"redirect_uri":  {st.Redirect},
	})
	if err != nil {
		return "", fmt.Errorf("the token exchange failed: %w", err)
	}
	updates := map[string]string{agentsv1alpha1.SecretKeyToken: tok.AccessToken}
	if tok.RefreshToken != "" {
		updates[SecretKeyRefreshToken] = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		updates[SecretKeyExpiry] = f.now().Add(time.Duration(tok.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	if err := writeSecret(ctx, c, ch.Spec.SecretRef.Name, updates); err != nil {
		return "", fmt.Errorf("storing the token: %w", err)
	}
	return ch.Name, nil
}

// token is a token endpoint's answer.
type token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
	// OK is Slack's verdict.
	OK *bool `json:"ok,omitempty"`
}

func (f *Flow) exchange(ctx context.Context, tokenURL string, form url.Values) (token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	hc := f.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return token{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var tok token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return token{}, fmt.Errorf("reading the token response (HTTP %d)", resp.StatusCode)
	}
	switch {
	case tok.Error != "":
		return token{}, fmt.Errorf("%s: %s", tok.Error, tok.ErrorDesc)
	case tok.OK != nil && !*tok.OK:
		return token{}, errors.New("the service refused the exchange")
	case tok.AccessToken == "":
		return token{}, fmt.Errorf("no access_token in the response (HTTP %d)", resp.StatusCode)
	}
	return tok, nil
}

// writeSecret merges keys into the Secret, creating it labelled for the
// add-on to read when it is not there.
func writeSecret(ctx context.Context, c client.Client, name string, updates map[string]string) error {
	var secret corev1.Secret
	err := c.Get(ctx, types.NamespacedName{Namespace: agentsv1alpha1.SecretNamespace, Name: name}, &secret)
	if apierrors.IsNotFound(err) {
		secret = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: agentsv1alpha1.SecretNamespace,
				// The label keeps it inside the export's claim on Secrets.
				Labels: map[string]string{agentsv1alpha1.OwnerLabel: agentsv1alpha1.SecretOwner},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{},
		}
		for k, v := range updates {
			secret.Data[k] = []byte(v)
		}
		return c.Create(ctx, &secret)
	}
	if err != nil {
		return err
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	for k, v := range updates {
		secret.Data[k] = []byte(v)
	}
	return c.Update(ctx, &secret)
}
