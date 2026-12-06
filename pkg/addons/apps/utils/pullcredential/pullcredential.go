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

// Package pullcredential carries a production Instance's registry credential
// from the code add-on, which mints it, to the infrastructure add-on, which
// mounts it.
//
// Each add-on's Secret claim reaches only the Secrets labelled for it, so
// apps cannot write the Secret infrastructure reads and infrastructure cannot
// read apps'. The credential therefore moves through both add-ons' verbs, as
// apps itself (sdk/verbcall):
//
//  1. Mint calls code's connections/{name}/mint-registry-token.
//  2. SourceSecret is apps' own record of it, under its own label: what the
//     Project reconciler hands over, and renews before it expires.
//  3. HandOver calls infrastructure's instances/{name}/image-pull-credential,
//     which writes infrastructure's own Secret and returns the name the
//     Instance's spec.imagePullSecretRef must carry.
package pullcredential

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

var (
	// ConnectionsGVR is the code kind the mint verb is on.
	ConnectionsGVR = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "connections"}
	// InstancesGVR is the infrastructure kind the hand-over verb is on.
	InstancesGVR = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}
)

const (
	// MintVerb is code's pull-credential verb on connections.
	MintVerb = "mint-registry-token"
	// HandOverVerb is infrastructure's pull-credential verb on instances.
	HandOverVerb = "image-pull-credential"

	// Namespace is where the source Secret lives in the workspace.
	Namespace = "default"
	// DockerConfigKey is the one key of a dockerconfigjson Secret.
	DockerConfigKey = ".dockerconfigjson"
	// ExpiresAtAnnotation records on the source Secret when the credential
	// stops working.
	ExpiresAtAnnotation = "apps.ai.railgrid.ai/registry-token-expires-at"
	// ConnectionAnnotation and ConnectionUIDAnnotation record on the source
	// Secret the Connection the credential was minted from.
	ConnectionAnnotation    = "apps.ai.railgrid.ai/pull-credential-connection"
	ConnectionUIDAnnotation = "apps.ai.railgrid.ai/pull-credential-connection-uid"
	// DigestAnnotation records on the Instance which credential was handed
	// over last, so an unchanged one is not handed over on every pass. It is
	// a hash, never the credential.
	DigestAnnotation = "apps.ai.railgrid.ai/image-pull-credential-digest"

	// RefreshBefore is how long before it expires a credential is minted
	// again: a GitHub App installation token lives about an hour, and a pod
	// rescheduled after it lapsed cannot pull.
	RefreshBefore = 15 * time.Minute
)

// sourceSecretSuffix ends the name of every source Secret.
const sourceSecretSuffix = "-pull-credential"

// SourceSecretName is apps' own Secret holding an Instance's credential.
func SourceSecretName(instance string) string { return instance + sourceSecretSuffix }

// OwnedBy reports whether secret carries an owner reference to the Project
// incarnation uid.
func OwnedBy(secret *unstructured.Unstructured, uid types.UID) bool {
	if uid == "" {
		return false
	}
	for _, ref := range secret.GetOwnerReferences() {
		if ref.Kind == "Project" && ref.UID == uid {
			return true
		}
	}
	return false
}

// IsSourceSecretName reports whether name is a source Secret's.
func IsSourceSecretName(name string) bool { return strings.HasSuffix(name, sourceSecretSuffix) }

// Token is the mint verb's result.
type Token struct {
	Registry  string `json:"registry"`
	Username  string `json:"username"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Scoped    bool   `json:"scoped"`
}

// Mint asks code for a pull credential of the Connection, as apps, in the
// workspace config addresses.
func Mint(ctx context.Context, config *rest.Config, connection, connectionUID string) (Token, error) {
	if strings.TrimSpace(connectionUID) == "" {
		return Token{}, fmt.Errorf("connection %q has no UID to pin the verb to", connection)
	}
	var out Token
	if err := verbcall.Call(ctx, config, ConnectionsGVR, connection, MintVerb, map[string]any{"connectionUID": connectionUID}, &out); err != nil {
		return Token{}, err
	}
	if strings.TrimSpace(out.Token) == "" || strings.TrimSpace(out.Registry) == "" {
		return Token{}, fmt.Errorf("%s: the code add-on returned no credential", MintVerb)
	}
	return out, nil
}

// HandOver gives infrastructure the credential of instance, as apps, in the
// workspace config addresses, and returns the Secret it stored it in.
func HandOver(ctx context.Context, config *rest.Config, instance, dockerConfig, expiresAt string) (string, error) {
	input := map[string]any{"dockerConfigJSON": dockerConfig}
	if expiresAt != "" {
		input["expiresAt"] = expiresAt
	}
	var out struct {
		SecretRef struct {
			Name string `json:"name"`
		} `json:"secretRef"`
	}
	if err := verbcall.Call(ctx, config, InstancesGVR, instance, HandOverVerb, input, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.SecretRef.Name) == "" {
		return "", fmt.Errorf("%s: the infrastructure add-on returned no Secret name", HandOverVerb)
	}
	return strings.TrimSpace(out.SecretRef.Name), nil
}

// DockerConfigJSON renders t as a .dockerconfigjson document.
func DockerConfigJSON(t Token) (string, error) {
	doc, err := json.Marshal(map[string]any{
		"auths": map[string]any{
			t.Registry: map[string]any{
				"username": t.Username,
				"password": t.Token,
				"auth":     base64.StdEncoding.EncodeToString([]byte(t.Username + ":" + t.Token)),
			},
		},
	})
	return string(doc), err
}

// Source is what apps' own Secret records besides the credential.
type Source struct {
	// Name is the Secret's name (SourceSecretName).
	Name string
	// Connection and ConnectionUID are the Connection the credential was
	// minted from at promotion, where the caller's right to it was checked.
	// Renewal mints from this one only: the Project's connectionRef can
	// change after promotion, and the reconciler has no caller to check.
	Connection    string
	ConnectionUID string
	// Owner is the Project, so the credential goes with it.
	Owner *metav1.OwnerReference
}

// SourceSecret is apps' own Secret for t, under its own label, which its
// claim may write and read back.
func SourceSecret(s Source, t Token) (*unstructured.Unstructured, error) {
	if strings.TrimSpace(s.Connection) == "" || strings.TrimSpace(s.ConnectionUID) == "" {
		return nil, fmt.Errorf("pull credential %s records no connection to renew from", s.Name)
	}
	doc, err := DockerConfigJSON(t)
	if err != nil {
		return nil, err
	}
	annotations := map[string]string{ConnectionAnnotation: s.Connection, ConnectionUIDAnnotation: s.ConnectionUID}
	if t.ExpiresAt != "" {
		annotations[ExpiresAtAnnotation] = t.ExpiresAt
	}
	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      s.Name,
			"namespace": Namespace,
			"labels":    map[string]any{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner},
		},
		"type":       "kubernetes.io/dockerconfigjson",
		"stringData": map[string]any{DockerConfigKey: doc},
	}}
	secret.SetAnnotations(annotations)
	if s.Owner != nil {
		secret.SetOwnerReferences([]metav1.OwnerReference{*s.Owner})
	}
	return secret, nil
}

// SourceConnection is the Connection a source Secret's credential was minted
// from; both empty on one that records none.
func SourceConnection(secret *unstructured.Unstructured) (name, uid string) {
	annotations := secret.GetAnnotations()
	return strings.TrimSpace(annotations[ConnectionAnnotation]), strings.TrimSpace(annotations[ConnectionUIDAnnotation])
}

// SourceDockerConfig is the dockerconfigjson of a source Secret, as the API
// server returns it (base64, under data).
func SourceDockerConfig(secret *unstructured.Unstructured) (string, error) {
	encoded, _, _ := unstructured.NestedString(secret.Object, "data", DockerConfigKey)
	if encoded == "" {
		if plain, _, _ := unstructured.NestedString(secret.Object, "stringData", DockerConfigKey); plain != "" {
			return plain, nil
		}
		return "", fmt.Errorf("secret %s has no %s", secret.GetName(), DockerConfigKey)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("secret %s: %s is not base64", secret.GetName(), DockerConfigKey)
	}
	return string(decoded), nil
}

// ExpiresAt is the expiry recorded on a source Secret; ok is false when none
// is, meaning the credential does not rotate. An expiry that does not parse
// is due now.
func ExpiresAt(secret *unstructured.Unstructured) (time.Time, bool) {
	raw := strings.TrimSpace(secret.GetAnnotations()[ExpiresAtAnnotation])
	if raw == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, true
	}
	return at, true
}

// Digest identifies a credential without revealing it.
func Digest(dockerConfig string) string {
	sum := sha256.Sum256([]byte(dockerConfig))
	return hex.EncodeToString(sum[:16])
}
