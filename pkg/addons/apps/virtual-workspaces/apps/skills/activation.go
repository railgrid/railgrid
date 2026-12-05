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

// A project's activations: which skills it uses. They are a file of its
// working copy, as App Studio kept them, so they are committed with the
// source, restored with it, and travel with the repository.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"

	"k8s.io/klog/v2"

	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// MetadataPath is the working-copy file a project's activations are kept in.
const MetadataPath = ".agents/skills/.railgrid-catalog.json"

const metadataVersion = 1

// metadata is a project's activations.
type metadata struct {
	Version int `json:"version"`
	// Packages is the workspace's Skills the project uses, by name. A Skill
	// with no entry is off.
	Packages map[string]aiskills.Activation `json:"packages,omitempty"`
	// System is the project's overrides of the bundled skills, by package
	// path. A bundled skill with no entry is on. It is a map of its own
	// because a Skill may be named like a bundled package.
	System map[string]aiskills.Activation `json:"system,omitempty"`
}

func newMetadata() metadata {
	return metadata{Version: metadataVersion, Packages: map[string]aiskills.Activation{}, System: map[string]aiskills.Activation{}}
}

var errMetadataInvalid = errors.New("project skill metadata is invalid")

// readMetadata reads a project's activations, and the version of the file to
// replace it at ("" when there is none). No file is no activations. A file
// that cannot be read as activations is an error, and the caller disables
// every skill rather than guess.
func readMetadata(ctx context.Context, files *workspace.FileStore, scope workspace.Scope) (metadata, string, error) {
	out := newMetadata()
	file, err := files.ReadFile(ctx, scope, workspace.ReadOptions{Path: MetadataPath, MaxBytes: workspace.MaxReadMaxBytes})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, "", nil
		}
		return out, "", err
	}
	if file.Binary || file.Truncated || len(file.Content) == 0 {
		return out, file.Version, errMetadataInvalid
	}
	var decoded metadata
	if err := json.Unmarshal([]byte(file.Content), &decoded); err != nil {
		return out, file.Version, errMetadataInvalid
	}
	if err := validateMetadata(&decoded); err != nil {
		return out, file.Version, err
	}
	return decoded, file.Version, nil
}

// encodeMetadata is the file's content.
func encodeMetadata(m metadata) (string, error) {
	if m.Version == 0 {
		m.Version = metadataVersion
	}
	if err := validateMetadata(&m); err != nil {
		return "", err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func validateMetadata(m *metadata) error {
	if m.Version != metadataVersion || len(m.Packages)+len(m.System) > aiskills.DefaultMaxPackages*4 {
		return errors.New("project skill metadata version or size is unsupported")
	}
	if m.Packages == nil {
		m.Packages = map[string]aiskills.Activation{}
	}
	if m.System == nil {
		m.System = map[string]aiskills.Activation{}
	}
	for _, activations := range []map[string]aiskills.Activation{m.Packages, m.System} {
		for name, activation := range activations {
			clean, err := aiskills.ValidatePackagePath(name)
			if err != nil || clean != name || len(clean) > workspace.MaxProjectPathBytes || strings.HasPrefix(clean, ".railgrid-") || strings.Contains(clean, "/.railgrid-") {
				return errors.New("project skill metadata contains an invalid package identity")
			}
			if len(activation.Version) > 128 || len(activation.Digest) > 128 {
				return errors.New("project skill metadata contains oversized provenance")
			}
		}
	}
	return nil
}

// setActivation writes one activation of a project, or removes it, in one
// working-copy transaction against the version it read.
func setActivation(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, skillScope aiskills.Scope, name string, activation *aiskills.Activation) error {
	m, version, err := readMetadata(ctx, files, scope)
	if err != nil {
		return err
	}
	activations := m.Packages
	if skillScope == aiskills.ScopeSystem {
		activations = m.System
	}
	if activation == nil {
		delete(activations, name)
	} else {
		activations[name] = *activation
	}
	raw, err := encodeMetadata(m)
	if err != nil {
		return err
	}
	change := workspace.ManagedFileChange{Path: MetadataPath, Content: raw, Operation: workspace.ManagedFileCreate}
	if version != "" {
		change.Operation, change.ExpectedVersion = workspace.ManagedFileReplace, version
	}
	if _, err := files.ApplyManagedTransaction(ctx, scope, []workspace.ManagedFileChange{change}); err != nil {
		return err
	}
	// The file is source: the Project reconciler commits it.
	if _, err := files.AddUncommittedPaths(ctx, scope, []string{MetadataPath}); err != nil {
		klog.FromContext(ctx).Info("Project skill activations not recorded as uncommitted", "project", scope.ProjectName, "err", err.Error())
	}
	return nil
}
