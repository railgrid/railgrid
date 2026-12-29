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

package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/schedulepolicy"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// VerbInvokeTimeout bounds a single scheduled add-on verb fire (token mint +
// HTTP verb request).
const VerbInvokeTimeout = verbcall.Timeout

// VerbInvokeRequest describes one scheduled add-on verb fire.
type VerbInvokeRequest struct {
	Cluster        string
	FireID         string
	ServiceAccount agentsv1alpha1.ServiceAccountReference
	Target         agentsv1alpha1.ScheduleAddonVerbTarget
}

// VerbInvokeResult summarizes the outcome of one invocation attempt.
type VerbInvokeResult struct {
	StatusCode int
	ErrorCode  string
	Message    string
	// Retryable reports whether the controller should retry this fire within
	// fireRetryWindow reusing the same Idempotency-Key.
	Retryable bool
}

// VerbInvoker executes a scheduled add-on verb request in a workspace using a
// short-lived token minted for the schedule's scoped ServiceAccount.
type VerbInvoker interface {
	Invoke(ctx context.Context, req VerbInvokeRequest) (VerbInvokeResult, error)
}

// KCPVerbInvoker invokes workspace add-on verbs through kcp's front door
// (/clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>) using
// a short-lived TokenRequest minted for the schedule's ServiceAccount.
//
// It strips the add-on's own credentials via rest.AnonymousClientConfig so verb
// calls never run with the add-on's identity or cluster-admin privileges.
type KCPVerbInvoker struct {
	clusters virtualworkspace.Clusters
	base     *url.URL
	client   *http.Client
	// Timeout bounds each invocation; zero uses VerbInvokeTimeout.
	Timeout time.Duration
	// MintToken optionally overrides TokenRequest minting for tests.
	MintToken func(ctx context.Context, cluster, namespace, name string) (string, error)
}

// NewKCPVerbInvoker builds a KCPVerbInvoker trusting kcp as config does, with
// all credentials stripped (rest.AnonymousClientConfig).
func NewKCPVerbInvoker(clusters virtualworkspace.Clusters, config *rest.Config) (*KCPVerbInvoker, error) {
	if config == nil {
		return nil, errors.New("kcp rest config is required")
	}
	anonymous := rest.AnonymousClientConfig(config)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, fmt.Errorf("building anonymous kcp transport: %w", err)
	}
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, fmt.Errorf("parsing kcp host %q: %w", anonymous.Host, err)
	}
	if base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("kcp host %q must include scheme and host", anonymous.Host)
	}
	// The add-on's kubeconfig may address its own workspace (/clusters/...) or a
	// virtual workspace (/services/...); a scheduled fire addresses kcp's front
	// door at /clusters/<cluster>/apis/...
	for _, marker := range []string{"/services/", "/clusters/"} {
		if i := strings.Index(base.Path, marker); i >= 0 {
			base.Path = base.Path[:i]
		}
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &KCPVerbInvoker{
		clusters: clusters,
		base:     base,
		client: &http.Client{
			Transport: transport,
			// Never follow redirects that could leak the ServiceAccount bearer.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Timeout: VerbInvokeTimeout,
	}, nil
}

// Invoke mints a short-lived token for req.ServiceAccount and POSTs
// {"input": ...} with Idempotency-Key: req.FireID to the target add-on verb.
func (inv *KCPVerbInvoker) Invoke(ctx context.Context, req VerbInvokeRequest) (VerbInvokeResult, error) {
	if err := schedulepolicy.ValidateClusterName(req.Cluster); err != nil {
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    err.Error(),
			Retryable:  false,
		}, err
	}
	if err := schedulepolicy.ValidateAddonVerbTarget(&req.Target); err != nil {
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    err.Error(),
			Retryable:  false,
		}, err
	}
	saNS := strings.TrimSpace(req.ServiceAccount.Namespace)
	if saNS == "" {
		saNS = workloadidentity.Namespace
	}
	saName := strings.TrimSpace(req.ServiceAccount.Name)
	if err := schedulepolicy.ValidateServiceAccount(saNS, saName); err != nil {
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    err.Error(),
			Retryable:  false,
		}, err
	}

	inputRaw := json.RawMessage("{}")
	if req.Target.Input != nil {
		if trimmed := bytes.TrimSpace(req.Target.Input.Raw); len(trimmed) > 0 {
			if !json.Valid(trimmed) {
				err := errors.New("spec.addonVerb.input must be valid JSON")
				return VerbInvokeResult{
					StatusCode: http.StatusBadRequest,
					ErrorCode:  agentsv1alpha1.ReasonBadRequest,
					Message:    err.Error(),
					Retryable:  false,
				}, err
			}
			inputRaw = json.RawMessage(trimmed)
		}
	}
	body, err := json.Marshal(struct {
		Input json.RawMessage `json:"input"`
	}{Input: inputRaw})
	if err != nil {
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    "marshaling verb input failed",
			Retryable:  false,
		}, err
	}

	timeout := inv.Timeout
	if timeout <= 0 {
		timeout = VerbInvokeTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bearer, err := inv.mintToken(callCtx, req.Cluster, saNS, saName)
	if err != nil {
		return classifyMintError(err, saNS, saName), err
	}

	version := schedulepolicy.EffectiveAddonVerbVersion(&req.Target)
	u := *inv.base
	u.Path = inv.base.Path + "/clusters/" + url.PathEscape(req.Cluster) +
		"/apis/" + req.Target.Group + "/" + version + "/" +
		req.Target.Resource + "/" + req.Target.Name + "/" + req.Target.Verb
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    err.Error(),
			Retryable:  false,
		}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+bearer)
	if req.FireID != "" {
		httpReq.Header.Set("Idempotency-Key", req.FireID)
	}

	resp, err := inv.client.Do(httpReq)
	if err != nil {
		safeErr := redact.Transport(err)
		cause := safeErr
		var ue *url.Error
		if errors.As(err, &ue) && ue.Err != nil {
			cause = ue.Err
		}
		msg := fmt.Sprintf("POST %s/%s/%s/%s: %v", req.Target.Group, req.Target.Resource, req.Target.Name, req.Target.Verb, cause)
		return VerbInvokeResult{
			StatusCode: 0,
			Message:    msg,
			Retryable:  true,
		}, fmt.Errorf("POST %s/%s/%s/%s: %w", req.Target.Group, req.Target.Resource, req.Target.Name, req.Target.Verb, safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, verbcall.MaxResponseBytes+1))
	if err != nil {
		msg := fmt.Sprintf("%s: reading response: %v", req.Target.Verb, err)
		return VerbInvokeResult{
			StatusCode: resp.StatusCode,
			Message:    msg,
			Retryable:  true,
		}, errors.New(msg)
	}
	if len(payload) > verbcall.MaxResponseBytes {
		msg := fmt.Sprintf("%s: response exceeds %d bytes", req.Target.Verb, verbcall.MaxResponseBytes)
		return VerbInvokeResult{
			StatusCode: resp.StatusCode,
			Message:    msg,
			Retryable:  resp.StatusCode >= 500,
		}, errors.New(msg)
	}

	return classifyHTTPResponse(req.Target.Verb, resp.StatusCode, payload)
}

func (inv *KCPVerbInvoker) mintToken(ctx context.Context, clusterName, namespace, name string) (string, error) {
	if inv.MintToken != nil {
		return inv.MintToken(ctx, clusterName, namespace, name)
	}
	if inv.clusters == nil {
		return "", errors.New("multicluster manager is not configured for ServiceAccount TokenRequest")
	}
	ws, err := inv.clusters.GetCluster(ctx, multicluster.ClusterName(clusterName))
	if err != nil {
		return "", fmt.Errorf("resolving workspace %s: %w", clusterName, err)
	}
	if ws.GetConfig() == nil {
		return "", fmt.Errorf("workspace %s has no client config", clusterName)
	}
	// kcp's APIExport virtual workspace serves claimed serviceaccounts/token as
	// JSON only (controller-runtime sends protobuf). Use client-go's typed
	// client with explicit JSON content type, matching sdk/workloadidentity.
	cfg := rest.CopyConfig(ws.GetConfig())
	cfg.ContentType = runtime.ContentTypeJSON
	cfg.AcceptContentTypes = runtime.ContentTypeJSON
	var typed kubernetes.Interface
	if hc := ws.GetHTTPClient(); hc != nil {
		typed, err = kubernetes.NewForConfigAndClient(cfg, hc)
	} else {
		typed, err = kubernetes.NewForConfig(cfg)
	}
	if err != nil {
		return "", fmt.Errorf("creating ServiceAccount token client for workspace %s: %w", clusterName, err)
	}
	tokenReq := &authenticationv1.TokenRequest{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: authenticationv1.TokenRequestSpec{
			ExpirationSeconds: ptr.To(int64(workloadidentity.TokenTTL / time.Second)),
		},
	}
	issued, err := typed.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name, tokenReq, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("minting token for ServiceAccount %s/%s in %s: %w", namespace, name, clusterName, redact.Transport(err))
	}
	if issued.Status.Token == "" {
		return "", fmt.Errorf("minting token for ServiceAccount %s/%s in %s: kcp issued an empty token", namespace, name, clusterName)
	}
	return issued.Status.Token, nil
}

func classifyMintError(err error, namespace, name string) VerbInvokeResult {
	switch {
	case apierrors.IsForbidden(err):
		return VerbInvokeResult{
			StatusCode: http.StatusForbidden,
			ErrorCode:  agentsv1alpha1.ReasonForbidden,
			Message:    err.Error(),
			Retryable:  false,
		}
	case apierrors.IsUnauthorized(err):
		return VerbInvokeResult{
			StatusCode: http.StatusUnauthorized,
			ErrorCode:  agentsv1alpha1.ReasonUnauthorized,
			Message:    err.Error(),
			Retryable:  false,
		}
	case apierrors.IsNotFound(err):
		return VerbInvokeResult{
			StatusCode: http.StatusNotFound,
			ErrorCode:  agentsv1alpha1.ReasonNotFound,
			Message: fmt.Sprintf("ServiceAccount %s/%s not found (must exist in %s and carry label %s=%s)",
				namespace, name, namespace, workloadidentity.OwnerLabel, agentsv1alpha1.Owner),
			Retryable: false,
		}
	case apierrors.IsBadRequest(err) || apierrors.IsInvalid(err):
		return VerbInvokeResult{
			StatusCode: http.StatusBadRequest,
			ErrorCode:  agentsv1alpha1.ReasonBadRequest,
			Message:    err.Error(),
			Retryable:  false,
		}
	default:
		status := 0
		var statusErr apierrors.APIStatus
		if errors.As(err, &statusErr) {
			status = int(statusErr.Status().Code)
		}
		return VerbInvokeResult{
			StatusCode: status,
			Message:    err.Error(),
			Retryable:  true,
		}
	}
}

func classifyHTTPResponse(verb string, statusCode int, payload []byte) (VerbInvokeResult, error) {
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *verbcall.Error `json:"error"`
	}
	hasEnvelope := len(bytes.TrimSpace(payload)) > 0 && json.Unmarshal(payload, &envelope) == nil

	if statusCode >= 200 && statusCode < 300 {
		if hasEnvelope && envelope.Error != nil && envelope.Error.Code != "" {
			msg := formatVerbMessage(verb, statusCode, envelope.Error.Code, envelope.Error.Message)
			return VerbInvokeResult{
				StatusCode: statusCode,
				ErrorCode:  envelope.Error.Code,
				Message:    msg,
				Retryable:  envelope.Error.Retryable,
			}, errors.New(msg)
		}
		return VerbInvokeResult{
			StatusCode: statusCode,
			Message:    fmt.Sprintf("HTTP %d", statusCode),
		}, nil
	}

	var errorCode, detail string
	explicitRetryable := false
	if hasEnvelope && envelope.Error != nil && (envelope.Error.Code != "" || envelope.Error.Message != "") {
		errorCode = envelope.Error.Code
		detail = envelope.Error.Message
		explicitRetryable = envelope.Error.Retryable
	} else if len(bytes.TrimSpace(payload)) > 0 {
		// kcp itself returns Kubernetes metav1.Status for 401/403 RBAC denials,
		// 404 NotFound, 429 TooManyRequests, and 503 ServiceUnavailable.
		var k8sStatus metav1.Status
		if json.Unmarshal(payload, &k8sStatus) == nil && (k8sStatus.Status == metav1.StatusFailure || k8sStatus.Reason != "") {
			errorCode = string(k8sStatus.Reason)
			detail = k8sStatus.Message
		}
	}

	retryable := false
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		retryable = false
	case explicitRetryable:
		retryable = true
	case statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooManyRequests || statusCode >= 500:
		retryable = true
	default:
		retryable = false
	}

	msg := formatVerbMessage(verb, statusCode, errorCode, detail)
	return VerbInvokeResult{
		StatusCode: statusCode,
		ErrorCode:  errorCode,
		Message:    msg,
		Retryable:  retryable,
	}, errors.New(msg)
}

func formatVerbMessage(verb string, statusCode int, code, detail string) string {
	code = strings.TrimSpace(code)
	detail = strings.TrimSpace(detail)
	switch {
	case code != "" && detail != "":
		return fmt.Sprintf("%s: HTTP %d (%s): %s", verb, statusCode, code, detail)
	case detail != "":
		return fmt.Sprintf("%s: HTTP %d: %s", verb, statusCode, detail)
	case code != "":
		return fmt.Sprintf("%s: HTTP %d (%s)", verb, statusCode, code)
	default:
		if text := http.StatusText(statusCode); text != "" {
			return fmt.Sprintf("%s: HTTP %d %s", verb, statusCode, text)
		}
		return fmt.Sprintf("%s: HTTP %d", verb, statusCode)
	}
}
