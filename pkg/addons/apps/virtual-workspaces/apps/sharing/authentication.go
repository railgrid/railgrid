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

package sharing

// Railgrid Auth: the project's apps sign their users in through the access
// gate, which forwards a hub-signed identity to the app's /api. The verb
// turns spec.authentication.enabled on and off; the reconciler lays it onto
// the Instances of the add-on's bindings (bindings.WithAuthentication), and
// the infrastructure add-on stamps the Instance's UID.
//
// Who may sign in is who may open the app: get on its instances/access.
// Production's grants (publishing-grants, authentication-grants: the same
// ones) are how someone outside the workspace is approved; the development
// preview signs in the workspace's members alone (the hub asks for get on
// the Instance itself, which a grant never gives).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// The reasons a project's Template does or does not support Railgrid Auth.
const (
	AuthSupported   = "supported"
	AuthNotSelected = "template_not_selected"
	AuthMissing     = "template_missing"
	AuthNotDeclared = "not_declared"
	AuthPending     = "pending"
	AuthInvalid     = "invalid_contract"
	AuthUnknown     = "unknown_version"

	authCapability        = "railgrid-auth"
	authCapabilityVersion = "v1"
	// authInstanceUIDField is the input infrastructure stamps.
	authInstanceUIDField = "railgridAuthInstanceUID"
)

var authMessages = map[string]string{
	AuthSupported:   "This template has a current, Ready Railgrid Auth v1 contract.",
	AuthNotSelected: "Choose a template that explicitly supports Railgrid Auth for this project before enabling it.",
	AuthMissing:     "This Project's selected template is no longer available. To set up Railgrid Auth on a new app, create a new project with a template that explicitly supports Railgrid Auth.",
	AuthNotDeclared: "This template does not declare Railgrid Auth support. Create a new project with a template that explicitly supports Railgrid Auth.",
	AuthPending:     "Railgrid Auth support is still being checked for this template. Retry after it becomes Ready, or ask a workspace admin if its status stays out of date.",
	AuthInvalid:     "This template's Railgrid Auth contract is invalid or has not been verified. Ask the template owner to correct it, or create a new project with a template that explicitly supports Railgrid Auth.",
	AuthUnknown:     "This template declares a Railgrid Auth version this Railgrid release cannot use. Create a new project with a template that explicitly supports Railgrid Auth v1.",
}

// AuthenticationEnvironment is one environment's sign-in, as its Instance
// has it.
type AuthenticationEnvironment struct {
	Environment   string `json:"environment"`
	Instance      string `json:"instance"`
	RuntimeExists bool   `json:"runtimeExists"`
	// Configured is the Instance carrying the project's setting: its app
	// identity, environment and stamped UID when on.
	Configured   bool   `json:"configured"`
	RuntimeReady bool   `json:"runtimeReady"`
	Reason       string `json:"reason,omitempty"`
	// Message is the gate's AccessReady=False message, when it says one.
	Message string `json:"message,omitempty"`
}

// AuthenticationResponse is the authentication verb's response shape.
type AuthenticationResponse struct {
	Enabled             bool                        `json:"enabled"`
	Supported           bool                        `json:"supported"`
	SupportReason       string                      `json:"supportReason"`
	SupportMessage      string                      `json:"supportMessage"`
	Environments        []AuthenticationEnvironment `json:"environments"`
	ApplicationVerified bool                        `json:"applicationVerified"`
	Message             string                      `json:"message"`
	// AppID is the production app's identity, which authentication-grants
	// take.
	AppID string `json:"appId,omitempty"`
}

// AuthenticationRequest is a POST of authentication.
type AuthenticationRequest struct {
	Enabled *bool `json:"enabled"`
}

func getAuthentication(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	writeAuthentication(w, r, call, p)
}

// setAuthentication is POST authentication {enabled}. Turning it on needs a
// Template that supports it; turning it off always works.
func setAuthentication(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req AuthenticationRequest
	if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	if req.Enabled == nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("enabled is required"))
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	p, err = ConfigureAuthentication(r.Context(), call.Workspace.Client, p, *req.Enabled)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	writeAuthentication(w, r, call, p)
}

// ConfigureAuthentication turns Railgrid Auth on or off for p. On needs a
// Template that supports it: a *verbs.Error with the reason otherwise.
func ConfigureAuthentication(ctx context.Context, c client.Client, p *appsv1alpha1.Project, enabled bool) (*appsv1alpha1.Project, error) {
	if enabled && !p.Spec.Authentication.Enabled {
		reason, err := authenticationSupport(ctx, c, p)
		if err != nil {
			return nil, err
		}
		if reason != AuthSupported {
			return nil, verbs.BadRequest("%s", authMessages[reason])
		}
	}
	if p.Spec.Authentication.Enabled == enabled {
		return p, nil
	}
	next := p.DeepCopy()
	next.Spec.Authentication.Enabled = enabled
	if err := c.Update(ctx, next); err != nil {
		return nil, err
	}
	return next, nil
}

// Authentication is p's Railgrid Auth as the verb answers it.
func Authentication(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (AuthenticationResponse, error) {
	return authenticationResponse(ctx, reader, p)
}

func writeAuthentication(w http.ResponseWriter, r *http.Request, call verbs.Call, p *appsv1alpha1.Project) {
	response, err := authenticationResponse(r.Context(), call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, response)
}

func authenticationResponse(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (AuthenticationResponse, error) {
	reason, err := authenticationSupport(ctx, reader, p)
	if err != nil {
		return AuthenticationResponse{}, err
	}
	response := AuthenticationResponse{
		Enabled: p.Spec.Authentication.Enabled, Supported: reason == AuthSupported, SupportReason: reason, SupportMessage: authMessages[reason],
		Environments: []AuthenticationEnvironment{},
		Message:      "Railgrid Auth identifies approved users. Application middleware and ownership checks must still be implemented and tested.",
	}
	if p.UID != "" {
		response.AppID = string(p.UID) + "/" + bindings.ProductionEnvironment
	}
	for _, env := range p.Spec.Environments {
		for _, b := range env.Bindings {
			if b.Provider != bindings.DevelopmentProvider || b.Kind != appsv1alpha1.ProjectBindingKindProviderResource || b.ResourceRef == nil {
				continue
			}
			entry, err := authenticationEnvironment(ctx, reader, p, env.Name, b)
			if err != nil {
				return AuthenticationResponse{}, err
			}
			response.Environments = append(response.Environments, entry)
		}
	}
	return response, nil
}

func authenticationEnvironment(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, environment string, b appsv1alpha1.ProjectProviderBindingSpec) (AuthenticationEnvironment, error) {
	values, err := bindings.Values(b)
	if err != nil {
		return AuthenticationEnvironment{}, err
	}
	entry := AuthenticationEnvironment{Environment: environment, Instance: bindings.ResourceName(p, b, values), Reason: "runtime_not_ready"}
	instance := &unstructured.Unstructured{}
	instance.SetAPIVersion(b.ResourceRef.APIVersion)
	instance.SetKind(b.ResourceRef.Kind)
	if err := reader.Get(ctx, client.ObjectKey{Name: entry.Instance}, instance); err != nil {
		if apierrors.IsNotFound(err) {
			return entry, nil
		}
		return AuthenticationEnvironment{}, fmt.Errorf("reading the Instance %s: %w", entry.Instance, err)
	}
	entry.RuntimeExists = true
	on, _, _ := unstructured.NestedBool(instance.Object, "spec", "values", bindings.AuthEnabledField)
	appID, _, _ := unstructured.NestedString(instance.Object, "spec", "values", bindings.AuthAppIDField)
	observed, _, _ := unstructured.NestedString(instance.Object, "spec", "values", bindings.AuthEnvironmentField)
	uid, _, _ := unstructured.NestedString(instance.Object, "spec", "values", authInstanceUIDField)
	enabled := p.Spec.Authentication.Enabled
	entry.Configured = on == enabled && (!enabled || (appID == string(p.UID)+"/"+environment && observed == environment && uid == string(instance.GetUID())))
	if message, unavailable := bindings.AccessUnavailable(instance); unavailable {
		entry.Message = message
	}
	entry.RuntimeReady = entry.Configured && entry.Message == "" && strings.EqualFold(bindings.Phase(instance), "Ready")
	if entry.RuntimeReady {
		entry.Reason = ""
	} else if !entry.Configured {
		entry.Reason = "configuring"
	}
	return entry, nil
}

// authenticationSupport is whether the project's Template supports Railgrid
// Auth, and if not why: v1's reasons.
func authenticationSupport(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (string, error) {
	template, err := templateOf(ctx, reader, p)
	if apierrors.IsNotFound(err) {
		return AuthMissing, nil
	}
	if err != nil {
		return "", err
	}
	if template == nil {
		return AuthNotSelected, nil
	}
	return TemplateAuthSupport(template), nil
}

// TemplateAuthSupport reads a Template: the version it declares, and the
// capability the infrastructure add-on proved for its current generation.
func TemplateAuthSupport(template *unstructured.Unstructured) string {
	declaration, found, err := unstructured.NestedMap(template.Object, "spec", "railgridAuth")
	if err != nil {
		return AuthInvalid
	}
	if !found {
		return AuthNotDeclared
	}
	version, _ := declaration["version"].(string)
	if len(version) < 2 || version[0] != 'v' {
		return AuthInvalid
	}
	if version != authCapabilityVersion {
		return AuthUnknown
	}
	generation := template.GetGeneration()
	if template.GetDeletionTimestamp() != nil || generation <= 0 {
		return AuthPending
	}
	observed, _, _ := unstructured.NestedInt64(template.Object, "status", "observedGeneration")
	if observed != generation {
		return AuthPending
	}
	conditions, _, _ := unstructured.NestedSlice(template.Object, "status", "conditions")
	ready := false
	for _, raw := range conditions {
		cond, _ := raw.(map[string]any)
		if cond == nil || cond["type"] != "Ready" {
			continue
		}
		if g, ok, _ := unstructured.NestedInt64(cond, "observedGeneration"); ok && g != generation {
			return AuthPending
		}
		switch cond["status"] {
		case "True":
			ready = true
		case "False":
			if cond["reason"] == "InvalidRailgridAuth" {
				return AuthInvalid
			}
		}
	}
	if !ready {
		return AuthPending
	}
	capabilities, _, _ := unstructured.NestedSlice(template.Object, "status", "capabilities")
	for _, raw := range capabilities {
		capability, _ := raw.(map[string]any)
		if capability != nil && capability["name"] == authCapability && capability["version"] == authCapabilityVersion {
			return AuthSupported
		}
	}
	return AuthInvalid
}

// planAuthenticationGrant is POST authentication-grants {user, appId}: a
// production grant, for a project with Railgrid Auth on. It is
// publishing-grants' grant: the person may then open production, whatever
// its access, and sign in to it.
func planAuthenticationGrant(ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		var req GrantRequest
		if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
			verbs.WriteError(w, r, call, verr)
			return
		}
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if !p.Spec.Authentication.Enabled {
			verbs.WriteError(w, r, call, verbs.BadRequest("enable Railgrid Auth before approving users"))
			return
		}
		if req.AppID != string(p.UID)+"/"+bindings.ProductionEnvironment {
			verbs.WriteError(w, r, call, verbs.BadRequest("appId must identify this Project's production environment"))
			return
		}
		rt, err := production.runtime(r.Context(), call.Workspace.Client, p)
		if errors.Is(err, errNoRuntime) {
			verbs.WriteError(w, r, call, verbs.BadRequest("production is not deployed yet: there is no one to approve sign-in for"))
			return
		}
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		writePlan(w, r, call, p, rt, req.User, ownerLabelValue)
	}
}
