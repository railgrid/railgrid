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
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// The actions-credential verb.
//
// A running application calls its project's actions with a short-lived
// token another add-on mints (the Apps add-on, for its Project's ServiceAccount).
// That add-on cannot reach the runtime cluster, and the token must not ride
// on the Instance, where everyone who reads the Instance would see it. So it
// is handed over here, and this add-on keeps it as its own Secret in the
// tenant workspace, owned by the Instance (the same shape as the
// image-pull-credential verb). That Secret is the one record of the token:
// the instance controller bridges it into the Instance's runtime namespace,
// restores it there when the namespace is recreated, and removes the runtime
// copy when the tenant Secret goes or the Instance is finalized. The
// development overlay mounts the runtime copy as a volume at
// RAILGRID_ACTIONS_TOKEN_FILE; a refresh replaces it in one write, and the
// kubelet swaps the mounted file for the new one, so the application reads
// the new token without a restart. An empty input clears it: the tenant
// Secret is rewritten without the token (the export claims no delete on
// secrets), and the controller takes the runtime copy away.
//
// The verb writes nothing on the runtime cluster, so it cannot write after the
// Instance was finalized: a hand-over that races a deletion lands on a Secret
// the Instance owns, which kcp collects with it.
//
// The token is never logged, never put into an error and never answered.

const (
	// actionsCredentialMaxInputBytes bounds the request.
	actionsCredentialMaxInputBytes = 32 << 10
	// actionsCredentialMaxTokenBytes bounds the token: a ServiceAccount
	// token is a JWT of one or two kilobytes.
	actionsCredentialMaxTokenBytes = 16 << 10
	// actionsCredentialExpiresAnnotation records on the Secret when the token
	// stops working. The controller copies it onto the runtime Secret.
	actionsCredentialExpiresAnnotation = infrav1alpha1.ActionsCredentialExpiresAnnotation
)

// ActionsCredentialInput is the verb's input. A token with its expiry stores
// it; neither clears it.
type ActionsCredentialInput struct {
	// Token is the bearer token the application sends.
	Token string `json:"token,omitempty"`
	// ExpiresAt is when the token stops working (RFC 3339).
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// ActionsCredentialResult is the verb's result.
type ActionsCredentialResult struct {
	// Stored says a token is in place; false after a clear.
	Stored bool `json:"stored"`
	// ExpiresAt is the stored token's expiry.
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// serveActionsCredential stores or clears the Instance's actions credential
// as the add-on's own tenant Secret. provider acts as the add-on in the
// request's workspace.
func (h *Server) serveActionsCredential(w http.ResponseWriter, r *http.Request, provider dynamic.Interface, caller user.Info, req verbRequest, instance *unstructured.Unstructured) {
	env := newEnvelope(r, infrav1alpha1.ActionsCredentialVerb, resourceRef{
		APIVersion: instancesGVR.GroupVersion().String(),
		Kind:       "Instance",
		Resource:   instancesGVR.Resource,
		Name:       instance.GetName(),
	})
	env.serve(w, r, actionsCredentialMaxInputBytes, func(ctx context.Context, raw json.RawMessage) (any, *verbError) {
		logger := klog.FromContext(ctx)
		// What the workload runs with is a change to the Instance, so the
		// caller needs update on it, not just the get the server checked.
		allowed, err := h.reviewer.Allowed(ctx, req.Cluster, caller, authorizationv1.ResourceAttributes{
			Group: instancesGVR.Group, Version: instancesGVR.Version, Resource: instancesGVR.Resource,
			Name: instance.GetName(), Verb: "update",
		})
		if err != nil {
			logger.Error(err, "actions-credential access review failed", "instance", instance.GetName())
			return nil, &verbError{Code: "access_review_failed", Message: "could not check access to the instance", Retryable: true}
		}
		if !allowed {
			return nil, &verbError{Code: "forbidden", Message: "updating this instance is not permitted"}
		}

		in, expiresAt, verr := parseActionsCredentialInput(raw, time.Now())
		if verr != nil {
			return nil, verr
		}
		secrets := provider.Resource(tenantSecretsGVR).Namespace(infrav1alpha1.CredentialsNamespace)
		name := infrav1alpha1.ActionsCredentialSecretName(instance.GetName())
		if in.Token == "" {
			if err := clearActionsCredentialSecret(ctx, secrets, instance, name); err != nil {
				logger.Info("actions-credential clear failed", "instance", instance.GetName(), "reason", apierrors.ReasonForError(err))
				return nil, &verbError{Code: "secret_write_failed", Message: "could not clear the actions credential", Retryable: true}
			}
			return ActionsCredentialResult{}, nil
		}
		if err := writeActionsCredentialSecret(ctx, secrets, instance, name, in.Token, expiresAt); err != nil {
			// The reason only: a failed write's message is the API server's,
			// and nothing here should ever quote what was sent.
			logger.Info("actions-credential write failed", "instance", instance.GetName(), "reason", apierrors.ReasonForError(err))
			return nil, &verbError{Code: "secret_write_failed", Message: "could not store the actions credential", Retryable: true}
		}
		return ActionsCredentialResult{Stored: true, ExpiresAt: expiresAt.UTC().Format(time.RFC3339)}, nil
	})
}

// parseActionsCredentialInput checks the input: an object that is empty (a
// clear) or carries a token and the future it expires in. An error says what
// is wrong, never what was sent.
func parseActionsCredentialInput(raw json.RawMessage, now time.Time) (ActionsCredentialInput, time.Time, *verbError) {
	var in ActionsCredentialInput
	shape := &verbError{Code: "invalid_input", Message: "input must be {token, expiresAt} to store a token, or {} to clear it"}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return in, time.Time{}, shape
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, time.Time{}, shape
	}
	if in.Token == "" {
		if in.ExpiresAt != "" {
			return in, time.Time{}, shape
		}
		return in, time.Time{}, nil
	}
	if len(in.Token) > actionsCredentialMaxTokenBytes {
		return in, time.Time{}, &verbError{Code: "invalid_input", Message: "the token is too large"}
	}
	for i := 0; i < len(in.Token); i++ {
		if c := in.Token[i]; c < 0x21 || c > 0x7e {
			return in, time.Time{}, &verbError{Code: "invalid_input", Message: "the token must be a bearer token: printable ASCII without spaces"}
		}
	}
	expiresAt, err := time.Parse(time.RFC3339, in.ExpiresAt)
	if err != nil {
		return in, time.Time{}, &verbError{Code: "invalid_input", Message: "expiresAt must be an RFC 3339 timestamp"}
	}
	if !expiresAt.After(now) {
		return in, time.Time{}, &verbError{Code: "invalid_input", Message: "expiresAt is in the past"}
	}
	return in, expiresAt, nil
}

// writeActionsCredentialSecret creates or replaces the Instance's actions
// credential Secret in one write. It carries the add-on's owner label (the
// export's secrets claim sees nothing else) and an ownerReference to the
// Instance, so deleting the Instance collects it.
func writeActionsCredentialSecret(ctx context.Context, secrets dynamic.ResourceInterface, instance *unstructured.Unstructured, name, token string, expiresAt time.Time) error {
	desired := actionsCredentialSecret(instance, name)
	desired.SetAnnotations(map[string]string{actionsCredentialExpiresAnnotation: expiresAt.UTC().Format(time.RFC3339)})
	desired.Object["stringData"] = map[string]any{kro.ActionsCredentialKey: token}
	existing, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	_, err = secrets.Update(ctx, desired, metav1.UpdateOptions{})
	return err
}

// clearActionsCredentialSecret empties the Instance's actions credential
// Secret: it is replaced by one without the token key or its expiry, and the
// controller withdraws the runtime copy of a Secret without a token. It is
// cleared by update, not deleted, because the export's secrets claim grants
// no delete; kcp collects the empty Secret with the Instance. None there is
// nothing to clear.
func clearActionsCredentialSecret(ctx context.Context, secrets dynamic.ResourceInterface, instance *unstructured.Unstructured, name string) error {
	existing, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if data, _, _ := unstructured.NestedMap(existing.Object, "data"); len(data) == 0 && len(existing.GetAnnotations()) == 0 {
		return nil
	}
	desired := actionsCredentialSecret(instance, name)
	desired.SetResourceVersion(existing.GetResourceVersion())
	_, err = secrets.Update(ctx, desired, metav1.UpdateOptions{})
	return err
}

// actionsCredentialSecret is the Instance's actions credential Secret
// without its token: name, owner label, ownerReference and type.
func actionsCredentialSecret(instance *unstructured.Unstructured, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      name,
			"namespace": infrav1alpha1.CredentialsNamespace,
			"labels":    map[string]any{infrav1alpha1.OwnerLabel: infrav1alpha1.Owner},
			"ownerReferences": []any{map[string]any{
				"apiVersion": instancesGVR.GroupVersion().String(),
				"kind":       "Instance",
				"name":       instance.GetName(),
				"uid":        string(instance.GetUID()),
			}},
		},
		"type": string(corev1.SecretTypeOpaque),
	}}
}
