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

// Package appauth holds the canonical app-access URL paths and redaction
// helper shared by the authentication virtual workspace and add-ons that
// drive private app handoffs without pulling in hub dependencies.
package appauth

import (
	"net/url"
	"regexp"
	"strings"
)

const (
	// PathPrefix is the authentication virtual workspace mount prefix.
	PathPrefix = "/services/authentication"
	// PathAuthorize is the gate's authorization endpoint on the hub.
	PathAuthorize = PathPrefix + "/apps/gate/authorize"
	// PathExchange is the gate's token-exchange endpoint on the hub.
	PathExchange = PathPrefix + "/apps/gate/exchange"
	// PathGrant is the console's app-grant endpoint on the hub.
	PathGrant = PathPrefix + "/apps/grant"
	// PathHandoff is the hub's one-use private app handoff endpoint.
	PathHandoff = PathPrefix + "/apps/handoff"
	// LegacyHandoffPath is the legacy console preview-handoff path.
	LegacyHandoffPath = "/auth/apps/preview-handoff"
	// CallbackPath is the gate's callback on the app's host.
	CallbackPath = "/__railgrid/auth/callback"
)

var authURLPattern = regexp.MustCompile(
	`(?i)(https?://[^/\s"'<>]+)?(` +
		strings.Join([]string{
			regexp.QuoteMeta(PathAuthorize),
			regexp.QuoteMeta(PathHandoff),
			regexp.QuoteMeta(CallbackPath),
			regexp.QuoteMeta(LegacyHandoffPath),
		}, "|") +
		`)(\?[^\s"'<>]*)?`,
)

// RedactURLs masks sensitive query parameter values (state, token, and code on
// non-authorize endpoints) inside any app-auth URL appearing in text while
// preserving fragments and trailing sentence punctuation.
func RedactURLs(text string) string {
	return authURLPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := authURLPattern.FindStringSubmatch(match)
		if len(parts) != 4 || parts[3] == "" {
			return match
		}
		query := strings.TrimPrefix(parts[3], "?")
		fragment := ""
		if i := strings.IndexByte(query, '#'); i >= 0 {
			query, fragment = query[:i], query[i:]
		}
		suffix := ""
		for len(query) > 0 && strings.ContainsRune(".,;:!?)]}", rune(query[len(query)-1])) {
			suffix, query = query[len(query)-1:]+suffix, query[:len(query)-1]
		}
		if query == "" {
			return match
		}
		path := strings.ToLower(parts[2])
		isAuthorize := path == strings.ToLower(PathAuthorize)
		pairs := strings.Split(query, "&")
		for i, pair := range pairs {
			key, _, _ := strings.Cut(pair, "=")
			if decoded, err := url.QueryUnescape(key); err == nil {
				key = decoded
			}
			if strings.EqualFold(key, "state") || strings.EqualFold(key, "token") || (!isAuthorize && strings.EqualFold(key, "code")) {
				pairs[i] = strings.SplitN(pair, "=", 2)[0] + "=[redacted]"
			}
		}
		return parts[1] + parts[2] + "?" + strings.Join(pairs, "&") + fragment + suffix
	})
}
