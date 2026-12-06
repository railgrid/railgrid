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

package integrations

// The verbs' requests and answers, App Studio's.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// AddRequest attaches an integration (POST integrations).
type AddRequest struct {
	Environment     string                                         `json:"environment,omitempty"`
	Alias           string                                         `json:"alias"`
	Provider        string                                         `json:"provider"`
	Kind            appsv1alpha1.ProjectBindingKind                `json:"kind,omitempty"`
	ResourceRef     *appsv1alpha1.ProjectProviderResourceReference `json:"resourceRef"`
	ConsentAccepted bool                                           `json:"consentAccepted,omitempty"`
	AllowedActions  []appsv1alpha1.ProjectProviderActionSpec       `json:"allowedActions,omitempty"`
	// Actions is AllowedActions under the name clients that speak of
	// actions use; the two are one declaration.
	Actions []appsv1alpha1.ProjectProviderActionSpec `json:"actions,omitempty"`
}

// PatchRequest is an integration's whole declaration of actions (PATCH
// integrations/<alias>).
type PatchRequest struct {
	ConsentAccepted bool                                     `json:"consentAccepted,omitempty"`
	AllowedActions  []appsv1alpha1.ProjectProviderActionSpec `json:"allowedActions,omitempty"`
	Actions         []appsv1alpha1.ProjectProviderActionSpec `json:"actions,omitempty"`
}

// InvokeRequest calls an action of an integration (POST
// integration-actions/<alias>).
type InvokeRequest struct {
	Action        string          `json:"action"`
	ActionVersion string          `json:"actionVersion,omitempty"`
	Version       string          `json:"version,omitempty"`
	Input         json.RawMessage `json:"input,omitempty"`
	// Body is sent as the request body as it is, in place of {"input":
	// input}: for the add-ons whose verbs take their request as the whole
	// body (agents, infrastructure's runtime verbs). The two are exclusive.
	Body json.RawMessage `json:"body,omitempty"`
}

// View is one integration as the verbs answer it.
type View struct {
	Environment    string                                         `json:"environment"`
	Alias          string                                         `json:"alias"`
	Provider       string                                         `json:"provider"`
	Kind           appsv1alpha1.ProjectBindingKind                `json:"kind"`
	ResourceRef    *appsv1alpha1.ProjectProviderResourceReference `json:"resourceRef,omitempty"`
	AllowedActions []appsv1alpha1.ProjectProviderActionSpec       `json:"allowedActions"`
	Phase          string                                         `json:"phase,omitempty"`
}

// ViewOf is a located integration's view, in phase.
func ViewOf(l Located, phase string) View {
	actions := make([]appsv1alpha1.ProjectProviderActionSpec, 0, len(l.Binding.AllowedActions))
	for _, a := range l.Binding.AllowedActions {
		actions = append(actions, *a.DeepCopy())
	}
	return View{
		Environment: l.Environment, Alias: l.Binding.Name, Provider: l.Binding.Provider, Kind: l.Binding.Kind,
		ResourceRef: l.Binding.ResourceRef.DeepCopy(), AllowedActions: actions, Phase: phase,
	}
}

// Candidate is an object a project could integrate with, and the actions it
// could be granted on it (App Studio's available integration).
type Candidate struct {
	Environment string                                         `json:"environment"`
	Alias       string                                         `json:"alias"`
	Provider    string                                         `json:"provider"`
	Kind        appsv1alpha1.ProjectBindingKind                `json:"kind"`
	ResourceRef *appsv1alpha1.ProjectProviderResourceReference `json:"resourceRef"`
	Actions     []Action                                       `json:"actions"`
	Phase       string                                         `json:"phase"`
}

// DiscoveryIssue is something discovery could not read.
type DiscoveryIssue struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Provider string `json:"provider,omitempty"`
	Resource string `json:"resource,omitempty"`
}

// The states of discovery.
const (
	DiscoveryAvailable   = "available"
	DiscoveryPartial     = "partial"
	DiscoveryUnavailable = "unavailable"
)

// DiscoveryStatus says how complete the catalog and the candidates are.
type DiscoveryStatus struct {
	State  string           `json:"state"`
	Issues []DiscoveryIssue `json:"issues"`
}

// Runtime says whether the application can call its approved actions: the
// address it calls them at, and whether a credential reaches it.
type Runtime struct {
	// BaseURL is RAILGRID_ACTIONS_BASE_URL: the project's
	// integration-actions verb, as the application reaches kcp. Empty when
	// the add-on knows no such address (RAILGRID_ACTIONS_EXTERNAL_URL).
	BaseURL string `json:"baseURL,omitempty"`
	// TokenExpiresAt is when the token last handed to the development
	// sandbox expires; the add-on hands it a new one before then.
	TokenExpiresAt string `json:"tokenExpiresAt,omitempty"`
	// Delivered says a token that has not expired reaches the running
	// application, at RAILGRID_ACTIONS_TOKEN_FILE.
	Delivered bool   `json:"delivered"`
	Message   string `json:"message,omitempty"`
}

// ListResponse is GET integrations: the project's integrations, what it
// could integrate with, how complete that is, the bound add-ons' catalog,
// and the application's runtime.
type ListResponse struct {
	Items     []View          `json:"items"`
	Available []Candidate     `json:"available"`
	Discovery DiscoveryStatus `json:"discovery"`
	Providers []Entry         `json:"providers"`
	// Listed are the resources ("<group>/<resource>") whose objects the
	// add-on listed for Available; the console lists the others' as the
	// person, since the add-on's export does not reach their kinds.
	Listed  []string `json:"listed"`
	Runtime Runtime  `json:"runtime"`
}

// SortViews orders views by environment and alias.
func SortViews(views []View) {
	sort.Slice(views, func(i, j int) bool {
		if views[i].Environment != views[j].Environment {
			return views[i].Environment < views[j].Environment
		}
		return views[i].Alias < views[j].Alias
	})
}

// forbiddenInputKeys are the keys an action's input may not carry anywhere:
// the binding names the add-on, the object and the identity, and a nested
// map must not name a second target, a credential or a route.
var forbiddenInputKeys = map[string]bool{
	"action": true, "actionversion": true, "version": true,
	"provider": true, "providername": true, "providerref": true, "providerreference": true,
	"providerurl": true, "providerbaseurl": true, "huburl": true,
	"resourceref": true, "resource": true, "resourceid": true, "resourcename": true,
	"tableref": true, "apiversion": true, "kind": true, "namespace": true,
	"tenant": true, "tenantpath": true, "cluster": true, "clusterid": true,
	"credential": true, "credentials": true, "token": true, "accesstoken": true,
	"bearertoken": true, "authorization": true,
}

// NormalizeInput is an action's input: one JSON value, {} when there is
// none, with no key that names a target, a route or a credential.
func NormalizeInput(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, invalid("invalid action input: %v", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, invalid("invalid action input: more than one JSON value")
	}
	if err := checkInput(value, "input"); err != nil {
		return nil, err
	}
	return json.RawMessage(trimmed), nil
}

func checkInput(value any, path string) error {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			canonical := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(strings.TrimSpace(key)))
			if forbiddenInputKeys[canonical] {
				return invalid("action input field %q cannot override the integration's add-on, object or identity", path+"."+key)
			}
			if err := checkInput(child, path+"."+key); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range value {
			if err := checkInput(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}
