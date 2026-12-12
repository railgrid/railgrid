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

package development

// The development sandbox is served by the infrastructure add-on: the verbs
// on its Instance (instances/{sync,restart,log,process}) reach the runtime,
// which only infrastructure has a credential for. The add-on calls them as
// itself, through its own export's virtual workspace, on the claims its
// export makes on them (sdk/verbcall). They answer with what the sandbox's
// development agent answered, not with an envelope.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// The infrastructure verbs the sandbox is driven through.
const (
	verbSync    = "sync"
	verbRestart = "restart"
	verbLog     = "log"
	verbProcess = "process"
	verbExec    = "exec"
)

const (
	// callTimeout bounds a control call.
	callTimeout = 30 * time.Second
	// execCallTimeout bounds a synchronous development-exec call so it outlasts
	// infrastructure's execRunMaxWait (90s) and lets long runs return a pollable
	// running state cleanly.
	execCallTimeout = 105 * time.Second
	// maxResponseBytes bounds a control call's answer: sized like the
	// development agent's own sync body bound. A larger answer is an error,
	// never a truncated body.
	maxResponseBytes = 96 << 20
)

// instancesGVR is the resource the sandbox's verbs are on.
var instancesGVR = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}

// ref is one Instance, or one component of it.
type ref struct {
	Name      string
	Component string
}

func (r ref) request(method string, body []byte) verbcall.Request {
	req := verbcall.Request{Method: method}
	if r.Component != "" {
		req.Query = url.Values{"component": {r.Component}}
	}
	if body != nil {
		req.Body, req.ContentType = bytes.NewReader(body), "application/json"
	}
	return req
}

// sandbox calls the infrastructure verbs in one workspace.
type sandbox struct {
	config *rest.Config
}

// post sends a control verb and returns the sandbox's answer and status,
// bounded by timeout (0 is callTimeout) and maxResponseBytes.
func (rt sandbox) post(ctx context.Context, target ref, verb string, payload []byte, timeout time.Duration) ([]byte, int, error) {
	return rt.postWithHeaders(ctx, target, verb, payload, nil, timeout)
}

// postWithHeaders sends a control verb with optional headers and returns the
// sandbox's answer and status, bounded by timeout (0 is callTimeout) and
// maxResponseBytes.
func (rt sandbox) postWithHeaders(ctx context.Context, target ref, verb string, payload []byte, headers http.Header, timeout time.Duration) ([]byte, int, error) {
	if timeout <= 0 {
		timeout = callTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req := target.request(http.MethodPost, payload)
	req.Header = headers
	return rt.read(ctx, target, verb, req, maxResponseBytes)
}

// get sends a GET verb and returns at most maxBytes of its answer.
func (rt sandbox) get(ctx context.Context, target ref, verb string, maxBytes int64) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return rt.read(ctx, target, verb, target.request(http.MethodGet, nil), maxBytes)
}

func (rt sandbox) read(ctx context.Context, target ref, verb string, req verbcall.Request, maxBytes int64) ([]byte, int, error) {
	if strings.TrimSpace(target.Name) == "" {
		return nil, 0, fmt.Errorf("development target is incomplete: the project's development binding names no instance")
	}
	resp, err := verbcall.Do(ctx, rt.config, instancesGVR, target.Name, verb, req)
	if err != nil {
		return nil, 0, fmt.Errorf("development data plane %s: %w", verb, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("development data plane %s: response exceeds %d bytes", verb, maxBytes)
	}
	return body, resp.StatusCode, nil
}

// stream copies a GET verb's answer to w as it arrives, status and content
// type included, for as long as the caller keeps the request open.
func (rt sandbox) stream(ctx context.Context, target ref, verb string, w http.ResponseWriter) error {
	resp, err := verbcall.Do(ctx, rt.config, instancesGVR, target.Name, verb, target.request(http.MethodGet, nil))
	if err != nil {
		return fmt.Errorf("development data plane %s: %w", verb, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return nil
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			// The stream ended, or the caller left: either way the answer
			// is already on its way and nothing more can be said.
			return nil
		}
	}
}
