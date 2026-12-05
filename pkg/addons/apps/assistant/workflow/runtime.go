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

package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// RuntimeResult is get_runtime_status' and get_preview_url's result.
type RuntimeResult struct {
	Status     string             `json:"status"`
	Summary    string             `json:"summary"`
	Runtime    *DeploymentRuntime `json:"runtime,omitempty"`
	PreviewURL string             `json:"previewURL,omitempty"`
	Blockers   []string           `json:"blockers,omitempty"`
	NextSteps  []string           `json:"nextSteps,omitempty"`
}

// runtimeInput is the project and its resolved development runtime.
type runtimeInput struct {
	Project *appsv1alpha1.Project
	// Resolved is set once the live runtime was asked; Bound is false when
	// the project has no development binding.
	Resolved bool
	Bound    bool
	Preview  Preview
}

// runtime resolves the live development runtime. Only a project with no
// binding is reported not_configured; a bound one whose status cannot be
// read is unavailable, never mistaken for nothing deployed.
func (o Options) runtime(ctx context.Context) (runtimeInput, error) {
	project, err := o.Project(ctx)
	if err != nil {
		return runtimeInput{}, err
	}
	if project == nil {
		return runtimeInput{}, errors.New("project is required")
	}
	in := runtimeInput{Project: project}
	if o.Preview == nil {
		return in, nil
	}
	preview, bound, err := o.Preview(ctx)
	if err := ctx.Err(); err != nil {
		return runtimeInput{}, err
	}
	in.Resolved, in.Bound, in.Preview = true, bound, preview
	if err != nil {
		in.Bound = true
		in.Preview = Preview{Reason: "runtime_unavailable", Message: "Runtime status is temporarily unavailable: " + err.Error()}
	}
	return in, nil
}

func formatRuntimeStatus(in runtimeInput) *RuntimeResult {
	if !in.Resolved || !in.Bound {
		return notConfigured("Runtime deployment status is unavailable because no runtime deployment is recorded.")
	}
	preview := in.Preview
	if preview.Ready {
		return &RuntimeResult{
			Status:     "reachable",
			Summary:    "The development preview edge is reachable. Application-level readiness is not independently reported by the current runtime contract.",
			Runtime:    &DeploymentRuntime{Status: "reachable", URL: preview.PreviewURL},
			PreviewURL: preview.PreviewURL,
		}
	}
	message := strings.TrimSpace(preview.Message)
	if message == "" {
		message = "Development runtime is starting."
	}
	if reason := strings.TrimSpace(preview.Reason); reason != "" {
		message = fmt.Sprintf("%s (reason: %s)", message, reason)
	}
	if strings.TrimSpace(preview.Reason) == "runtime_unavailable" {
		return &RuntimeResult{
			Status:    "unavailable",
			Summary:   message,
			Runtime:   &DeploymentRuntime{Status: "unavailable", Message: message},
			NextSteps: []string{"Retry verify_development_runtime after the runtime status source becomes available."},
		}
	}
	return &RuntimeResult{
		Status:    "provisioning",
		Summary:   message,
		Runtime:   &DeploymentRuntime{Status: "starting", Message: message},
		NextSteps: []string{"Re-run verify_development_runtime after the development environment finishes provisioning."},
	}
}

func formatPreviewURL(in runtimeInput) *RuntimeResult {
	if in.Resolved && in.Bound {
		preview := in.Preview
		if preview.Ready && strings.TrimSpace(preview.PreviewURL) != "" {
			return &RuntimeResult{
				Status:     "available",
				Summary:    "Development preview URL is available.",
				Runtime:    &DeploymentRuntime{Status: "reachable", URL: preview.PreviewURL},
				PreviewURL: preview.PreviewURL,
			}
		}
		if !preview.Ready {
			message := strings.TrimSpace(preview.Message)
			if message == "" {
				message = "Preview is getting ready."
			}
			return &RuntimeResult{
				Status:  "provisioning",
				Summary: message,
				Runtime: &DeploymentRuntime{Status: "starting", Message: message},
			}
		}
	}
	if url := recordedPreviewURL(in.Project); url != "" {
		return &RuntimeResult{
			Status:     "ready",
			Summary:    "Development preview URL is available.",
			Runtime:    &DeploymentRuntime{Status: "ready", URL: url},
			PreviewURL: url,
		}
	}
	return notConfigured("Preview URL is unavailable because no runtime deployment is recorded.")
}

// recordedPreviewURL is a preview URL the project's status records:
// development's dev binding first, then test's web binding, then any.
func recordedPreviewURL(p *appsv1alpha1.Project) string {
	if p == nil {
		return ""
	}
	if url := environmentPreviewURL(p.Status.Environments, "development", "dev"); url != "" {
		return url
	}
	if url := environmentPreviewURL(p.Status.Environments, "test", "web"); url != "" {
		return url
	}
	for _, env := range p.Status.Environments {
		for _, binding := range env.Bindings {
			if url := bindingURL(binding); url != "" {
				return url
			}
		}
	}
	return ""
}

func environmentPreviewURL(environments []appsv1alpha1.ProjectEnvironmentStatus, envName, bindingName string) string {
	for _, env := range environments {
		if env.Name != envName {
			continue
		}
		for _, binding := range env.Bindings {
			if binding.Name != bindingName {
				continue
			}
			if url := bindingURL(binding); url != "" {
				return url
			}
		}
	}
	return ""
}

func bindingURL(binding appsv1alpha1.ProjectProviderBindingStatus) string {
	for _, candidate := range []string{binding.PreviewURL, binding.URL, binding.Outputs["previewURL"], binding.Outputs["url"]} {
		if url := strings.TrimSpace(candidate); url != "" {
			return url
		}
	}
	return ""
}

func notConfigured(summary string) *RuntimeResult {
	return &RuntimeResult{
		Status:  "not_configured",
		Summary: summary,
		Runtime: &DeploymentRuntime{
			Status:  "not_configured",
			Message: "Runtime deployment is not configured for this App Studio project.",
		},
		Blockers:  []string{"Runtime provider is not configured."},
		NextSteps: []string{"Configure a tenant-isolated RuntimeTarget before requesting runtime status or preview URL."},
	}
}
