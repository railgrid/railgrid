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

package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const (
	// DefaultVerbTimeout bounds plain-JSON verb calls that do not wait inline.
	DefaultVerbTimeout = 30 * time.Second
	// MaxStartRunWaitSeconds matches the agents add-on's inline wait cap (120s).
	MaxStartRunWaitSeconds = 120
	// MaxResponseBytes bounds the answer read from a verb endpoint.
	MaxResponseBytes = 4 << 20
)

// Client reads agents.ai.railgrid.ai resources and invokes agents' plain-JSON
// verbs against a single workspace.
type Client struct {
	config  *rest.Config
	dyn     dynamic.Interface
	timeout time.Duration
}

// New builds a Client from a workspace REST configuration.
func New(config *rest.Config) (*Client, error) {
	if config == nil {
		return nil, errors.New("agents: no client config")
	}
	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("agents: %w", err)
	}
	return &Client{config: rest.CopyConfig(config), dyn: dyn, timeout: DefaultVerbTimeout}, nil
}

// NewWithDynamic builds a Client reusing dyn for resource reads and config for
// verb calls.
func NewWithDynamic(config *rest.Config, dyn dynamic.Interface) (*Client, error) {
	if config == nil {
		return nil, errors.New("agents: no client config")
	}
	if dyn == nil {
		return nil, errors.New("agents: no dynamic client")
	}
	return &Client{config: rest.CopyConfig(config), dyn: dyn, timeout: DefaultVerbTimeout}, nil
}

func validateObjectName(kind, name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("agents: invalid %s name %q", kind, name)
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == '?' || r == '#' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("agents: invalid %s name %q", kind, name)
		}
	}
	return nil
}

func (c *Client) dynamic() (dynamic.Interface, error) {
	if c == nil || c.dyn == nil {
		return nil, errors.New("agents: no dynamic client")
	}
	return c.dyn, nil
}

// GetAgent reads one Agent by name.
func (c *Client) GetAgent(ctx context.Context, name string) (*AgentInfo, error) {
	if err := validateObjectName("agent", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(Agents).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("agents: get agent %s: %w", name, err)
	}
	return parseAgent(obj), nil
}

// ListAgents lists Agents matching opts.
func (c *Client) ListAgents(ctx context.Context, opts metav1.ListOptions) ([]AgentInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(Agents).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("agents: list agents: %w", err)
	}
	items := make([]AgentInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parseAgent(&list.Items[i]))
	}
	return items, nil
}

// GetRun reads one Run by name.
func (c *Client) GetRun(ctx context.Context, name string) (*RunInfo, error) {
	if err := validateObjectName("run", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(Runs).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("agents: get run %s: %w", name, err)
	}
	return parseRun(obj), nil
}

// ListRuns lists Runs matching opts.
func (c *Client) ListRuns(ctx context.Context, opts metav1.ListOptions) ([]RunInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(Runs).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("agents: list runs: %w", err)
	}
	items := make([]RunInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parseRun(&list.Items[i]))
	}
	return items, nil
}

// GetWebhook reads one Webhook by name.
func (c *Client) GetWebhook(ctx context.Context, name string) (*WebhookInfo, error) {
	if err := validateObjectName("webhook", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(Webhooks).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("agents: get webhook %s: %w", name, err)
	}
	return parseWebhook(obj), nil
}

// ListWebhooks lists Webhooks matching opts.
func (c *Client) ListWebhooks(ctx context.Context, opts metav1.ListOptions) ([]WebhookInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(Webhooks).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("agents: list webhooks: %w", err)
	}
	items := make([]WebhookInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parseWebhook(&list.Items[i]))
	}
	return items, nil
}

// StartRun invokes POST agents/{name}/run with plain JSON.
func (c *Client) StartRun(ctx context.Context, agentName string, req StartRunRequest) (*StartRunResponse, error) {
	timeout := c.baseTimeout()
	if req.Wait > 0 {
		wait := min(req.Wait, MaxStartRunWaitSeconds)
		timeout = time.Duration(wait)*time.Second + DefaultVerbTimeout
	}
	var out StartRunResponse
	if err := c.doJSON(ctx, timeout, http.MethodPost, Agents, agentName, VerbRun, nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelRun invokes POST runs/{name}/cancel with plain JSON.
func (c *Client) CancelRun(ctx context.Context, runName string) (*CancelRunResponse, error) {
	var out CancelRunResponse
	if err := c.doJSON(ctx, c.baseTimeout(), http.MethodPost, Runs, runName, VerbCancel, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTrace invokes GET runs/{name}/trace with optional after/limit query params.
func (c *Client) GetTrace(ctx context.Context, runName string, opts TraceOptions) (*TraceResponse, error) {
	q := url.Values{}
	if opts.After > 0 {
		q.Set("after", strconv.FormatInt(opts.After, 10))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	var out TraceResponse
	if err := c.doJSON(ctx, c.baseTimeout(), http.MethodGet, Runs, runName, VerbTrace, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListWebhookDeliveries invokes GET webhooks/{name}/deliveries with optional
// outcome, trigger, and limit query params.
func (c *Client) ListWebhookDeliveries(ctx context.Context, webhookName string, opts DeliveriesOptions) (*DeliveriesResponse, error) {
	q := url.Values{}
	if opts.Outcome != "" {
		q.Set("outcome", opts.Outcome)
	}
	if opts.Trigger != "" {
		q.Set("trigger", opts.Trigger)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	var out DeliveriesResponse
	if err := c.doJSON(ctx, c.baseTimeout(), http.MethodGet, Webhooks, webhookName, VerbDeliveries, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) baseTimeout() time.Duration {
	if c != nil && c.timeout > 0 {
		return c.timeout
	}
	return DefaultVerbTimeout
}

// doJSON sends a plain-JSON verb request via verbcall.Do and decodes either a
// 2xx JSON response into out or a Kubernetes Status error into *StatusError.
// Neither request nor raw non-Status response body is included in errors.
func (c *Client) doJSON(ctx context.Context, timeout time.Duration, method string, gvr schema.GroupVersionResource, name, verb string, query url.Values, body, out any) error {
	if c == nil || c.config == nil {
		return fmt.Errorf("%s: no client config", verb)
	}
	req := verbcall.Request{
		Method: method,
		Query:  query,
		Header: http.Header{"Accept": {"application/json"}},
	}
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s: encode request", verb)
		}
		req.Body = bytes.NewReader(data)
		req.ContentType = "application/json"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := verbcall.Do(ctx, c.config, gvr, name, verb, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s: reading answer: %w", verb, err)
	}
	if len(payload) > MaxResponseBytes {
		return fmt.Errorf("%s: the answer exceeds %d bytes", verb, MaxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		var st StatusError
		if err := json.Unmarshal(payload, &st); err == nil && (st.Kind == "Status" || st.Reason != "" || st.Message != "") {
			st.Verb = verb
			st.Status = resp.StatusCode
			if st.Code == 0 {
				st.Code = resp.StatusCode
			}
			return &st
		}
		return fmt.Errorf("%s: HTTP %d", verb, resp.StatusCode)
	}
	if out == nil || len(bytes.TrimSpace(payload)) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("%s: decode response", verb)
	}
	return nil
}

func parseAgent(obj *unstructured.Unstructured) *AgentInfo {
	info := &AgentInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.DisplayName, _, _ = unstructured.NestedString(obj.Object, "spec", "displayName")
	info.Description, _, _ = unstructured.NestedString(obj.Object, "spec", "description")
	info.RuntimeType, _, _ = unstructured.NestedString(obj.Object, "spec", "runtime", "type")
	info.Autonomy, _, _ = unstructured.NestedString(obj.Object, "spec", "autonomy")
	info.WorkspacePermissions, _, _ = unstructured.NestedString(obj.Object, "spec", "workspacePermissions")
	info.Harness, _, _ = unstructured.NestedString(obj.Object, "spec", "runtime", "harness", "harness")
	info.EdgeKind, _, _ = unstructured.NestedString(obj.Object, "spec", "runtime", "harness", "edgeRef", "kind")
	info.EdgeName, _, _ = unstructured.NestedString(obj.Object, "spec", "runtime", "harness", "edgeRef", "name")
	info.ObservedGeneration, _, _ = unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	info.ServiceAccountNamespace, _, _ = unstructured.NestedString(obj.Object, "status", "serviceAccount", "namespace")
	info.ServiceAccountName, _, _ = unstructured.NestedString(obj.Object, "status", "serviceAccount", "name")
	if status, reason, msg, ok := findCondition(obj, "Ready"); ok {
		info.Ready = status == "True"
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func parseRun(obj *unstructured.Unstructured) *RunInfo {
	info := &RunInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.AgentRef, _, _ = unstructured.NestedString(obj.Object, "spec", "agentRef")
	info.Trigger, _, _ = unstructured.NestedString(obj.Object, "spec", "trigger")
	info.SessionID, _, _ = unstructured.NestedString(obj.Object, "spec", "sessionID")
	info.IdempotencyKey, _, _ = unstructured.NestedString(obj.Object, "spec", "idempotencyKey")
	info.InputPreview, _, _ = unstructured.NestedString(obj.Object, "spec", "inputPreview")
	info.Phase, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	info.Message, _, _ = unstructured.NestedString(obj.Object, "status", "message")
	info.Output, _, _ = unstructured.NestedString(obj.Object, "status", "output")
	info.Delivered, _, _ = unstructured.NestedBool(obj.Object, "status", "delivered")
	if raw, ok, _ := unstructured.NestedString(obj.Object, "status", "startedAt"); ok {
		info.StartedAt = parseTimePtr(raw)
	}
	if raw, ok, _ := unstructured.NestedString(obj.Object, "status", "finishedAt"); ok {
		info.FinishedAt = parseTimePtr(raw)
	}
	info.TurnSessionID, _, _ = unstructured.NestedString(obj.Object, "status", "turn", "sessionID")
	info.TurnID, _, _ = unstructured.NestedString(obj.Object, "status", "turn", "turnID")
	info.TurnWorkspaceKey, _, _ = unstructured.NestedString(obj.Object, "status", "turn", "workspaceKey")
	info.TurnBranch, _, _ = unstructured.NestedString(obj.Object, "status", "turn", "branch")
	if m, ok, _ := unstructured.NestedMap(obj.Object, "status", "usage"); ok {
		var u RunUsage
		if decodeMap(m, &u) {
			info.Usage = &u
		}
	}
	if m, ok, _ := unstructured.NestedMap(obj.Object, "status", "result"); ok {
		var r RunResult
		if decodeMap(m, &r) {
			info.Result = &r
		}
	}
	if status, reason, _, ok := findCondition(obj, "TurnStarted"); ok {
		info.TurnStarted = status == "True"
		if reason != "" {
			info.Reason = reason
		}
	}
	if status, reason, _, ok := findCondition(obj, "Working"); ok {
		info.Working = status == "True"
		if reason != "" {
			info.Reason = reason
		}
	}
	return info
}

func parseWebhook(obj *unstructured.Unstructured) *WebhookInfo {
	info := &WebhookInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.Source, _, _ = unstructured.NestedString(obj.Object, "spec", "source")
	info.DisplayName, _, _ = unstructured.NestedString(obj.Object, "spec", "displayName")
	if v, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "deliveryRetention"); ok {
		r := int32(v)
		info.DeliveryRetention = &r
	}
	if v, ok, _ := unstructured.NestedBool(obj.Object, "spec", "recordBodies"); ok {
		b := v
		info.RecordBodies = &b
	}
	info.URL, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	if raw, ok, _ := unstructured.NestedString(obj.Object, "status", "lastReceived"); ok {
		info.LastReceived = parseTimePtr(raw)
	}
	if m, ok, _ := unstructured.NestedMap(obj.Object, "status", "lastDelivery"); ok {
		var s WebhookDeliverySummary
		if decodeMap(m, &s) {
			info.LastDelivery = &s
		}
	}
	if routes, ok, _ := unstructured.NestedSlice(obj.Object, "status", "routes"); ok {
		for _, raw := range routes {
			if m, ok := raw.(map[string]any); ok {
				if name, _ := m["name"].(string); name != "" {
					info.Routes = append(info.Routes, name)
				}
			}
		}
	}
	if status, reason, msg, ok := findCondition(obj, "Validated"); ok {
		info.Validated = status == "True"
		info.Ready = info.Validated
		info.Reason = reason
		info.Message = msg
	}
	if status, reason, msg, ok := findCondition(obj, "Ready"); ok {
		info.Ready = status == "True"
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func decodeMap(m map[string]any, dst any) bool {
	data, err := json.Marshal(m)
	if err != nil {
		return false
	}
	return json.Unmarshal(data, dst) == nil
}

func findCondition(obj *unstructured.Unstructured, condType string) (status, reason, message string, found bool) {
	conditions, ok, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !ok {
		return "", "", "", false
	}
	for _, raw := range conditions {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); t == condType {
			status, _ = m["status"].(string)
			reason, _ = m["reason"].(string)
			message, _ = m["message"].(string)
			return status, reason, message, true
		}
	}
	return "", "", "", false
}

func parseTimePtr(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil
		}
	}
	return &t
}
