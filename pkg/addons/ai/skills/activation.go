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

package skills

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// NewActivationSource wraps a system source with the activation one owner
// (a project, an agent) keeps for it: a package is enabled unless its
// activation turns it off. The source stays read-only; only Package.Enabled
// is overlaid, before the catalog computes its digests. disableAll (the
// owner's activations cannot be read) disables every package, so a caller
// fails closed.
func NewActivationSource(source Source, activations map[string]Activation, disableAll bool) (Source, error) {
	if source == nil {
		return nil, errors.New("skill source cannot be nil")
	}
	if source.Scope() != ScopeSystem && source.Scope() != ScopeAddon {
		return nil, fmt.Errorf("activation source requires a system or addon source, got %q", source.Scope())
	}
	return newActivationSource(source, activations, disableAll, false)
}

// NewOptInSource wraps a source of skills an owner does not own, the
// workspace's Skill objects, with the activation that owner keeps for them: a
// package is disabled unless its activation turns it on. A Skill in the
// workspace turns nothing on by being there. disableAll disables every
// package.
func NewOptInSource(source Source, activations map[string]Activation, disableAll bool) (Source, error) {
	if source == nil {
		return nil, errors.New("skill source cannot be nil")
	}
	if source.Scope() == ScopeSystem || source.Scope() == ScopeAddon {
		return nil, fmt.Errorf("an opt-in source cannot be a %s source", source.Scope())
	}
	return newActivationSource(source, activations, disableAll, true)
}

func newActivationSource(source Source, activations map[string]Activation, disableAll, optIn bool) (Source, error) {
	if len(activations) > DefaultMaxPackages*4 {
		return nil, errors.New("skill activation metadata exceeds its bound")
	}
	copyActivations := make(map[string]Activation, len(activations))
	for rawPath, activation := range activations {
		clean, err := cleanPublicPackagePath(rawPath)
		if err != nil || clean != rawPath || len([]byte(clean)) > 1024 {
			return nil, errors.New("skill activation metadata contains an invalid package identity")
		}
		if len([]byte(activation.Version)) > 128 || len([]byte(activation.Digest)) > 128 {
			return nil, errors.New("skill activation metadata contains oversized provenance")
		}
		copyActivations[clean] = activation
	}
	return &activationSource{source: source, activations: copyActivations, disableAll: disableAll, optIn: optIn}, nil
}

type activationSource struct {
	source      Source
	activations map[string]Activation
	disableAll  bool
	// optIn disables a package without an activation.
	optIn bool
}

func (s *activationSource) Scope() Scope { return s.source.Scope() }

func (s *activationSource) List(ctx context.Context, maxPackages int) (PackageList, error) {
	list, err := s.source.List(ctx, maxPackages)
	if err != nil {
		return PackageList{}, err
	}
	for index := range list.Packages {
		packageEntry := &list.Packages[index]
		if s.disableAll {
			packageEntry.Enabled = false
			packageEntry.EnabledSet = true
			continue
		}
		activation, ok := s.activations[packageEntry.Path]
		if !ok {
			if s.optIn {
				packageEntry.Enabled = false
				packageEntry.EnabledSet = true
			}
			continue
		}
		if !activationMatchesPackageVersion(*packageEntry, activation) {
			packageEntry.Enabled = false
			packageEntry.EnabledSet = true
			list.Warnings = appendBoundedWarning(list.Warnings, Warning{Scope: s.source.Scope(), PackagePath: packageEntry.Path, Code: "activation_stale", Message: "skill activation metadata is stale; package is disabled"}, DefaultMaxWarnings)
			continue
		}
		packageEntry.Enabled = activation.Enabled
		packageEntry.EnabledSet = true
	}
	if s.disableAll {
		list.Warnings = appendBoundedWarning(list.Warnings, Warning{Scope: s.source.Scope(), Code: "activation_metadata_invalid", Message: "skill activation metadata is invalid; packages are disabled"}, DefaultMaxWarnings)
	}
	return list, nil
}

func (s *activationSource) ReadResource(ctx context.Context, packagePath, resourcePath string, opts ResourceReadOptions) (ResourceReadResult, error) {
	return s.source.ReadResource(ctx, packagePath, resourcePath, opts)
}

func activationMatchesPackageVersion(packageEntry Package, activation Activation) bool {
	expected := strings.TrimSpace(activation.Version)
	if expected == "" {
		if digest := strings.TrimSpace(activation.Digest); digest != "" && strings.TrimSpace(packageEntry.Digest) != "" {
			return digest == strings.TrimSpace(packageEntry.Digest)
		}
		return true
	}
	if version := strings.TrimSpace(packageEntry.Version); version != "" {
		if expected != version {
			return false
		}
		if digest := strings.TrimSpace(activation.Digest); digest != "" && strings.TrimSpace(packageEntry.Digest) != "" {
			return digest == strings.TrimSpace(packageEntry.Digest)
		}
		return true
	}
	parsed, err := ParseSkill(packageEntry.SkillContent, DefaultLimits())
	if err != nil {
		return false
	}
	if expected != digestBytes([]byte(parsed.Content)) {
		return false
	}
	if digest := strings.TrimSpace(activation.Digest); digest != "" && strings.TrimSpace(packageEntry.Digest) != "" {
		return digest == strings.TrimSpace(packageEntry.Digest)
	}
	return true
}

// Activation is whether one owner uses one skill package. Version (and
// Digest, where the source declares one) pins the content it was turned on
// for: a package whose content changed since is disabled until it is turned
// on again.
type Activation struct {
	Enabled bool   `json:"enabled"`
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"`
}

// ActivationMatchesPackageVersion rejects activation records for changed packages.
func ActivationMatchesPackageVersion(p Package, a Activation) bool {
	return activationMatchesPackageVersion(p, a)
}
