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

package tools

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// RefreshingBearerTransport obtains a bearer token from Token on every request
// and sets the Authorization header on a clone of the request. It implements
// WrappedRoundTripper so client-go can unwrap the base transport.
type RefreshingBearerTransport struct {
	Base  http.RoundTripper
	Token func(context.Context) (string, error)
	// Scheme and Host, when Scheme is non-empty, restrict token minting and
	// Authorization attachment to matching origin requests.
	Scheme string
	Host   string
	// PreserveExisting skips minting when Authorization is already set.
	PreserveExisting bool
	// ErrorPrefix names the operation in mint errors; defaults to
	// "minting bearer token".
	ErrorPrefix string
}

func (t *RefreshingBearerTransport) errPrefix() string {
	if t.ErrorPrefix != "" {
		return t.ErrorPrefix
	}
	return "minting bearer token"
}

func (t *RefreshingBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	if t.Scheme != "" && (!strings.EqualFold(clone.URL.Scheme, t.Scheme) || !strings.EqualFold(clone.URL.Host, t.Host)) {
		return base.RoundTrip(clone)
	}
	if t.PreserveExisting && clone.Header.Get("Authorization") != "" {
		return base.RoundTrip(clone)
	}
	closeBody := func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	}
	prefix := t.errPrefix()
	if t.Token == nil {
		closeBody()
		return nil, fmt.Errorf("%s: no token minter configured", prefix)
	}
	tok, err := t.Token(req.Context())
	if err != nil {
		closeBody()
		return nil, fmt.Errorf("%s: %w", prefix, err)
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		closeBody()
		return nil, fmt.Errorf("%s: empty token", prefix)
	}
	clone.Header.Set("Authorization", "Bearer "+tok)
	return base.RoundTrip(clone)
}

func (t *RefreshingBearerTransport) WrappedRoundTripper() http.RoundTripper {
	return t.Base
}
