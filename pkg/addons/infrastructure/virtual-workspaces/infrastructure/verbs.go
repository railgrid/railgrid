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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// instancesGVR is the one resource the verbs hang off. Every verb, on the
// Instance as a whole or on one of its components, is a kcp custom
// subresource "instances/{verb}": a component is an addressing detail of the
// same object (?component=), not a separate thing to grant.
var instancesGVR = schema.GroupVersionResource{
	Group:    infrav1alpha1.GroupName,
	Version:  infrav1alpha1.Version,
	Resource: infrav1alpha1.InstancesResource,
}

// serveVerb answers a verb on an Instance. The add-on's server has already
// authenticated the caller in the workspace and authorized the verb and get
// on the Instance there. What stays here is what only this add-on knows:
// resolving the verb against the contract of the Template the Instance
// names, confining it to the runtime namespace that Instance owns, and
// forwarding it to the runtime cluster. Callers never hold a runtime
// credential, and no caller credential reaches the runtime.
func (h *Server) serveVerb(w http.ResponseWriter, r *http.Request) {
	logger := klog.FromContext(r.Context()).WithName("infrastructure-verbs")

	route, _ := virtualworkspace.RequestFrom(r.Context())
	// caller is a label (who started an exec session), never a credential.
	caller, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	component, err := componentOf(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req := verbRequest{Request: route, Component: component}

	// The Instance, read as the add-on: the authoritative object everything
	// below is resolved from. One that is not there, in a workspace the
	// add-on does not serve, or on its way out is the same 404, which does
	// not name it.
	instance, provider, err := h.instance(r.Context(), req)
	if err != nil {
		logger.V(3).Info("verb refused", "verb", req.Verb, "component", req.Component, "instance", req.Name, "err", err)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// The pull credential is this provider's own concern, not a template's:
	// it writes a tenant Secret and touches no runtime target, so it is
	// served before the template contract is resolved.
	if req.Verb == infrav1alpha1.ImagePullCredentialVerb {
		if req.Component != "" {
			http.Error(w, "image-pull-credential addresses the whole instance, not a component", http.StatusBadRequest)
			return
		}
		h.servePullCredential(w, r, provider, caller, req, instance)
		return
	}
	// So is the actions credential: it is a tenant Secret the controller keeps
	// beside the workload, whatever the template, and is never forwarded to
	// the workload's data plane.
	if req.Verb == infrav1alpha1.ActionsCredentialVerb {
		if req.Component != "" {
			http.Error(w, "actions-credential addresses the whole instance, not a component", http.StatusBadRequest)
			return
		}
		h.serveActionsCredential(w, r, provider, caller, req, instance)
		return
	}
	// Access is the platform's sign-in in front of the app, not a template's.
	if req.Verb == AccessVerb {
		if req.Component != "" {
			http.Error(w, "access addresses the whole instance, not a component", http.StatusBadRequest)
			return
		}
		h.serveAccess(w, r, caller, req, instance)
		return
	}

	// 2. Resolve the data-plane contract of the instance's template. The
	// template name comes from the instance the caller was just authorized
	// on — never from a request field.
	templateName, _, _ := unstructured.NestedString(instance.Object, "spec", "template")
	contract, err := h.templates.Verbs(r.Context(), templateName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if contract == nil {
		http.Error(w, "template "+templateName+" exposes no data plane", http.StatusNotFound)
		return
	}
	expectedRuntimeNamespace := kro.RuntimeNamespace(req.Cluster, instance.GetNamespace())
	if err := ValidateRuntimeNamespace(contract, instance, expectedRuntimeNamespace); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	// Exec is a typed, fixed POST capability. It never falls through to the
	// generic endpoint proxy, even if a template happens to declare an endpoint
	// with the same verb or Upgrade=true.
	if req.Verb == "exec" {
		h.serveExec(w, r, caller, req, templateName, contract, instance)
		return
	}

	// 3+4. Method allowlist, then resolve the verb to a concrete runtime
	// target (namespace-confined). Component verbs differ only in lookup.
	var target ResolvedTarget
	if req.Component != "" {
		if !ComponentMethodAllowed(contract, req.Component, req.Verb, r.Method) {
			http.Error(w, "method "+r.Method+" not allowed for verb "+req.Component+"/"+req.Verb, http.StatusMethodNotAllowed)
			return
		}
		target, err = ResolveComponent(contract, instance, req.Component, req.Verb)
	} else {
		if !MethodAllowed(contract, req.Verb, r.Method) {
			http.Error(w, "method "+r.Method+" not allowed for verb "+req.Verb, http.StatusMethodNotAllowed)
			return
		}
		target, err = Resolve(contract, instance, req.Verb)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	h.recordActivity(r.Context(), instance)

	// 5a. A status verb is served straight from the instance status — no hop.
	if target.FromStatus {
		writeInstanceStatus(w, instance)
		return
	}

	// 5b. Reverse-proxy to the runtime Service the provider owns. The public
	// preview HTTPRoute is created declaratively by the template's RGD, so
	// there is no per-request route reconciliation gate here — this internal
	// hop only needs the runtime Service. The tail is what the caller
	// addressed beneath the verb (the proxy verb's upstream path).
	serveProxy(w, r, h.runtime, target, req.Tail)
}

// recordActivity marks the Instance's runtime object as used, so an idle
// sandbox is not reaped while someone works in it. It is a heartbeat, not the
// caller's request: a marker that cannot be written is logged and the verb
// is served anyway. The worst outcome of a missed marker is an idle timeout
// measured from the previous one.
func (h *Server) recordActivity(ctx context.Context, instance *unstructured.Unstructured) {
	if err := h.runtime.RecordActivity(ctx, instance); err != nil {
		klog.FromContext(ctx).WithName("infrastructure-verbs").Info("activity marker not written", "instance", instance.GetName(), "err", err)
	}
}

// instance reads the Instance a verb addresses as the add-on, with the client
// that read it. One being deleted is refused: a verb must not run against it.
func (h *Server) instance(ctx context.Context, req verbRequest) (*unstructured.Unstructured, dynamic.Interface, error) {
	provider, err := h.workspaces.For(ctx, req.Cluster)
	if err != nil {
		return nil, nil, err
	}
	instance, err := provider.Resource(instancesGVR).Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, err
	}
	if instance.GetDeletionTimestamp() != nil {
		return nil, nil, fmt.Errorf("instance %s is being deleted", req.Name)
	}
	return instance, provider, nil
}

// verbQuery is the part of the query string that belongs to the verb:
// everything the caller sent except the component parameter, which addresses
// the object and has already been parsed onto the route.
func verbQuery(r *http.Request) url.Values {
	q := r.URL.Query()
	q.Del(ComponentQuery)
	return q
}

func (h *Server) serveExec(w http.ResponseWriter, r *http.Request, caller user.Info, req verbRequest, templateName string, contract *infrav1alpha1.TemplateVerbs, instance *unstructured.Unstructured) {
	if req.Component == "" {
		http.Error(w, "exec is only available for a declared component", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "exec requires POST", http.StatusMethodNotAllowed)
		return
	}
	if req.Tail != "" || len(verbQuery(r)) != 0 {
		http.Error(w, "exec does not accept a caller path or query", http.StatusBadRequest)
		return
	}
	component, ok := contract.Components[req.Component]
	if !ok || component.Exec == nil {
		http.Error(w, "exec is not declared for component "+req.Component, http.StatusNotFound)
		return
	}
	if h.executor == nil {
		http.Error(w, "exec is unavailable on this provider", http.StatusServiceUnavailable)
		return
	}
	if !instanceReadyForExec(instance, templateName) {
		http.Error(w, "exec is unavailable until the Instance is Ready and network phase is runtime", http.StatusConflict)
		return
	}
	reqBody, idempotencyKey, err := decodeExecRequest(w, r, component.Exec)
	if err != nil {
		if errors.Is(err, errExecInvalidWorkdir) {
			writeExecRejection(w, http.StatusBadRequest, ExecRejectionInvalidWorkdir, err.Error())
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	dev, err := h.templates.Development(r.Context(), templateName, req.Component)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	workingDir := strings.TrimSpace(dev.WorkingDir)
	if workingDir == "" {
		workingDir = "/workspace"
	}
	if !strings.HasPrefix(workingDir, "/") || strings.Contains(workingDir, "\x00") {
		http.Error(w, "development workingDir must be absolute", http.StatusConflict)
		return
	}
	workingDir = path.Clean(workingDir)
	if resolved, err := resolveExecWorkdir(reqBody.Workdir, workingDir); err != nil {
		if errors.Is(err, errExecInvalidWorkdir) {
			writeExecRejection(w, http.StatusBadRequest, ExecRejectionInvalidWorkdir, err.Error())
		} else {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
		return
	} else {
		// The executor receives the component-relative workdir. WorkingDir on
		// ExecCall remains the platform-owned absolute base and is never
		// caller-controlled.
		reqBody.Workdir = resolved
	}
	runtimeNamespace, err := nestedString(instance, contract.RuntimeNamespacePath)
	if err != nil || runtimeNamespace == "" {
		if err == nil {
			err = fmt.Errorf("runtime namespace at %q is empty; instance is not ready", contract.RuntimeNamespacePath)
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	// Exec is routed to the live dev-agent control Service. The endpoint is
	// deliberately not caller-selectable: resolve the platform-required sync
	// endpoint and replace only its upstream path with the fixed /exec operation.
	controlTarget, err := ResolveComponentExecTarget(contract, instance, req.Component)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	h.recordActivity(r.Context(), instance)
	launches := reqBody.Action == ExecActionStart || reqBody.Action == ExecActionRun
	allowUnsynced := false
	if launches && reqBody.SourceRevision == 0 && reqBody.SourceDigest == "" {
		// Default to the revision the component has applied. It is resolved
		// only after the gates so an unauthorized caller cannot make the
		// provider reach the runtime.
		statusTarget, err := ResolveComponentStatusTarget(contract, instance, req.Component)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		revision, digest, err := fetchComponentSource(r.Context(), h.runtime, statusTarget)
		if errors.Is(err, errNoAppliedSource) {
			if component.Exec.AllowUnsynced {
				allowUnsynced = true
			} else {
				http.Error(w, fmt.Sprintf("sourceRevision is required for %s: component %q reports no applied source revision — sync its workspace first (dev_sync, or POST .../instances/<name>/sync?component=%s), wait for any dependency reload to finish, then retry; or pass sourceRevision and sourceDigest explicitly", reqBody.Action, req.Component, req.Component), http.StatusBadRequest)
				return
			}
		} else if err != nil {
			http.Error(w, "resolve the component's applied source revision: "+err.Error(), http.StatusBadGateway)
			return
		} else {
			reqBody.SourceRevision, reqBody.SourceDigest = revision, digest
		}
	}
	call := ExecCall{
		Workspace:        req.Cluster,
		Resource:         req.Resource,
		Name:             req.Name,
		Component:        req.Component,
		Instance:         instance,
		Capability:       component.Exec,
		WorkingDir:       workingDir,
		WorkspacePath:    strings.TrimSpace(dev.WorkspacePath),
		CallerKey:        execCallerKey(caller),
		RuntimeNamespace: runtimeNamespace,
		ControlTarget:    controlTarget,
		AllowUnsynced:    allowUnsynced,
		Request:          reqBody,
		IdempotencyKey:   idempotencyKey,
	}
	var result ExecResult
	switch reqBody.Action {
	case ExecActionStart:
		result, err = h.executor.Start(r.Context(), call)
	case ExecActionRun:
		result, err = runExec(r.Context(), h.executor, call)
	case ExecActionPoll:
		result, err = h.executor.Poll(r.Context(), call)
	case ExecActionCancel:
		result, err = h.executor.Cancel(r.Context(), call)
	}
	if err != nil {
		writeExecError(w, err)
		return
	}
	if launches {
		result.SourceRevision, result.SourceDigest = reqBody.SourceRevision, reqBody.SourceDigest
		if result.RequestID == "" {
			result.RequestID = reqBody.RequestID
		}
	}
	limits, err := limitsForCapability(component.Exec)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	result = boundExecResult(result, limits.outputBytes)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(result); err != nil {
		return
	}
}

// instanceReadyForExec is deliberately fail-closed. The controller stamps the
// platform-owned network phase while the runtime is being bootstrapped and
// mirrors the runtime's readiness onto the Instance. Exec may only reach the
// dev-agent after both signals say that the live runtime is ready.
func instanceReadyForExec(instance *unstructured.Unstructured, templateName string) bool {
	if instance == nil {
		return false
	}
	generation := instance.GetGeneration()
	if generation <= 0 {
		return false
	}
	statusObserved, found, err := unstructured.NestedFieldNoCopy(instance.Object, "status", "observedGeneration")
	if err != nil || !found {
		return false
	}
	observedGeneration, ok := observedGenerationValue(statusObserved)
	if !ok || observedGeneration != generation {
		return false
	}
	phase, found, err := unstructured.NestedString(instance.Object, "status", "phase")
	if err != nil || !found || phase != "Ready" {
		return false
	}
	conditions, found, err := unstructured.NestedSlice(instance.Object, "status", "conditions")
	if err != nil || !found {
		return false
	}
	ready := false
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if conditionType, _ := condition["type"].(string); conditionType != "Ready" {
			continue
		}
		status, _ := condition["status"].(string)
		conditionObserved, ok := observedGenerationValue(condition["observedGeneration"])
		if !ok || conditionObserved != generation {
			return false
		}
		ready = status == "True"
		break
	}
	if !ready {
		return false
	}
	// The platform-owned universal sandbox has a status phase gate that must
	// be present and runtime. Ordinary development templates predate the
	// universal network-phase contract; when their controller has not yet
	// mirrored a phase, preserve their existing Ready-based exec behavior.
	rawPhase, found, err := unstructured.NestedFieldNoCopy(instance.Object, "status", infrav1alpha1.RailgridNetworkPhaseStatusField)
	if err != nil {
		return false
	}
	if templateName == infrav1alpha1.UniversalCodingSandboxTemplateName {
		if !found {
			return false
		}
		networkPhase, ok := rawPhase.(string)
		return ok && networkPhase == infrav1alpha1.RailgridNetworkPhaseRuntime
	}
	return true
}

func observedGenerationValue(value any) (int64, bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case int32:
		return int64(value), true
	case int:
		return int64(value), true
	case uint64:
		if value > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(value), true
	case uint32:
		return int64(value), true
	case uint:
		return int64(value), true
	case float64:
		if value != float64(int64(value)) {
			return 0, false
		}
		return int64(value), true
	default:
		return 0, false
	}
}

func writeExecError(w http.ResponseWriter, err error) {
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsConflict(err) {
		writeKubeError(w, err)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		http.Error(w, err.Error(), http.StatusRequestTimeout)
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}

type execRejectionResponse struct {
	RejectionCode string `json:"rejectionCode"`
	Error         string `json:"error"`
}

func writeExecRejection(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(execRejectionResponse{RejectionCode: code, Error: detail})
}

// resolveExecWorkdir keeps caller-selected directories beneath the
// platform-owned development component directory. An empty or "." request
// resolves to that directory; absolute paths are never accepted from callers.
func resolveExecWorkdir(requested, base string) (string, error) {
	base = path.Clean(strings.TrimSpace(base))
	if base == "." || !strings.HasPrefix(base, "/") || strings.Contains(base, "\x00") {
		return "", fmt.Errorf("development workingDir must be absolute")
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", nil
	}
	if requested == "." {
		return ".", nil
	}
	relative, err := normalizeExecPath(requested)
	if err != nil {
		return "", fmt.Errorf("%w: workdir: %w", errExecInvalidWorkdir, err)
	}
	return relative, nil
}

// writeInstanceStatus returns the instance's status subobject as JSON.
func writeInstanceStatus(w http.ResponseWriter, instance *unstructured.Unstructured) {
	status, _, _ := unstructured.NestedMap(instance.Object, "status")
	if status == nil {
		status = map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// writeKubeError maps a Kubernetes API error from the authorize/fetch step to
// an HTTP status, so a caller's 403/404 surfaces faithfully rather than as 500.
func writeKubeError(w http.ResponseWriter, err error) {
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		code := int(statusErr.ErrStatus.Code)
		if code == 0 {
			code = http.StatusBadGateway
		}
		http.Error(w, statusErr.ErrStatus.Message, code)
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}
