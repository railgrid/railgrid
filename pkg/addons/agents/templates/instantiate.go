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

package templates

import (
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// primaryChannelName is the role a template's channel slot makes, and the
// only channelRef a template's schedule may name.
const primaryChannelName = "primary"

// InputError is a problem with a caller's inputs (a parameter missing, a
// slot unknown) rather than with the template: a 400.
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

func inputErr(format string, args ...any) error {
	return &InputError{msg: fmt.Sprintf(format, args...)}
}

// Instantiate renders a template into an Agent and its Schedules. It reads
// nothing: whether a wired name exists, or is of the slot's type, is the
// caller's to check. The console's instantiator is the same function.
func Instantiate(t Template, in Inputs) (*Result, error) {
	if err := Validate(t); err != nil {
		return nil, fmt.Errorf("template %q is invalid: %w", t.Metadata.Name, err)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, inputErr("name is required")
	}
	if !dnsLabelRE.MatchString(name) {
		return nil, inputErr("name %q must be lowercase letters, digits and dashes", name)
	}

	var errs []error
	values := map[string]string{}
	for _, p := range t.Spec.Parameters {
		raw := strings.TrimSpace(in.Parameters[p.Key])
		if raw == "" {
			raw = p.Default
		}
		if p.Type == ParameterList && len(ListItems(raw)) == 0 {
			raw = ""
		}
		if raw == "" && p.Required {
			errs = append(errs, inputErr("parameter %q (%s) is required", p.Key, p.Label))
			continue
		}
		if p.Type == ParameterList {
			values[p.Key] = renderList(raw)
		} else {
			values[p.Key] = raw
		}
	}
	for key := range in.Parameters {
		if !hasParameter(t, key) {
			errs = append(errs, inputErr("parameter %q is not declared by template %q", key, t.Metadata.Name))
		}
	}
	wired := map[string]string{}
	for _, w := range t.Spec.Wiring {
		v := strings.TrimSpace(in.Wiring[w.Key])
		if v == "" {
			if w.Required {
				errs = append(errs, inputErr("wiring %q (%s) is required", w.Key, w.Slot))
			}
			continue
		}
		wired[w.Key] = v
	}
	for key := range in.Wiring {
		if !hasSlot(t, key) {
			errs = append(errs, inputErr("wiring %q is not declared by template %q", key, t.Metadata.Name))
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	// A deep copy, so rendering never writes into the catalog.
	spec := *t.Spec.Agent.DeepCopy()
	spec.DisplayName = strings.TrimSpace(in.DisplayName)
	if spec.DisplayName == "" {
		spec.DisplayName = t.Spec.DisplayName
	}
	if strings.TrimSpace(spec.Description) == "" {
		spec.Description = t.Spec.Description
	}
	rendered := Template{Spec: Spec{Agent: spec, Schedules: copySchedules(t.Spec.Schedules)}}
	for _, field := range textFields(&rendered) {
		*field = render(*field, values)
	}
	spec = rendered.Spec.Agent

	for _, w := range t.Spec.Wiring {
		v, ok := wired[w.Key]
		if !ok {
			continue
		}
		ref := agentsv1alpha1.LocalObjectReference{Name: v}
		switch w.Slot {
		case SlotModel:
			if spec.Runtime.Model == nil {
				spec.Runtime.Model = &agentsv1alpha1.AgentModelRuntime{}
			}
			spec.Runtime.Model.ModelRef = ref
		case SlotChannel:
			spec.Channels = []agentsv1alpha1.AgentChannel{{Name: primaryChannelName, ChannelRef: ref, Primary: true}}
		case SlotConnection:
			spec.Tools.Interactive.Connections = appendUnique(spec.Tools.Interactive.Connections, ref)
			spec.Tools.Background.Connections = appendUnique(spec.Tools.Background.Connections, ref)
		case SlotEdge:
			kind, edge, ok := strings.Cut(v, "/")
			if !ok || kind == "" || edge == "" {
				return nil, inputErr("wiring %q must be \"LinuxServer/<name>\", \"MacOSServer/<name>\", or \"WindowsServer/<name>\", got %q", w.Key, v)
			}
			if kind != "LinuxServer" && kind != "MacOSServer" && kind != "WindowsServer" {
				return nil, inputErr("wiring %q names edge kind %q; a harness runs on a LinuxServer, a MacOSServer, or a WindowsServer", w.Key, kind)
			}
			harness(&spec).EdgeRef = agentsv1alpha1.HarnessEdgeRef{Kind: kind, Name: edge}
		case SlotHarness:
			h := agentsv1alpha1.HarnessName(v)
			if !h.Valid() {
				return nil, inputErr("wiring %q must be \"claude\", \"codex\", or \"antigravity\", got %q", w.Key, v)
			}
			harness(&spec).Harness = h
		case SlotHarnessProvider:
			harness(&spec).ProviderRef = &ref
		case SlotGitHubConnection:
			harness(&spec).GitHubConnectionRef = &ref
		}
	}
	if spec.Runtime.Type == agentsv1alpha1.RuntimeHarness && harness(&spec).Workspace == "" {
		// Spelled out where the template left it defaulted, so the object reads
		// the same whichever way it was written.
		harness(&spec).Workspace = agentsv1alpha1.HarnessWorkspacePersistent
	}

	agent := &agentsv1alpha1.Agent{
		TypeMeta:   metav1.TypeMeta{APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       spec,
	}
	out := &Result{Agent: agent}
	for _, s := range rendered.Spec.Schedules {
		sched := &agentsv1alpha1.Schedule{
			TypeMeta:   metav1.TypeMeta{APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Schedule"},
			ObjectMeta: metav1.ObjectMeta{Name: name + "-" + s.Name},
			Spec:       s.Spec,
		}
		sched.Spec.AgentRef = name
		sched.Spec.Schedule = strings.TrimSpace(sched.Spec.Schedule)
		out.Schedules = append(out.Schedules, sched)
	}
	return out, nil
}

func harness(spec *agentsv1alpha1.AgentSpec) *agentsv1alpha1.AgentHarnessRuntime {
	if spec.Runtime.Harness == nil {
		spec.Runtime.Harness = &agentsv1alpha1.AgentHarnessRuntime{}
	}
	return spec.Runtime.Harness
}

func appendUnique(list []agentsv1alpha1.LocalObjectReference, ref agentsv1alpha1.LocalObjectReference) []agentsv1alpha1.LocalObjectReference {
	for _, have := range list {
		if have.Name == ref.Name {
			return list
		}
	}
	return append(list, ref)
}

func hasParameter(t Template, key string) bool {
	for _, p := range t.Spec.Parameters {
		if p.Key == key {
			return true
		}
	}
	return false
}

func hasSlot(t Template, key string) bool {
	for _, w := range t.Spec.Wiring {
		if w.Key == key {
			return true
		}
	}
	return false
}

func copySchedules(in []TemplateSchedule) []TemplateSchedule {
	out := make([]TemplateSchedule, len(in))
	for i, s := range in {
		out[i] = TemplateSchedule{Name: s.Name, Spec: *s.Spec.DeepCopy()}
	}
	return out
}
