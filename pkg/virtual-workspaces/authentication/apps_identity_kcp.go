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

package authentication

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

// AppIdentity reads the Instance's Railgrid Auth inputs, the UID the
// infrastructure add-on stamped, and its host.
func (k *KCPApps) AppIdentity(ctx context.Context, cluster, name string) (IdentityApp, error) {
	client, err := dynamic.NewForConfig(k.at(cluster))
	if err != nil {
		return IdentityApp{}, err
	}
	instance, err := client.Resource(appInstancesGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return IdentityApp{}, ErrNoApp
	}
	if err != nil {
		return IdentityApp{}, err
	}
	return identityAppOf(instance)
}

func identityAppOf(instance *unstructured.Unstructured) (IdentityApp, error) {
	host, err := appHost(instance)
	if err != nil {
		return IdentityApp{}, err
	}
	enabled, _, _ := unstructured.NestedBool(instance.Object, "spec", "values", identityEnabledField)
	appID, _, _ := unstructured.NestedString(instance.Object, "spec", "values", identityAppIDField)
	environment, _, _ := unstructured.NestedString(instance.Object, "spec", "values", identityEnvironmentField)
	uid, _, _ := unstructured.NestedString(instance.Object, "spec", "values", identityInstanceUIDField)
	return IdentityApp{Enabled: enabled, AppID: appID, Environment: environment, InstanceUID: uid, Host: host}, nil
}

// The Secret the hub keeps its Railgrid Auth keys in.
const (
	IdentityKeysSecretName      = "railgrid-app-identity-keys"
	IdentityKeysSecretNamespace = "railgrid-hub"

	// identitySigningSeedKey is the signing key's Ed25519 seed.
	identitySigningSeedKey = "signing.seed"
	// identityPreviousKey holds the public keys rotated out, concatenated.
	identityPreviousKey = "signing.previous"
	// identitySubjectKey derives subjects. It is never rotated.
	identitySubjectKey = "subject.key"
)

// KCPIdentityKeys keeps the keys in a Secret of the hub's own workspace
// (IdentityKeysSecretNamespace/IdentityKeysSecretName), created with fresh
// keys by Ensure when a hub starts. Every replica ensures and reads the same
// Secret, and the first to create it wins. Reading never writes.
//
// Rotation: put the current signing key's public half at the end of
// signing.previous (32 bytes each) and a new 32-byte seed in signing.seed.
// Within identityKeyCacheTTL every hub signs with the new key and publishes
// both; a gate meeting an unknown key fetches the JWKS again. Drop the old
// public key once identityAssertionTTL plus the gates' five-minute JWKS cache
// have passed. subject.key is never rotated: it would change every person's
// subject in every app.
type KCPIdentityKeys struct {
	client kubernetes.Interface
	random io.Reader
}

// NewKCPIdentityKeys keeps the keys in the workspace config addresses.
func NewKCPIdentityKeys(config *rest.Config) (*KCPIdentityKeys, error) {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return &KCPIdentityKeys{client: client, random: rand.Reader}, nil
}

// Ensure creates the Secret with fresh keys when there is none, and leaves
// one that is there alone. The hub runs it at start, on every replica, after
// the bootstrap has made the namespace.
func (k *KCPIdentityKeys) Ensure(ctx context.Context) error {
	secrets := k.client.CoreV1().Secrets(IdentityKeysSecretNamespace)
	if _, err := secrets.Get(ctx, IdentityKeysSecretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		if err != nil {
			return fmt.Errorf("reading the app identity keys: %w", err)
		}
		return nil
	}
	fresh, err := k.generate()
	if err != nil {
		return err
	}
	if _, err := secrets.Create(ctx, fresh, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the app identity keys: %w", err)
	}
	return nil
}

// Keys reads the Secret. One that is not there is an error: Ensure makes it.
func (k *KCPIdentityKeys) Keys(ctx context.Context) (IdentityKeySet, error) {
	secret, err := k.client.CoreV1().Secrets(IdentityKeysSecretNamespace).Get(ctx, IdentityKeysSecretName, metav1.GetOptions{})
	if err != nil {
		return IdentityKeySet{}, fmt.Errorf("reading the app identity keys: %w", err)
	}
	return identityKeysFromSecret(secret)
}

func (k *KCPIdentityKeys) generate() (*corev1.Secret, error) {
	seed := make([]byte, ed25519.SeedSize)
	subject := make([]byte, 32)
	if _, err := io.ReadFull(k.random, seed); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(k.random, subject); err != nil {
		return nil, err
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: IdentityKeysSecretName, Namespace: IdentityKeysSecretNamespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{identitySigningSeedKey: seed, identitySubjectKey: subject},
	}, nil
}

func identityKeysFromSecret(secret *corev1.Secret) (IdentityKeySet, error) {
	seed := secret.Data[identitySigningSeedKey]
	subject := secret.Data[identitySubjectKey]
	previous := secret.Data[identityPreviousKey]
	if len(seed) != ed25519.SeedSize || len(subject) < 32 || len(previous)%ed25519.PublicKeySize != 0 {
		return IdentityKeySet{}, errIdentityKeys
	}
	keys := IdentityKeySet{Signing: ed25519.NewKeyFromSeed(seed), Subject: bytes.Clone(subject)}
	for i := 0; i < len(previous); i += ed25519.PublicKeySize {
		keys.Previous = append(keys.Previous, ed25519.PublicKey(bytes.Clone(previous[i:i+ed25519.PublicKeySize])))
	}
	return keys, nil
}

// TenancyIdentityAccounts finds accounts among the hub's Users.
func TenancyIdentityAccounts(users tenancyclient.UsersGetter) IdentityAccounts {
	return func(ctx context.Context, rbacIdentity string) (IdentityAccount, bool, error) {
		if strings.TrimSpace(rbacIdentity) == "" {
			return IdentityAccount{}, false, nil
		}
		u, err := identity.FindUserByRBACIdentity(ctx, users, rbacIdentity)
		if err != nil || u == nil {
			return IdentityAccount{}, false, err
		}
		if u.DeletionTimestamp != nil {
			return IdentityAccount{}, false, nil
		}
		return IdentityAccount{ID: u.Name, Email: u.Spec.Email, DisplayName: u.Spec.Name}, true, nil
	}
}
