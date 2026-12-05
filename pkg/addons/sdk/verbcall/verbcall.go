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

// Package verbcall calls a verb of another add-on, as the calling add-on,
// in a workspace that bound both.
//
// The add-on that serves the verb publishes it as a custom subresource
// "<resource>/<verb>" of its APIExport; the calling add-on claims that
// coordinate in its own (with no identityHash: install.BindRequirements writes
// it in). kcp then serves the verb in the calling add-on's export virtual
// workspace, for every workspace that accepted the claim, and forwards it to
// the serving add-on like any caller's. So the call is an ordinary request on
// the workspace's client config the add-on's multicluster manager hands out
// (cluster.Cluster.GetConfig): its export's virtual workspace, addressed at
// the workspace, authenticated as the add-on.
//
// The body is the verb wire every add-on speaks: a POST of {"input": …},
// answered with an envelope carrying exactly one of result or error (Call). A
// verb that answers with what is behind it, a stream or a proxied page, is
// sent and answered as it is (Do).
package verbcall

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const (
	// Timeout bounds one call.
	Timeout = 30 * time.Second
	// MaxResponseBytes bounds the answer read.
	MaxResponseBytes = 1 << 20
)

// Error is the error member of the answer: what the serving add-on said went
// wrong.
type Error struct {
	Verb      string
	Status    int
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s: %s", e.Verb, e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Verb, e.Code)
}

// Request is a verb that does not speak the envelope: one that answers with
// what something behind it answered, a stream or a proxied page (the
// infrastructure add-on's runtime verbs). It is sent as it is.
type Request struct {
	// Method is the HTTP method; empty is GET.
	Method string
	// Query is the verb's query string (?component=, say).
	Query url.Values
	// Body is sent as it is, with ContentType.
	Body        io.Reader
	ContentType string
	// Header is sent too (an Idempotency-Key, say). It never carries the
	// credential, which config does.
	Header http.Header
}

// Do sends req to verb on the object name of gvr, in the workspace config
// addresses, and returns the answer as the serving add-on gave it: any
// status, any body. Nothing bounds it but ctx, so a stream lasts as long as
// the caller reads it. The caller closes the body.
func Do(ctx context.Context, config *rest.Config, gvr schema.GroupVersionResource, name, verb string, req Request) (*http.Response, error) {
	client, endpoint, err := address(config, gvr, name, verb)
	if err != nil {
		return nil, err
	}
	if len(req.Query) > 0 {
		endpoint += "?" + req.Query.Encode()
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint, req.Body)
	if err != nil {
		return nil, err
	}
	for key, values := range req.Header {
		if http.CanonicalHeaderKey(key) == "Authorization" {
			continue
		}
		httpReq.Header[http.CanonicalHeaderKey(key)] = values
	}
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", verb, err)
	}
	return resp, nil
}

// address is the client and the URL of verb on the object name of gvr.
func address(config *rest.Config, gvr schema.GroupVersionResource, name, verb string) (*http.Client, string, error) {
	if config == nil {
		return nil, "", fmt.Errorf("%s: no client config", verb)
	}
	client, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", verb, err)
	}
	endpoint := strings.TrimSuffix(config.Host, "/") + "/apis/" + gvr.Group + "/" + gvr.Version + "/" +
		gvr.Resource + "/" + url.PathEscape(name) + "/" + verb
	return client, endpoint, nil
}

// Call POSTs input to verb on the object name of gvr, in the workspace config
// addresses, and decodes the result into out (nil discards it). Neither body
// is ever put into an error: a credential may be in either.
func Call(ctx context.Context, config *rest.Config, gvr schema.GroupVersionResource, name, verb string, input, out any) error {
	client, endpoint, err := address(config, gvr, name, verb)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	if len(payload) > MaxResponseBytes {
		return fmt.Errorf("%s: the answer exceeds %d bytes", verb, MaxResponseBytes)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *Error          `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fmt.Errorf("%s: HTTP %d with an answer that is not an envelope", verb, resp.StatusCode)
	}
	if envelope.Error != nil && envelope.Error.Code != "" {
		envelope.Error.Verb, envelope.Error.Status = verb, resp.StatusCode
		return envelope.Error
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", verb, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		return fmt.Errorf("%s: the result is not what was expected", verb)
	}
	return nil
}
