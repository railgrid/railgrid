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

// The development preview: the sandbox Instance's own URL (the development
// overlay keeps the production route wiring, so it is served where a
// production one would be), reported ready only once the edge serves it, and
// its visibility, which the Project's sharing policy sets.

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

const (
	// edgeProbeTimeout bounds one probe. The portal polls, so a slow edge
	// costs one bounded round trip per poll, never a hang.
	edgeProbeTimeout = 4 * time.Second
	// edgeReadyTTL is how long a URL the edge served is believed served:
	// short, so a restart or a later gateway regression is seen.
	edgeReadyTTL = 15 * time.Second

	// reasonEdgeProvisioning is the reason the preview gives while the edge
	// provisions the URL's DNS and certificate.
	reasonEdgeProvisioning  = "edge_provisioning"
	edgeProvisioningMessage = "Preview is getting ready. The public URL is being provisioned at the edge (DNS + TLS certificate) — this usually takes a minute or two."

	// reasonAccessUnavailable is the reason the preview gives when the
	// Instance says its access gate cannot serve the access asked for.
	reasonAccessUnavailable = "preview_access_unavailable"
	// conditionAccessReady is infrastructure's condition on an Instance
	// saying whether its gate can serve the access asked for.
	conditionAccessReady = "AccessReady"

	// reasonAddonNoBrowserPreview is returned for add-on Templates, whose
	// Instances serve kcp over end-to-end TLS rather than a standalone web UI.
	reasonAddonNoBrowserPreview  = "addon_no_browser_preview"
	addonNoBrowserPreviewMessage = "Add-on projects serve native pages inside the Railgrid Console rather than a standalone browser preview."
)

// previewURLResponse is the development preview's URL and whether it is
// served.
type previewURLResponse struct {
	Ready          bool   `json:"ready"`
	PreviewURL     string `json:"previewURL,omitempty"`
	Message        string `json:"message,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ObservedAccess string `json:"observedAccess,omitempty"`
}

// AuthorizePreviewResponse is what authorize-development-preview answers.
type AuthorizePreviewResponse struct {
	Target          Target `json:"target"`
	Ready           bool   `json:"ready"`
	PreviewURL      string `json:"previewURL,omitempty"`
	Message         string `json:"message,omitempty"`
	Reason          string `json:"reason,omitempty"`
	DesiredAccess   string `json:"desiredAccess,omitempty"`
	ObservedAccess  string `json:"observedAccess,omitempty"`
	AccessConverged bool   `json:"accessConverged"`
}

// authorizeState folds the preview into what the portal shows: a preview
// whose access has not caught up with the policy is not ready yet.
func authorizeState(p *appsv1alpha1.Project, target Target, preview previewURLResponse) AuthorizePreviewResponse {
	response := AuthorizePreviewResponse{
		Target:          target,
		Ready:           preview.Ready,
		PreviewURL:      preview.PreviewURL,
		Message:         preview.Message,
		Reason:          preview.Reason,
		ObservedAccess:  preview.ObservedAccess,
		AccessConverged: true,
	}
	if len(target.PreviewAccessModes) == 0 {
		return response
	}
	response.DesiredAccess = bindings.PreviewAccess(p)
	response.AccessConverged = preview.ObservedAccess == response.DesiredAccess
	if preview.ObservedAccess != "" && !response.AccessConverged {
		response.Ready = false
		response.Reason = "preview_access_updating"
		response.Message = "Updating preview access…"
	}
	return response
}

// developmentPreview is the target Instance's URL (status.url), ready once
// the edge serves it.
func (s *server) developmentPreview(ctx context.Context, reader client.Reader, target Target) (previewURLResponse, error) {
	if target.Addon {
		return previewURLResponse{
			Reason:  reasonAddonNoBrowserPreview,
			Message: addonNoBrowserPreviewMessage,
		}, nil
	}
	instance, err := readInstance(ctx, reader, target)
	if apierrors.IsNotFound(err) {
		return previewURLResponse{
			Reason:  "development_instance_not_found",
			Message: "Preview is getting ready. The development environment has not been created yet.",
		}, nil
	}
	if err != nil {
		return previewURLResponse{}, err
	}
	observedAccess := ""
	if len(target.PreviewAccessModes) > 0 {
		observedAccess, _, _ = unstructured.NestedString(instance.Object, "spec", "values", bindings.AccessField)
		if strings.TrimSpace(observedAccess) == "" {
			// A Template with the platform's access input defaults an omitted
			// one to public.
			observedAccess = bindings.AccessPublic
		}
	}
	url, _, _ := unstructured.NestedString(instance.Object, "status", "url")
	if url = strings.TrimSpace(url); url == "" {
		return previewURLResponse{
			Reason:         "development_url_not_ready",
			Message:        "Preview is getting ready. The development environment does not have a URL yet.",
			ObservedAccess: observedAccess,
		}, nil
	}
	// An access the Instance's gate cannot serve leaves the URL answering no
	// one however long the edge is waited for: say so, with the reason.
	if message, unavailable := accessUnavailable(instance); unavailable {
		return previewURLResponse{
			PreviewURL: url, Reason: reasonAccessUnavailable, ObservedAccess: observedAccess,
			Message: "The preview cannot be served: " + message,
		}, nil
	}
	// status.url is there as soon as the route is, but the edge can take
	// minutes for DNS and a certificate; until it serves, the URL is a broken
	// frame.
	if !s.edge.ready(ctx, url) {
		return previewURLResponse{
			PreviewURL: url, Reason: reasonEdgeProvisioning, Message: edgeProvisioningMessage, ObservedAccess: observedAccess,
		}, nil
	}
	return previewURLResponse{Ready: true, PreviewURL: url, ObservedAccess: observedAccess}, nil
}

// accessUnavailable is the message of the Instance's AccessReady=False
// condition (infrastructure's ConditionInstanceAccessReady): the access
// asked for cannot be served on the URL, private access without a platform
// sign-in for the gate, say.
func accessUnavailable(instance *unstructured.Unstructured) (string, bool) {
	conditions, _, _ := unstructured.NestedSlice(instance.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != conditionAccessReady || cond["status"] != "False" {
			continue
		}
		message, _ := cond["message"].(string)
		if message = strings.TrimSpace(message); message == "" {
			message, _ = cond["reason"].(string)
		}
		return message, true
	}
	return "", false
}

// edgeProbe decides whether the edge serves preview URLs. A URL it served is
// remembered for edgeReadyTTL; a failure is probed again on every call, and
// concurrent probes of one URL share one request.
type edgeProbe struct {
	probe    func(context.Context, string) error
	served   sync.Map // url -> time.Time
	mu       sync.Mutex
	inflight map[string]*inflightProbe
}

type inflightProbe struct {
	done  chan struct{}
	ready bool
}

func newEdgeProbe(probe func(context.Context, string) error, insecureSkipTLSVerify bool) *edgeProbe {
	if probe == nil {
		probe = func(ctx context.Context, url string) error { return probePreviewEdge(ctx, url, insecureSkipTLSVerify) }
	}
	return &edgeProbe{probe: probe, inflight: map[string]*inflightProbe{}}
}

func (e *edgeProbe) ready(ctx context.Context, url string) bool {
	if observedAt, ok := e.served.Load(url); ok {
		if at, valid := observedAt.(time.Time); valid && time.Since(at) < edgeReadyTTL {
			return true
		}
		e.served.Delete(url)
	}
	e.mu.Lock()
	if pending := e.inflight[url]; pending != nil {
		e.mu.Unlock()
		select {
		case <-pending.done:
			return pending.ready
		case <-ctx.Done():
			return false
		}
	}
	pending := &inflightProbe{done: make(chan struct{})}
	e.inflight[url] = pending
	e.mu.Unlock()

	ready := e.probe(ctx, url) == nil
	if ready {
		e.served.Store(url, time.Now())
	}
	e.mu.Lock()
	pending.ready = ready
	delete(e.inflight, url)
	close(pending.done)
	e.mu.Unlock()
	return ready
}

// probePreviewEdge GETs the URL. A transport error (DNS, connection, the TLS
// handshake of a certificate not issued yet) is not served yet; so is any
// answer but 2xx or 3xx, the edge's own 52x included. The app's redirects are
// not followed: the first answer decides. Certificates are verified unless
// the installation says its local gateway's are self-signed.
func probePreviewEdge(ctx context.Context, url string, insecureSkipTLSVerify bool) error {
	ctx, cancel := context.WithTimeout(ctx, edgeProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if insecureSkipTLSVerify {
		// Opted into for a local gateway's self-signed certificate.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{
		Timeout:       edgeProbeTimeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("preview document answered %d", resp.StatusCode)
	}
	return nil
}

// PreviewAccessRequest is a POST of preview: the mode, in the vocabulary of
// publishing ("public", or "restricted"/"members"/"private"); empty keeps it.
type PreviewAccessRequest struct {
	Mode string `json:"mode,omitempty"`
}

// PreviewAccessResponse is the preview's policy, its URL, and whether the
// live Instance has caught up.
type PreviewAccessResponse struct {
	Mode string `json:"mode"`
	URL  string `json:"url,omitempty"`
	// Converged is false while the reconciler has not applied the mode: the
	// URL keeps its previous visibility until then.
	Converged bool `json:"converged"`
	// Supported is false when the development Template has no access input:
	// there is nothing to make private.
	Supported bool `json:"supported"`
}

// requestedPreviewMode normalizes the portal's vocabulary. Empty keeps the
// current mode, so a re-apply never widens access.
func requestedPreviewMode(requested string, p *appsv1alpha1.Project) (appsv1alpha1.ProjectSharingMode, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "public":
		return appsv1alpha1.ProjectSharingModePublic, nil
	case "restricted", "members", "private":
		return appsv1alpha1.ProjectSharingModePrivate, nil
	case "":
		return currentPreviewMode(p), nil
	default:
		return "", fmt.Errorf("unknown preview mode %s: want public or restricted", requested)
	}
}

func currentPreviewMode(p *appsv1alpha1.Project) appsv1alpha1.ProjectSharingMode {
	if p != nil && p.Spec.Sharing.Preview.Mode == appsv1alpha1.ProjectSharingModePublic {
		return appsv1alpha1.ProjectSharingModePublic
	}
	return appsv1alpha1.ProjectSharingModePrivate
}

// setPreviewMode writes the policy on the Project; the reconciler lays it
// onto the development binding.
func setPreviewMode(ctx context.Context, c client.Client, p *appsv1alpha1.Project, mode appsv1alpha1.ProjectSharingMode) (*appsv1alpha1.Project, error) {
	if currentPreviewMode(p) == mode {
		return p, nil
	}
	next := p.DeepCopy()
	next.Spec.Sharing.Preview.Mode = mode
	if err := c.Update(ctx, next); err != nil {
		return nil, err
	}
	return next, nil
}

// previewAccess reads the policy off the Project and the access applied off
// the live development Instance.
func previewAccess(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) PreviewAccessResponse {
	desired := bindings.PreviewAccess(p)
	mode := "restricted"
	if desired == bindings.AccessPublic {
		mode = "public"
	}
	response := PreviewAccessResponse{Mode: mode, URL: developmentPreviewURL(p)}
	observed, supported := observedPreviewAccess(ctx, reader, p)
	response.Supported = supported
	response.Converged = supported && observed == desired
	return response
}

// observedPreviewAccess is the access input of the live development
// Instance. A Template with no URL has no such input, and then the project
// has no preview visibility to control.
func observedPreviewAccess(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (string, bool) {
	binding := developmentBinding(p)
	if binding == nil || binding.ResourceRef == nil {
		return "", false
	}
	name := developmentInstanceName(p)
	if name == "" {
		return "", false
	}
	instance := &unstructured.Unstructured{}
	instance.SetAPIVersion(binding.ResourceRef.APIVersion)
	instance.SetKind(binding.ResourceRef.Kind)
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, instance); err != nil {
		return "", false
	}
	access, found, err := unstructured.NestedString(instance.Object, "spec", "values", bindings.AccessField)
	if err != nil || !found {
		return "", false
	}
	return access, true
}

// developmentPreviewURL is the URL the development binding's status reports.
func developmentPreviewURL(p *appsv1alpha1.Project) string {
	for _, env := range p.Status.Environments {
		if env.Name != bindings.DevelopmentEnvironment {
			continue
		}
		for _, binding := range env.Bindings {
			if binding.Name != bindings.DevelopmentBinding {
				continue
			}
			for _, candidate := range []string{binding.PreviewURL, binding.URL, binding.Outputs["previewURL"], binding.Outputs["url"]} {
				if url := strings.TrimSpace(candidate); url != "" {
					return url
				}
			}
		}
	}
	return ""
}
