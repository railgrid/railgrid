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

// Package resolve is how an add-on uses a Model of the ai add-on: given a
// client for the workspace and a Model's name, it follows the Model to its
// ModelProvider and the provider to its Secret, and returns what a request to
// the model needs. It holds nothing: every call reads the workspace as it is.
//
// The client is the caller's. It needs the ai.railgrid.ai kinds and core/v1 in
// its scheme, and has to be able to read the provider's Secret, which carries
// the label railgrid.ai/owner: ai; an add-on's claim on Secrets reaches it
// only if it selects that label.
package resolve

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
)

var (
	// ErrNotFound is a Model, its ModelProvider or the provider's Secret that
	// is not there (or, for the Secret, not visible to the client).
	ErrNotFound = errors.New("not found")
	// ErrNotReady is a Model the add-on found unusable: its Ready condition is
	// False for its current spec. The error says why.
	ErrNotReady = errors.New("not ready")
	// ErrNoDefault is a workspace with no Model marked default.
	ErrNoDefault = errors.New("no default model")
)

// Settings is what a request to a model needs.
type Settings struct {
	// Model is the Model's name, and Provider its ModelProvider's.
	Model    string
	Provider string

	// Type is the provider's type: how it is called, or for claude-code, codex,
	// and antigravity, which harness the credential is for.
	Type aiv1alpha1.ModelProviderType
	// AuthMode says how a harness provider authenticates ("secret" or "host").
	AuthMode aiv1alpha1.ModelProviderAuthMode
	// BaseURL is the API root, the type's default when the provider names
	// none. Empty for a coding-harness credential.
	BaseURL string
	// ModelID is the id sent to the provider.
	ModelID string
	// ReasoningEffort is sent with every request; empty is the provider's
	// default.
	ReasoningEffort string
	// Wire is how the model is called: the Model's, else its provider type's
	// default. Empty for a coding-harness credential.
	Wire aiv1alpha1.ModelWire

	// ContextWindow and MaxOutputTokens are in tokens. When a Model leaves
	// ContextWindow unset, Model applies DefaultContextWindow for recognized
	// model families and leaves unrecognized models at 0 (unknown) so the
	// runtime uses its fallback.
	ContextWindow   int64
	MaxOutputTokens int64
	// InputPerMillion and OutputPerMillion are the price in US dollars per
	// million tokens, as decimal strings; "" is unknown.
	InputPerMillion  string
	OutputPerMillion string

	// SecretKey is the Secret entry the credential came from. For claude-code
	// it says what APIKey is: an oauthToken or an apiKey.
	SecretKey string
	// APIKey is the credential: an API key, a Claude Code token, or Codex's
	// auth.json. Never log it.
	APIKey string
}

// String leaves the credential out, so Settings printed by accident does not
// print it.
func (s Settings) String() string {
	return fmt.Sprintf("model %s (%s %q on provider %s at %q, credential redacted)", s.Model, s.Type, s.ModelID, s.Provider, s.BaseURL)
}

// Provider resolves a ModelProvider name directly (for coding harnesses that
// select raw model IDs from their edge rather than through Model CRs).
func Provider(ctx context.Context, c client.Reader, name string) (Settings, error) {
	var provider aiv1alpha1.ModelProvider
	if err := get(ctx, c, types.NamespacedName{Name: name}, &provider, "model provider"); err != nil {
		return Settings{}, err
	}
	if provider.DeletionTimestamp != nil {
		return Settings{}, fmt.Errorf("model provider %q is being deleted: %w", name, ErrNotFound)
	}
	if ready := apimeta.FindStatusCondition(provider.Status.Conditions, aiv1alpha1.ConditionReady); ready != nil &&
		ready.Status == metav1.ConditionFalse && ready.ObservedGeneration == provider.Generation {
		return Settings{}, fmt.Errorf("model provider %q: %s: %w", name, ready.Message, ErrNotReady)
	}
	credential, secretKey, err := resolveProvider(ctx, c, &provider, fmt.Sprintf("provider %q", provider.Name))
	if err != nil {
		return Settings{}, err
	}
	return Settings{
		Provider:  provider.Name,
		Type:      provider.Spec.Type,
		AuthMode:  provider.Spec.AuthMode,
		BaseURL:   provider.Spec.Endpoint(),
		Wire:      provider.Spec.Type.DefaultWire(),
		SecretKey: secretKey,
		APIKey:    credential,
	}, nil
}

func resolveProvider(ctx context.Context, c client.Reader, provider *aiv1alpha1.ModelProvider, errPrefix string) (string, string, error) {
	if provider.Spec.AuthMode == aiv1alpha1.ModelProviderAuthHost && !provider.Spec.Type.Harness() {
		return "", "", fmt.Errorf("%s: authMode %q is only supported for harness providers: %w", errPrefix, provider.Spec.AuthMode, ErrNotReady)
	}
	if provider.Spec.Type.Harness() && !provider.Spec.HostAuth() {
		return "", "", fmt.Errorf("%s: harness provider %q requires authMode %q; secret-backed harness credentials are not supported: %w", errPrefix, provider.Spec.Type, aiv1alpha1.ModelProviderAuthHost, ErrNotReady)
	}
	if provider.Spec.HostAuth() {
		return "", "", nil
	}
	if provider.Spec.SecretRef == nil || provider.Spec.SecretRef.Name == "" {
		return "", "", fmt.Errorf("%s: secretRef is unset: %w", errPrefix, ErrNotReady)
	}
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: provider.Spec.SecretRef.Name}
	if err := get(ctx, c, key, &secret, "secret"); err != nil {
		return "", "", fmt.Errorf("%s: %w", errPrefix, err)
	}
	if err := aiv1alpha1.SecretAllowedForModelProvider(&secret, provider.Name, provider.UID); err != nil {
		return "", "", fmt.Errorf("%s: %s: %w", errPrefix, err.Error(), ErrNotReady)
	}
	credential, err := probe.Credential(provider.Spec, &secret)
	if err != nil {
		return "", "", fmt.Errorf("%s: %s: %w", errPrefix, err.Error(), ErrNotReady)
	}
	return credential, provider.Spec.SecretKey(), nil
}

// Model resolves the Model name to the settings of a request to it.
func Model(ctx context.Context, c client.Reader, name string) (Settings, error) {
	var model aiv1alpha1.Model
	if err := get(ctx, c, types.NamespacedName{Name: name}, &model, "model"); err != nil {
		return Settings{}, err
	}
	if model.DeletionTimestamp != nil {
		return Settings{}, fmt.Errorf("model %q is being deleted: %w", name, ErrNotFound)
	}
	// A verdict on an older spec says nothing about this one; the reconciler
	// has not caught up, and the request may as well find out.
	if ready := apimeta.FindStatusCondition(model.Status.Conditions, aiv1alpha1.ConditionReady); ready != nil &&
		ready.Status == metav1.ConditionFalse && ready.ObservedGeneration == model.Generation {
		return Settings{}, fmt.Errorf("model %q: %s: %w", name, ready.Message, ErrNotReady)
	}

	var provider aiv1alpha1.ModelProvider
	if err := get(ctx, c, types.NamespacedName{Name: model.Spec.ProviderRef.Name}, &provider, "model provider"); err != nil {
		return Settings{}, fmt.Errorf("model %q: %w", name, err)
	}
	credential, secretKey, err := resolveProvider(ctx, c, &provider, fmt.Sprintf("model %q, provider %q", name, provider.Name))
	if err != nil {
		return Settings{}, err
	}
	settings := Settings{
		Model:           model.Name,
		Provider:        provider.Name,
		Type:            provider.Spec.Type,
		AuthMode:        provider.Spec.AuthMode,
		BaseURL:         provider.Spec.Endpoint(),
		ModelID:         model.Spec.Model,
		ReasoningEffort: model.Spec.ReasoningEffort,
		Wire:            model.Spec.Wire,
		ContextWindow:   model.Spec.ContextWindow,
		MaxOutputTokens: model.Spec.MaxOutputTokens,
		SecretKey:       secretKey,
		APIKey:          credential,
	}
	if settings.ContextWindow <= 0 {
		settings.ContextWindow = DefaultContextWindow(provider.Spec.Type, model.Spec.Model)
	}
	if settings.Wire == "" || provider.Spec.Type.Harness() {
		settings.Wire = provider.Spec.Type.DefaultWire()
	}
	if price := model.Spec.Price; price != nil {
		settings.InputPerMillion, settings.OutputPerMillion = price.InputPerMillion, price.OutputPerMillion
	}
	return settings, nil
}

// Default is the name of the workspace's default Model: the one DefaultOf
// picks among those that c lists.
func Default(ctx context.Context, c client.Reader) (string, error) {
	var models aiv1alpha1.ModelList
	if err := c.List(ctx, &models); err != nil {
		return "", fmt.Errorf("listing models: %w", err)
	}
	if model := DefaultOf(models.Items); model != nil {
		return model.Name, nil
	}
	return "", ErrNoDefault
}

// DefaultOf is the Model of models the workspace honours as its default, or
// nil: of the ones marked default and not being deleted, the oldest, and of
// equally old ones the first by name. The reconciler reports the same choice
// on each Model's Default condition.
func DefaultOf(models []aiv1alpha1.Model) *aiv1alpha1.Model {
	var honoured *aiv1alpha1.Model
	for i := range models {
		m := &models[i]
		if !m.Spec.Default || m.DeletionTimestamp != nil {
			continue
		}
		if honoured == nil || older(m, honoured) {
			honoured = m
		}
	}
	return honoured
}

func older(a, b *aiv1alpha1.Model) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

func get(ctx context.Context, c client.Reader, key types.NamespacedName, obj client.Object, what string) error {
	err := c.Get(ctx, key, obj)
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%s %q: %w", what, key.Name, ErrNotFound)
	case err != nil:
		return fmt.Errorf("reading %s %q: %w", what, key.Name, err)
	}
	return nil
}
