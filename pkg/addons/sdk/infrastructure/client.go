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

package infrastructure

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const (
	defaultRetryAttempts    = 5
	defaultRetryInitial     = 250 * time.Millisecond
	defaultRetryMax         = 2 * time.Second
	defaultRequestTimeout   = 30 * time.Second
	defaultSyncTimeout      = 60 * time.Second
	defaultExecRunTimeout   = 115 * time.Second // outlasts infrastructure's 90s synchronous wait budget
	defaultExecPollInitial  = 250 * time.Millisecond
	defaultExecPollMax      = 1 * time.Second
	defaultMaxResponseBytes = 4 << 20
	maxErrorBodyBytes       = 512
	defaultPollInterval     = 1 * time.Second
)

// Client is a typed client for the infrastructure add-on's resources and
// data-plane verbs within one workspace.
type Client struct {
	config *rest.Config
	dyn    dynamic.Interface

	mu        sync.Mutex
	revisions map[string]uint64

	retryAttempts    int
	retryInitial     time.Duration
	retryMax         time.Duration
	requestTimeout   time.Duration
	syncTimeout      time.Duration
	execRunTimeout   time.Duration
	execPollInitial  time.Duration
	execPollMax      time.Duration
	maxResponseBytes int64
}

// New builds a Client using config for both dynamic resource calls and
// data-plane verb calls.
func New(config *rest.Config) (*Client, error) {
	if config == nil {
		return nil, errors.New("infrastructure client: no client configuration")
	}
	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("infrastructure client: build dynamic client: %w", err)
	}
	return NewWithDynamic(config, dyn)
}

// NewWithDynamic builds a Client using dyn for Templates/Instances resource
// calls and config for data-plane verb calls.
func NewWithDynamic(config *rest.Config, dyn dynamic.Interface) (*Client, error) {
	if config == nil {
		return nil, errors.New("infrastructure client: no client configuration")
	}
	if dyn == nil {
		return nil, errors.New("infrastructure client: no dynamic client")
	}
	return &Client{
		config:           rest.CopyConfig(config),
		dyn:              dyn,
		revisions:        make(map[string]uint64),
		retryAttempts:    defaultRetryAttempts,
		retryInitial:     defaultRetryInitial,
		retryMax:         defaultRetryMax,
		requestTimeout:   defaultRequestTimeout,
		syncTimeout:      defaultSyncTimeout,
		execRunTimeout:   defaultExecRunTimeout,
		execPollInitial:  defaultExecPollInitial,
		execPollMax:      defaultExecPollMax,
		maxResponseBytes: defaultMaxResponseBytes,
	}, nil
}

// GetTemplate fetches a catalog Template by name.
func (c *Client) GetTemplate(ctx context.Context, name string) (TemplateInfo, error) {
	if err := validateName("template", name); err != nil {
		return TemplateInfo{}, err
	}
	obj, err := c.dyn.Resource(Templates).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return TemplateInfo{}, fmt.Errorf("get template %q: %w", name, err)
	}
	return parseTemplateInfo(obj), nil
}

// ListTemplates lists all catalog Templates visible in the workspace.
func (c *Client) ListTemplates(ctx context.Context) ([]TemplateInfo, error) {
	list, err := c.dyn.Resource(Templates).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	out := make([]TemplateInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, parseTemplateInfo(&list.Items[i]))
	}
	return out, nil
}

// GetInstance fetches an Instance by name.
func (c *Client) GetInstance(ctx context.Context, name string) (InstanceInfo, error) {
	if err := validateName("instance", name); err != nil {
		return InstanceInfo{}, err
	}
	obj, err := c.dyn.Resource(Instances).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return InstanceInfo{}, fmt.Errorf("get instance %q: %w", name, err)
	}
	return parseInstanceInfo(obj), nil
}

// ListInstances lists all Instances in the workspace.
func (c *Client) ListInstances(ctx context.Context) ([]InstanceInfo, error) {
	list, err := c.dyn.Resource(Instances).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list instances: %w", err)
	}
	out := make([]InstanceInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, parseInstanceInfo(&list.Items[i]))
	}
	return out, nil
}

// CreateInstance creates a new Instance object from input.
func (c *Client) CreateInstance(ctx context.Context, input CreateInstanceInput) (InstanceInfo, error) {
	if err := validateName("instance", input.Name); err != nil {
		return InstanceInfo{}, err
	}
	if strings.TrimSpace(input.Template) == "" {
		return InstanceInfo{}, errors.New("create instance: template is required")
	}
	spec := map[string]any{
		"template": strings.TrimSpace(input.Template),
	}
	if input.Values != nil {
		spec["values"] = input.Values
	}
	if input.Lifecycle != nil {
		lifecycle := map[string]any{}
		if input.Lifecycle.IdleTimeoutSeconds != 0 {
			lifecycle["idleTimeoutSeconds"] = input.Lifecycle.IdleTimeoutSeconds
		}
		if input.Lifecycle.MaxLifetimeSeconds != 0 {
			lifecycle["maxLifetimeSeconds"] = input.Lifecycle.MaxLifetimeSeconds
		}
		if len(lifecycle) > 0 {
			spec["lifecycle"] = lifecycle
		}
	}
	obj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": Group + "/" + Version,
			"kind":       "Instance",
			"metadata": map[string]any{
				"name": input.Name,
			},
			"spec": spec,
		},
	}
	if len(input.Labels) > 0 {
		obj.SetLabels(copyStringMap(input.Labels))
	}
	if len(input.Annotations) > 0 {
		obj.SetAnnotations(copyStringMap(input.Annotations))
	}
	created, err := c.dyn.Resource(Instances).Create(ctx, obj, metav1.CreateOptions{})
	if err != nil {
		return InstanceInfo{}, fmt.Errorf("create instance %q: %w", input.Name, err)
	}
	return parseInstanceInfo(created), nil
}

// DeleteInstance deletes an Instance by name. Missing instances (404) are
// treated as already deleted.
func (c *Client) DeleteInstance(ctx context.Context, name string) error {
	if err := validateName("instance", name); err != nil {
		return err
	}
	err := c.dyn.Resource(Instances).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete instance %q: %w", name, err)
	}
	return nil
}

// WaitReady polls GetInstance until the Instance reports Ready for the current
// generation (and networkPhase=="runtime" for universal-coding-sandbox), fails,
// starts deleting, or ctx ends.
func (c *Client) WaitReady(ctx context.Context, name string, pollInterval time.Duration) (InstanceInfo, error) {
	if err := validateName("instance", name); err != nil {
		return InstanceInfo{}, err
	}
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	for {
		info, err := c.GetInstance(ctx, name)
		if err != nil {
			return InstanceInfo{}, err
		}
		if info.Deleting {
			return info, fmt.Errorf("instance %q is deleting", name)
		}
		if info.Ready && info.ObservedCurrent && info.Phase == "Ready" &&
			(info.Template != TemplateUniversalCodingSandbox || info.NetworkPhase == "runtime") {
			return info, nil
		}
		if info.Phase == "Failed" && (info.ObservedCurrent || info.Generation == 0) {
			detail := info.Message
			if detail == "" {
				detail = info.Reason
			}
			if detail != "" {
				return info, fmt.Errorf("instance %q failed: %s", name, detail)
			}
			return info, fmt.Errorf("instance %q failed", name)
		}
		if err := sleepContext(ctx, pollInterval); err != nil {
			return info, fmt.Errorf("wait for instance %q ready: %w", name, err)
		}
	}
}

// Sync posts a workspace sync request to the component /sync verb. It
// auto-populates a monotonic SourceRevision and SourceDigest when omitted and
// retries transient cold-boot 502/503/504 responses with bounded backoff.
//
// When SourceRevision is omitted on a cold client (no revision recorded yet),
// Sync first seeds the revision floor from the component's /process status
// endpoint (ignoring 404 or empty status). If Sync still returns HTTP 409 for
// an auto-assigned revision, it performs one bounded resync by reading the
// current applied revision and retrying with max(current+1, next).
func (c *Client) Sync(ctx context.Context, instance, component string, req SyncRequest) (SyncResult, error) {
	if err := validateTarget(instance, component); err != nil {
		return SyncResult{}, err
	}
	autoRevision := req.SourceRevision == 0
	if autoRevision {
		if c.currentRevision(instance, component) == 0 {
			if rev, ok := c.fetchAppliedRevision(ctx, instance, component); ok && rev > 0 {
				c.recordRevision(instance, component, rev)
			}
		}
		req.SourceRevision = c.nextRevision(instance, component)
	} else {
		c.recordRevision(instance, component, req.SourceRevision)
	}
	if strings.TrimSpace(req.SourceDigest) == "" && strings.TrimSpace(req.ExplicitSourceDigest) == "" {
		req.SourceDigest = ComputeSyncDigest(req.Files)
	}
	var out SyncResult
	err := c.doJSONWithRetry(ctx, instance, component, VerbSync, req, nil, c.syncTimeout, &out)
	if err != nil {
		var httpErr *HTTPError
		if autoRevision && errors.As(err, &httpErr) && httpErr.Status == http.StatusConflict {
			if rev, ok := c.fetchAppliedRevision(ctx, instance, component); ok && rev > 0 {
				c.recordRevision(instance, component, rev)
				req.SourceRevision = c.nextRevision(instance, component)
				out = SyncResult{}
				err = c.doJSONWithRetry(ctx, instance, component, VerbSync, req, nil, c.syncTimeout, &out)
			}
		}
		if err != nil {
			return SyncResult{}, err
		}
	}
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, nil
}

// ExecStart starts an asynchronous exec session on the component /exec verb.
func (c *Client) ExecStart(ctx context.Context, instance, component string, req ExecRequest) (ExecResult, error) {
	if err := validateTarget(instance, component); err != nil {
		return ExecResult{}, err
	}
	req.Action = ExecActionStart
	if req.RequestID == "" {
		key, err := newRequestID()
		if err != nil {
			return ExecResult{}, err
		}
		req.RequestID = key
	}
	headers := http.Header{"Idempotency-Key": {req.RequestID}}
	var out ExecResult
	err := c.doJSON(ctx, instance, component, VerbExec, req, headers, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// ExecPoll polls an existing exec session by sessionID.
func (c *Client) ExecPoll(ctx context.Context, instance, component, sessionID string) (ExecResult, error) {
	if err := validateTarget(instance, component); err != nil {
		return ExecResult{}, err
	}
	if strings.TrimSpace(sessionID) == "" {
		return ExecResult{}, errors.New("exec poll: sessionID is required")
	}
	req := ExecRequest{
		Action:    ExecActionPoll,
		SessionID: sessionID,
	}
	var out ExecResult
	err := c.doJSON(ctx, instance, component, VerbExec, req, nil, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// ExecCancel cancels an exec session by sessionID or requestID.
func (c *Client) ExecCancel(ctx context.Context, instance, component, sessionID, requestID string) (ExecResult, error) {
	if err := validateTarget(instance, component); err != nil {
		return ExecResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" && requestID == "" {
		return ExecResult{}, errors.New("exec cancel: sessionID or requestID is required")
	}
	req := ExecRequest{
		Action:    ExecActionCancel,
		SessionID: sessionID,
		RequestID: requestID,
	}
	var headers http.Header
	if requestID != "" {
		headers = http.Header{"Idempotency-Key": {requestID}}
	}
	var out ExecResult
	err := c.doJSON(ctx, instance, component, VerbExec, req, headers, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// ExecRun runs a command synchronously via the component /exec verb. It
// retries transient cold-boot 502/503/504 responses before execution starts
// (reusing the same Idempotency-Key), uses an HTTP timeout that outlasts
// infrastructure's 90s synchronous wait budget, and automatically continues
// polling via ExecPoll when run returns a non-terminal state with a sessionID.
//
// Cancelling ctx stops local waiting without cancelling the remote command.
// Call ExecCancel explicitly with the returned SessionID or RequestID if
// remote cancellation is desired.
func (c *Client) ExecRun(ctx context.Context, instance, component string, req ExecRequest) (ExecResult, error) {
	if err := validateTarget(instance, component); err != nil {
		return ExecResult{}, err
	}
	req.Action = ExecActionRun
	if req.RequestID == "" {
		key, err := newRequestID()
		if err != nil {
			return ExecResult{}, err
		}
		req.RequestID = key
	}
	headers := http.Header{"Idempotency-Key": {req.RequestID}}
	var result ExecResult
	if err := c.doJSONWithRetry(ctx, instance, component, VerbExec, req, headers, c.execRunTimeout, &result); err != nil {
		return ExecResult{RequestID: req.RequestID}, err
	}
	if result.RequestID == "" {
		result.RequestID = req.RequestID
	}
	if result.SourceRevision > 0 {
		c.recordRevision(instance, component, result.SourceRevision)
	}
	if IsTerminalExecState(result.State) {
		return result, nil
	}
	if result.SessionID == "" {
		return result, fmt.Errorf("exec run: non-terminal state %q without sessionID", result.State)
	}
	sessionID := result.SessionID
	delay := c.execPollInitial
	for {
		if err := sleepContext(ctx, delay); err != nil {
			return result, fmt.Errorf("exec poll session %s: %w", sessionID, err)
		}
		var polled ExecResult
		pollReq := ExecRequest{
			Action:    ExecActionPoll,
			SessionID: sessionID,
			RequestID: req.RequestID,
		}
		if err := c.doJSONWithRetry(ctx, instance, component, VerbExec, pollReq, nil, c.requestTimeout, &polled); err != nil {
			return result, fmt.Errorf("exec poll session %s: %w", sessionID, err)
		}
		if polled.SessionID == "" {
			polled.SessionID = sessionID
		}
		if polled.RequestID == "" {
			polled.RequestID = req.RequestID
		}
		if polled.SourceRevision > 0 {
			c.recordRevision(instance, component, polled.SourceRevision)
		}
		result = polled
		if IsTerminalExecState(result.State) {
			return result, nil
		}
		delay = min(delay*2, c.execPollMax)
	}
}

// WorkspaceList calls the component /workspace/list verb.
func (c *Client) WorkspaceList(ctx context.Context, instance, component string, req WorkspaceListRequest) (WorkspaceListResponse, error) {
	if err := validateTarget(instance, component); err != nil {
		return WorkspaceListResponse{}, err
	}
	var out WorkspaceListResponse
	err := c.doJSON(ctx, instance, component, VerbWorkspace+"/list", req, nil, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// WorkspaceRead calls the component /workspace/read verb.
func (c *Client) WorkspaceRead(ctx context.Context, instance, component string, req WorkspaceReadRequest) (WorkspaceReadResponse, error) {
	if err := validateTarget(instance, component); err != nil {
		return WorkspaceReadResponse{}, err
	}
	var out WorkspaceReadResponse
	err := c.doJSON(ctx, instance, component, VerbWorkspace+"/read", req, nil, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// WorkspaceMutate calls the component /workspace/mutate verb.
func (c *Client) WorkspaceMutate(ctx context.Context, instance, component string, req WorkspaceMutateRequest) (WorkspaceMutateResponse, error) {
	if err := validateTarget(instance, component); err != nil {
		return WorkspaceMutateResponse{}, err
	}
	var out WorkspaceMutateResponse
	err := c.doJSON(ctx, instance, component, VerbWorkspace+"/mutate", req, nil, c.requestTimeout, &out)
	if out.SourceRevision > 0 {
		c.recordRevision(instance, component, out.SourceRevision)
	}
	return out, err
}

// RuntimeStatus reads the Instance-level runtime-status verb (served from
// status by the infrastructure add-on).
func (c *Client) RuntimeStatus(ctx context.Context, instance string) (map[string]any, error) {
	if err := validateName("instance", instance); err != nil {
		return nil, err
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
		defer cancel()
	}
	resp, err := verbcall.Do(reqCtx, c.config, Instances, instance, VerbRuntimeStatus, verbcall.Request{
		Method: http.MethodGet,
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read response: %w", VerbRuntimeStatus, err)
	}
	if int64(len(body)) > c.maxResponseBytes {
		return nil, fmt.Errorf("%s: response exceeds %d bytes", VerbRuntimeStatus, c.maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Verb: VerbRuntimeStatus, Status: resp.StatusCode, Message: truncateErrorMessage(body)}
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%s: decode response: %w", VerbRuntimeStatus, err)
	}
	return out, nil
}

func (c *Client) doJSONWithRetry(ctx context.Context, instance, component, verb string, input any, headers http.Header, timeout time.Duration, out any) error {
	attempts := c.retryAttempts
	if attempts < 1 {
		attempts = 1
	}
	delay := c.retryInitial
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, delay); err != nil {
				return err
			}
			delay = min(delay*2, c.retryMax)
		}
		err := c.doJSON(ctx, instance, component, verb, input, headers, timeout, out)
		if err == nil {
			return nil
		}
		lastErr = err
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || !isTransientGatewayStatus(httpErr.Status) {
			return err
		}
	}
	return lastErr
}

func (c *Client) doJSON(ctx context.Context, instance, component, verb string, input any, headers http.Header, timeout time.Duration, out any) error {
	payload, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("%s: encode request: %w", verb, err)
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	hdr := http.Header{"Accept": {"application/json"}}
	for key, values := range headers {
		canonical := http.CanonicalHeaderKey(key)
		if canonical == "Authorization" {
			continue
		}
		hdr[canonical] = append([]string(nil), values...)
	}
	resp, err := verbcall.Do(reqCtx, c.config, Instances, instance, verb, verbcall.Request{
		Method:      http.MethodPost,
		Query:       url.Values{"component": {component}},
		Body:        bytes.NewReader(payload),
		ContentType: "application/json",
		Header:      hdr,
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", verb, err)
	}
	if int64(len(body)) > c.maxResponseBytes {
		return fmt.Errorf("%s: response exceeds %d bytes", verb, c.maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Verb: verb, Status: resp.StatusCode, Message: truncateErrorMessage(body)}
	}
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s: decode response: %w", verb, err)
	}
	return nil
}

func (c *Client) fetchAppliedRevision(ctx context.Context, instance, component string) (uint64, bool) {
	reqCtx := ctx
	var cancel context.CancelFunc
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
		defer cancel()
	}
	resp, err := verbcall.Do(reqCtx, c.config, Instances, instance, VerbProcess, verbcall.Request{
		Method: http.MethodGet,
		Query:  url.Values{"component": {component}},
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, c.maxResponseBytes))
		return 0, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil || int64(len(body)) > c.maxResponseBytes {
		return 0, false
	}
	var status struct {
		SourceRevision uint64 `json:"sourceRevision"`
	}
	if err := json.Unmarshal(body, &status); err != nil {
		return 0, false
	}
	return status.SourceRevision, status.SourceRevision > 0
}

func (c *Client) currentRevision(instance, component string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.revisions[instance+"\x00"+component]
}

func (c *Client) nextRevision(instance, component string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := instance + "\x00" + component
	next := c.revisions[key] + 1
	c.revisions[key] = next
	return next
}

func (c *Client) recordRevision(instance, component string, rev uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := instance + "\x00" + component
	if rev > c.revisions[key] {
		c.revisions[key] = rev
	}
}

func isTransientGatewayStatus(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func truncateErrorMessage(body []byte) string {
	msg := strings.TrimSpace(string(body))
	if len(msg) > maxErrorBodyBytes {
		return msg[:maxErrorBodyBytes] + "..."
	}
	return msg
}

func validateName(kind, name string) error {
	if problems := validation.IsDNS1123Subdomain(name); len(problems) > 0 {
		return fmt.Errorf("%s %q: %s", kind, name, strings.Join(problems, "; "))
	}
	return nil
}

func validateTarget(instance, component string) error {
	if err := validateName("instance", instance); err != nil {
		return err
	}
	if component == "" || component == "." || component == ".." {
		return fmt.Errorf("invalid component %q", component)
	}
	for _, r := range component {
		if r == '/' || r == '\\' || r == '?' || r == '#' || r <= 0x20 || r == 0x7f {
			return fmt.Errorf("invalid component %q", component)
		}
	}
	return nil
}

func newRequestID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate requestID: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
