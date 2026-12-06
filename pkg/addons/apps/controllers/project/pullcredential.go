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

package project

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
)

// pullCredentialOutput is the binding status output that says what is wrong
// with its pull credential.
const pullCredentialOutput = "imagePullCredential"

var (
	secretGVK     = schema.GroupVersionKind{Version: "v1", Kind: "Secret"}
	connectionGVK = pullcredential.ConnectionsGVR.GroupVersion().WithKind("Connection")
)

// Workspace is what the pull-credential hand-over needs of a workspace: its
// client, and the client config the verbs are called on, as the add-on. The
// source Secret and the Connection are read unstructured, which the client
// reads from kcp rather than from a cache: they are read when needed and
// never watched.
type Workspace interface {
	GetClient() client.Client
	GetConfig() *rest.Config
}

// pullCredentialResult is what one hand-over pass decided.
type pullCredentialResult struct {
	// problem is shown on the binding's status; empty when all is well.
	problem string
	// retry asks for the controller's backoff: a call failed and may not
	// fail again.
	retry bool
	// refreshIn is when the credential is to be minted again; zero when it
	// does not expire.
	refreshIn time.Duration
}

// ensurePullCredential gets a binding's pull credential onto its Instance.
//
// The binding's imagePullSecretRef names the add-on's own Secret, written at
// promotion (where the caller's promote was authorized) and owned by the
// Project; it is renewed here from its own record. infrastructure cannot read it, so its contents are handed to
// infrastructure's image-pull-credential verb, which stores its own copy and
// returns the name the Instance's spec.imagePullSecretRef carries. The
// credential is minted again before it expires.
//
// Every fact lives on an object: the credential and its expiry on the source
// Secret, the hand-over on the Instance (the reference, and a digest of what
// was handed over). A pass that finds them in step does nothing.
func ensurePullCredential(ctx context.Context, ws Workspace, p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec, inst *unstructured.Unstructured) pullCredentialResult {
	ref := binding.ImagePullSecretRef
	if ref == nil || strings.TrimSpace(ref.Name) == "" || inst == nil {
		return pullCredentialResult{}
	}
	source := &unstructured.Unstructured{}
	source.SetGroupVersionKind(secretGVK)
	key := types.NamespacedName{Namespace: pullcredential.Namespace, Name: strings.TrimSpace(ref.Name)}
	// Only the Secret promotion names for this Instance, and owned by this
	// Project incarnation, is read, handed over and renewed.
	if key.Name != pullcredential.SourceSecretName(inst.GetName()) {
		return pullCredentialResult{problem: fmt.Sprintf("the pull credential must be Secret %s; promote again", pullcredential.SourceSecretName(inst.GetName()))}
	}
	if err := ws.GetClient().Get(ctx, key, source); err != nil {
		if apierrors.IsNotFound(err) {
			return pullCredentialResult{problem: fmt.Sprintf("there is no pull credential in Secret %s; promote again to renew it", key.Name)}
		}
		return pullCredentialResult{problem: "reading the pull credential: " + err.Error(), retry: true}
	}
	if !pullcredential.OwnedBy(source, p.UID) {
		return pullCredentialResult{problem: fmt.Sprintf("Secret %s is not this project's pull credential; promote again", key.Name)}
	}

	expiresAt, expires := pullcredential.ExpiresAt(source)
	if expires && time.Until(expiresAt) < pullcredential.RefreshBefore {
		renewed, err := renewPullCredential(ctx, ws, source)
		if err != nil {
			return pullCredentialResult{problem: "renewing the pull credential: " + err.Error(), retry: true}
		}
		source = renewed
		expiresAt, expires = pullcredential.ExpiresAt(source)
	}

	dockerConfig, err := pullcredential.SourceDockerConfig(source)
	if err != nil {
		return pullCredentialResult{problem: err.Error()}
	}
	result := pullCredentialResult{}
	if expires {
		result.refreshIn = max(time.Until(expiresAt)-pullcredential.RefreshBefore, time.Minute)
	}

	digest := pullcredential.Digest(dockerConfig)
	current, _, _ := unstructured.NestedString(inst.Object, "spec", "imagePullSecretRef", "name")
	if current != "" && inst.GetAnnotations()[pullcredential.DigestAnnotation] == digest && !pullSecretMissing(inst) {
		return result
	}
	name, err := pullcredential.HandOver(ctx, ws.GetConfig(), inst.GetName(), dockerConfig, source.GetAnnotations()[pullcredential.ExpiresAtAnnotation])
	if err != nil {
		return pullCredentialResult{problem: "handing the pull credential to infrastructure: " + err.Error(), retry: true, refreshIn: result.refreshIn}
	}
	if err := setPullSecretRef(ctx, ws.GetClient(), inst, name, digest); err != nil {
		return pullCredentialResult{problem: "naming the pull credential on the Instance: " + err.Error(), retry: true, refreshIn: result.refreshIn}
	}
	return result
}

// renewPullCredential mints a new credential from the Connection the current
// one was minted from, and writes it into the source Secret.
//
// It never follows the Project's connectionRef: promotion checked the
// caller's right to the Connection it minted from, and this runs with no
// caller, so following a connectionRef changed since would let anyone who
// may update the Project mint from a Connection they cannot read. A
// Connection deleted and created again is another one; its UID stops
// renewal. Promoting again checks again.
func renewPullCredential(ctx context.Context, ws Workspace, source *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	name, uid := pullcredential.SourceConnection(source)
	if name == "" || uid == "" {
		return nil, fmt.Errorf("the pull credential records no connection to renew from; promote again")
	}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(connectionGVK)
	if err := ws.GetClient().Get(ctx, types.NamespacedName{Name: name}, conn); err != nil {
		return nil, fmt.Errorf("reading connection %q: %w", name, err)
	}
	if string(conn.GetUID()) != uid {
		return nil, fmt.Errorf("connection %q was replaced after the project was promoted; promote again", name)
	}
	token, err := pullcredential.Mint(ctx, ws.GetConfig(), name, uid)
	if err != nil {
		return nil, err
	}
	desired, err := pullcredential.SourceSecret(pullcredential.Source{Name: source.GetName(), Connection: name, ConnectionUID: uid}, token)
	if err != nil {
		return nil, err
	}
	// Keep the owner promotion set, so renewal never orphans the Secret.
	desired.SetOwnerReferences(source.GetOwnerReferences())
	desired.SetResourceVersion(source.GetResourceVersion())
	if err := ws.GetClient().Update(ctx, desired); err != nil {
		return nil, err
	}
	return desired, nil
}

// pullSecretMissing reports whether infrastructure says the pull Secret the
// Instance names is gone, so it is handed over again. infrastructure uses
// the same reason for a missing OIDC bridge Secret, which no hand-over
// fixes, so the message has to name the pull reference.
func pullSecretMissing(inst *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(inst.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != "SecretsBridged" {
			continue
		}
		message, _ := condition["message"].(string)
		return condition["status"] == "False" && condition["reason"] == "SecretRefNotFound" &&
			strings.HasPrefix(message, "spec.imagePullSecretRef ")
	}
	return false
}

// setPullSecretRef names infrastructure's Secret on the Instance and records
// which credential it holds.
func setPullSecretRef(ctx context.Context, c client.Client, inst *unstructured.Unstructured, name, digest string) error {
	for attempt := 1; ; attempt++ {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(inst.GroupVersionKind())
		if err := c.Get(ctx, types.NamespacedName{Name: inst.GetName()}, current); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(current.Object, name, "spec", "imagePullSecretRef", "name"); err != nil {
			return err
		}
		annotations := current.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[pullcredential.DigestAnnotation] = digest
		current.SetAnnotations(annotations)
		err := c.Update(ctx, current)
		if err == nil {
			inst.Object = current.Object
			return nil
		}
		if !apierrors.IsConflict(err) || attempt >= convergeAttempts {
			return err
		}
	}
}
