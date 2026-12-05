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
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// PlatformOwnedLabel marks a Template reserved for the platform, which no
// project may select.
const PlatformOwnedLabel = "railgrid.ai/platform-owned"

// The development-template inspection is the one read that decides which
// runtime a project's code has to target, so it carries each Template's
// agent.usage in full rather than a blurb: a short snippet ends long before
// the DEVELOPMENT MODE paragraph that names the sandbox toolchain. The
// development-capable catalog is small; the aggregate budget guards against a
// workspace publishing an unusually large one.
const (
	// usageChars is the per-Template agent.usage budget, well above the
	// largest shipped contract.
	usageChars = 12000
	// descriptionChars bounds the short summary line.
	descriptionChars = 4000
	// inspectionMaxBytes caps the encoded candidates.
	inspectionMaxBytes = 65536
)

// usageFallbackChars are the successively tighter agent.usage budgets
// applied when the catalog exceeds inspectionMaxBytes. Every step keeps all
// candidates: a dropped Template is a choice the model never learns exists.
var usageFallbackChars = []int{3000, 1500, 600}

// TemplateInspection is inspect_development_templates' result.
type TemplateInspection struct {
	Status    string              `json:"status"`
	Summary   string              `json:"summary"`
	Templates []TemplateCandidate `json:"templates,omitempty"`
}

// TemplateCandidate is one selectable development Template.
type TemplateCandidate struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	AgentUsage  string `json:"agentUsage,omitempty"`
	// RailgridAuthSupported and RailgridAuthReason are the Template's
	// verified Railgrid Auth capability, the check the console uses.
	RailgridAuthSupported bool   `json:"railgridAuthSupported"`
	RailgridAuthReason    string `json:"railgridAuthReason"`
	// Components carries each development component's whole contract:
	// directory, toolchain and start command, not just the directory, which
	// says where to put source but nothing about what will run it.
	Components map[string]TemplateComponent `json:"components"`

	// rawUsage is the untrimmed agent.usage, so the aggregate budget
	// re-trims from the original rather than compounding a cut.
	rawUsage string
}

// TemplateComponent is one component's contract, its field names chosen to
// read as instructions.
type TemplateComponent struct {
	WorkspacePath string `json:"workspaceDirectory"`
	Toolchain     string `json:"toolchain,omitempty"`
	StartCommand  string `json:"startCommand,omitempty"`
	Port          string `json:"port,omitempty"`
}

func (o Options) inspectTemplates(ctx context.Context) (*TemplateInspection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.Templates == nil {
		return &TemplateInspection{
			Status:  "unavailable",
			Summary: "Development template catalog is unavailable because no project client is configured for this run.",
		}, nil
	}
	items, err := o.Templates(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return &TemplateInspection{
			Status:  "unavailable",
			Summary: "Development template catalog is temporarily unavailable: " + trim(err.Error(), 240),
		}, nil
	}
	return filterTemplates(items, o.AuthSupport), nil
}

func filterTemplates(items []unstructured.Unstructured, authSupport func(*unstructured.Unstructured) (bool, string)) *TemplateInspection {
	candidates := make([]TemplateCandidate, 0, len(items))
	for i := range items {
		obj := &items[i]
		info, err := templateinfo.FromUnstructured(obj)
		if err != nil || obj.GetLabels()[PlatformOwnedLabel] == "true" || len(info.Components) == 0 {
			continue
		}
		displayName, _, _ := unstructured.NestedString(obj.Object, "spec", "displayName")
		description, _, _ := unstructured.NestedString(obj.Object, "spec", "description")
		category, _, _ := unstructured.NestedString(obj.Object, "spec", "category")
		usage, _, _ := unstructured.NestedString(obj.Object, "spec", "agent", "usage")
		supported, reason := false, "not_declared"
		if authSupport != nil {
			supported, reason = authSupport(obj)
		}
		candidates = append(candidates, TemplateCandidate{
			Name:                  info.Name,
			DisplayName:           trim(displayName, 80),
			Description:           trim(description, descriptionChars),
			Category:              trim(category, 40),
			rawUsage:              strings.TrimSpace(usage),
			AgentUsage:            trim(usage, usageChars),
			RailgridAuthSupported: supported,
			RailgridAuthReason:    reason,
			Components:            boundedComponents(info.Components),
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
	if len(candidates) == 0 {
		return &TemplateInspection{
			Status:    "empty",
			Summary:   "No selectable hosted development/preview templates are available in this workspace. Default exec_command requires a configured shared project runtime. This does not describe or disable an explicitly enabled private coding sandbox.",
			Templates: candidates,
		}
	}
	truncated := boundCandidates(candidates)
	summary := fmt.Sprintf("Found %d selectable hosted development/preview template(s). These govern the shared project runtime and browser preview used by default exec_command; an explicitly enabled private coding sandbox is separate. Each candidate also reports railgridAuthSupported and railgridAuthReason from the Template's current-generation Ready capability status; use those fields when choosing a template for Railgrid Auth, and do not switch an existing Project's template to enable auth. agent.usage below is each hosted template's authoritative environment contract — read the DEVELOPMENT MODE guidance before choosing, then call select_project_template when a shared runtime for commands or a hosted preview is required.", len(candidates))
	if truncated {
		summary += " Some agent.usage text was shortened to fit; call infrastructure__describe_template on a candidate for its full contract before writing code against it."
	}
	return &TemplateInspection{Status: "ok", Summary: summary, Templates: candidates}
}

// boundCandidates shrinks agent.usage in place until the encoded candidates
// fit inspectionMaxBytes, and reports whether any ended up cut.
func boundCandidates(candidates []TemplateCandidate) bool {
	truncated := false
	for i := range candidates {
		if candidates[i].AgentUsage != candidates[i].rawUsage {
			truncated = true
		}
	}
	fits := func() bool {
		raw, err := json.Marshal(candidates)
		return err == nil && len(raw) <= inspectionMaxBytes
	}
	if fits() {
		return truncated
	}
	apply := func(budget int) {
		for i := range candidates {
			trimmed := ""
			if budget > 0 {
				trimmed = trim(candidates[i].rawUsage, budget)
			}
			if trimmed != candidates[i].AgentUsage {
				candidates[i].AgentUsage = trimmed
				truncated = true
			}
		}
	}
	for _, budget := range usageFallbackChars {
		apply(budget)
		if fits() {
			return truncated
		}
	}
	// A catalog that exhausts the ladder keeps halving; no usage at all is
	// the floor, and the summary then points at describe_template.
	for budget := usageFallbackChars[len(usageFallbackChars)-1] / 2; budget > 0; budget /= 2 {
		apply(budget)
		if fits() {
			return truncated
		}
	}
	apply(0)
	return true
}

// boundedComponents keeps every component (each is a directory source must
// go under) up to a sanity bound far above any real Template's count.
func boundedComponents(src map[string]templateinfo.Component) map[string]TemplateComponent {
	if len(src) == 0 {
		return nil
	}
	names := make([]string, 0, len(src))
	for name := range src {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 24 {
		names = names[:24]
	}
	out := make(map[string]TemplateComponent, len(names))
	for _, name := range names {
		comp := src[name]
		out[trim(name, 48)] = TemplateComponent{
			WorkspacePath: trim(comp.WorkspacePath, 128),
			Toolchain:     trim(comp.Toolchain, 48),
			// A Template may inline a long shim in its start command; the
			// leading command carries the signal.
			StartCommand: trim(comp.StartCommand, 240),
			Port:         trim(comp.Port, 63),
		}
	}
	return out
}
