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

package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
)

const (
	// DefaultClientID is the client the platform is registered as with the
	// managed Dex. It is the hub's own default for --idp-client-id.
	DefaultClientID = "railgrid"

	// issuerPath is the path of the managed Dex's issuer, and so the prefix
	// of everything Dex serves.
	issuerPath = "/dex"

	// callbackPath is where the identity provider sends the browser back
	// to, below spec.apiURL (the hub's sign-in is a kcp path): the hub's
	// authentication.PathCallback. The hub is the only redirect target
	// Dex sees; the CLI's and the portal's own callbacks are the hub's
	// business.
	callbackPath = "/services/authentication/oidc/callback"
)

// kubectlRedirectURIs are the addresses the kubectl oidc-login plugin listens
// on by default. The workspace kubeconfigs the hub hands out sign in with it,
// as this same client.
var kubectlRedirectURIs = []string{"http://localhost:8000", "http://localhost:18000"}

// dexIssuer is the managed Dex's issuer and the host it is served at, without
// a port: what a route matches. problem says, when it is not empty, why no
// issuer can be made.
func dexIssuer(p *operatorv1alpha1.Platform) (issuer, routeHost, problem string) {
	host := ""
	source := "spec.identity.dex.hostname"
	if p.Spec.Identity.Dex != nil {
		host = p.Spec.Identity.Dex.Hostname
	}
	if host == "" {
		source = "spec.externalURL"
		external, err := url.Parse(p.Spec.ExternalURL)
		if err != nil || external.Host == "" {
			return "", "", "spec.externalURL is not a URL with a host"
		}
		host = external.Host
	}
	u, err := url.Parse("https://" + host + issuerPath)
	if err != nil || u.Host != host || u.Hostname() == "" || u.Path != issuerPath || u.User != nil {
		return "", "", source + " does not name a host"
	}
	return u.String(), u.Hostname(), ""
}

// connectors returns the connectors of the managed Dex: the spec's, then the
// ones in the Secret configSecretRef names. It returns a Result only when
// they cannot be used. Nothing of a connector but its position and id goes
// into a message: the Secret's ones carry credentials.
func (r *reconciler) connectors(ctx context.Context, p *operatorv1alpha1.Platform) ([]any, *platform.Result, error) {
	dex := p.Spec.Identity.Dex
	if dex == nil {
		return nil, nil, nil
	}
	notReady := func(reason, format string, args ...any) ([]any, *platform.Result, error) {
		return nil, ptr.To(platform.NotReady(reason, fmt.Sprintf(format, args...))), nil
	}

	var all []any
	seen := map[string]string{}
	add := func(connector map[string]any, where string) string {
		for _, field := range []string{"type", "id", "name"} {
			if value, _ := connector[field].(string); value == "" {
				return fmt.Sprintf("%s has no %q", where, field)
			}
		}
		id := connector["id"].(string)
		if earlier, ok := seen[id]; ok {
			return fmt.Sprintf("%s has the id %q, which %s has as well", where, id, earlier)
		}
		seen[id] = where
		all = append(all, connector)
		return ""
	}

	for i, c := range dex.Connectors {
		where := fmt.Sprintf("spec.identity.dex.connectors[%d]", i)
		var connector map[string]any
		if err := json.Unmarshal(c.Raw, &connector); err != nil || connector == nil {
			return notReady(ReasonConnectorInvalid, "%s is not an object", where)
		}
		if problem := add(connector, where); problem != "" {
			return notReady(ReasonConnectorInvalid, "%s", problem)
		}
	}

	if ref := dex.ConfigSecretRef; ref != nil {
		var secret corev1.Secret
		if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, &secret); err != nil {
			if apierrors.IsNotFound(err) {
				return notReady(ReasonConfigSecretNotFound,
					"Secret %s/%s, named by spec.identity.dex.configSecretRef, does not exist", p.Namespace, ref.Name)
			}
			return nil, nil, fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, ref.Name, err)
		}
		value, ok := secret.Data[ref.Key]
		if !ok {
			return notReady(ReasonConfigSecretKeyMissing,
				"Secret %s/%s has no key %q, named by spec.identity.dex.configSecretRef", p.Namespace, ref.Name, ref.Key)
		}
		var list []map[string]any
		// The error is not repeated: it quotes the text it could not
		// parse.
		if err := yaml.Unmarshal(value, &list); err != nil {
			return notReady(ReasonConnectorInvalid,
				"Key %q of Secret %s/%s is not a YAML list of Dex connectors", ref.Key, p.Namespace, ref.Name)
		}
		for i, connector := range list {
			where := fmt.Sprintf("entry %d of key %q of Secret %s/%s", i, ref.Key, p.Namespace, ref.Name)
			if connector == nil {
				return notReady(ReasonConnectorInvalid, "%s is not an object", where)
			}
			if problem := add(connector, where); problem != "" {
				return notReady(ReasonConnectorInvalid, "%s", problem)
			}
		}
	}
	return all, nil, nil
}

// dexConfig is what the Dex configuration is rendered from.
type dexConfig struct {
	issuer      string
	clientID    string
	externalURL string
	consoleURL  string
	connectors  []any
	// static is the local user, set when there is no connector.
	static *staticUser
}

// originOf returns raw's origin (scheme://host[:port]) with scheme and host
// lowercased and default ports removed, or "" if raw is not an HTTP(S) URL.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

// render returns the Dex configuration file. The same input gives the same
// bytes, so that its hash changes only when the configuration does.
func (c dexConfig) render() ([]byte, error) {
	redirectURIs := []any{c.externalURL + callbackPath}
	for _, uri := range kubectlRedirectURIs {
		redirectURIs = append(redirectURIs, uri)
	}
	web := map[string]any{"http": net.JoinHostPort("0.0.0.0", strconv.Itoa(dexPort))}
	if origin := originOf(c.consoleURL); origin != "" {
		web["allowedOrigins"] = []any{origin}
	}
	config := map[string]any{
		"issuer": c.issuer,
		// Dex's state is objects of dex.coreos.com in the pod's own
		// namespace, written as the pod's ServiceAccount.
		"storage": map[string]any{
			"type":   "kubernetes",
			"config": map[string]any{"inCluster": true},
		},
		// Plain HTTP: the Gateway terminates TLS. Dex does not tie the
		// issuer's scheme to its listener's.
		"web": web,
		// Allow concurrent refreshes (e.g. multiple browser tabs) within a
		// short window without triggering refresh-token reuse revocation.
		"expiry": map[string]any{
			"refreshTokens": map[string]any{
				"reuseInterval": "30s",
			},
		},
		// The one client is the platform itself; asking the user to
		// approve it tells them nothing.
		"oauth2": map[string]any{"skipApprovalScreen": true},
		"staticClients": []any{map[string]any{
			"id":   c.clientID,
			"name": "Railgrid",
			// A PKCE public client. No secret: Dex compares the secret
			// of a public client too, and the hub sends none.
			"public":       true,
			"redirectURIs": redirectURIs,
		}},
		"enablePasswordDB": c.static != nil,
	}
	if len(c.connectors) > 0 {
		config["connectors"] = c.connectors
	}
	if c.static != nil {
		config["staticPasswords"] = []any{map[string]any{
			"email":    c.static.email,
			"username": c.static.username,
			"userID":   c.static.userID,
			"hash":     c.static.hash,
		}}
	}
	rendered, err := yaml.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("rendering the Dex configuration: %w", err)
	}
	return rendered, nil
}

// configHash is the pod template's annotation for a rendered configuration.
func configHash(rendered []byte) string {
	sum := sha256.Sum256(rendered)
	return hex.EncodeToString(sum[:])
}
