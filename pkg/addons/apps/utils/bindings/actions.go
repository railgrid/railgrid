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

package bindings

// The actions overlay: what the development sandbox is told so the
// application can call its project's approved actions (utils/integrations).
// infrastructure's development overlay turns these Template inputs into the
// application's environment (RAILGRID_ACTIONS_BASE_URL, RAILGRID_PROJECT,
// RAILGRID_PROJECT_UID, RAILGRID_ACTIONS_ENVIRONMENT,
// RAILGRID_ACTIONS_INSTANCE), App Studio's names, which its server-side
// Actions SDK reads, and the CA bundle the application trusts kcp's
// certificate with (NODE_EXTRA_CA_CERTS). None of them is a credential, and
// none authorizes anything: kcp decides every call on the project's role.
// The token is handed over apart, through infrastructure's
// actions-credential verb (controllers/project/actionstoken.go).

import (
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// ActionsFieldPrefix marks the Template inputs of the actions overlay. The
// add-on derives every one of them from the Project and never takes one
// from a binding.
const ActionsFieldPrefix = "railgridActions"

// The inputs the overlay writes (infrastructure's
// RailgridActions*Field).
const (
	ActionsBaseURLField     = "railgridActionsBaseURL"
	ActionsProjectField     = "railgridActionsProject"
	ActionsProjectUIDField  = "railgridActionsProjectUID"
	ActionsEnvironmentField = "railgridActionsEnvironment"
	ActionsInstanceField    = "railgridActionsInstance"
	ActionsCABundleField    = "railgridActionsCABundle"
)

// Actions is what the overlay tells the sandbox: set while the project has
// an approved action in force.
type Actions struct {
	// BaseURL is the project's integration-actions verb, as the
	// application reaches kcp; empty when the add-on knows no such address.
	BaseURL string
	// CABundle is the PEM bundle the application trusts kcp's certificate
	// with, beside the system roots; empty when none is needed.
	CABundle string
}

// WithActions sets the actions overlay on the development sandbox's
// binding: the project's context while actions is set, and every overlay
// input emptied when it is not, so a revoked last action leaves nothing
// behind on the Instance. Any value of the overlay's a binding carried is
// replaced: they are the add-on's. Other bindings are returned as they
// are.
func WithActions(p *appsv1alpha1.Project, environment string, binding appsv1alpha1.ProjectProviderBindingSpec, actions *Actions) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	if p == nil || !IsDevelopment(environment, binding) {
		return binding, nil
	}
	values, err := Values(binding)
	if err != nil {
		return binding, err
	}
	for key := range values {
		if strings.HasPrefix(key, ActionsFieldPrefix) {
			delete(values, key)
		}
	}
	if actions == nil {
		if len(binding.Values.Raw) == 0 {
			return binding, nil
		}
		return withValues(binding, values)
	}
	values[ActionsBaseURLField] = actions.BaseURL
	values[ActionsCABundleField] = actions.CABundle
	values[ActionsProjectField] = p.Name
	values[ActionsProjectUIDField] = string(p.UID)
	values[ActionsEnvironmentField] = environment
	values[ActionsInstanceField] = ResourceName(p, binding, values)
	return withValues(binding, values)
}

// ClearStaleActions empties, in desired, every overlay input the observed
// Instance has and desired does not ask for: merging desired over observed
// keeps what it does not name, and an overlay that is off names nothing.
func ClearStaleActions(observed, desired map[string]any) {
	for key := range observed {
		if !strings.HasPrefix(key, ActionsFieldPrefix) {
			continue
		}
		if _, asked := desired[key]; !asked {
			desired[key] = ""
		}
	}
}
