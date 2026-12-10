// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"fmt"

	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	agentsassets "github.com/railgrid/railgrid/pkg/addons/agents/assets"
	aiassets "github.com/railgrid/railgrid/pkg/addons/ai/assets"
	appsassets "github.com/railgrid/railgrid/pkg/addons/apps/assets"
	codeassets "github.com/railgrid/railgrid/pkg/addons/code/assets"
	edgesassets "github.com/railgrid/railgrid/pkg/addons/edges/assets"
	infrastructureassets "github.com/railgrid/railgrid/pkg/addons/infrastructure/assets"
)

// manifests are the Addon manifests the add-ons ship, the same bytes each
// add-on's init applies to its workspace. The add-ons themselves are
// commands, which nothing can import, and embed their portal's build; the
// assets packages hold the manifest alone.
var manifests = map[string][]byte{
	"edges":          edgesassets.Addon,
	"code":           codeassets.Addon,
	"infrastructure": infrastructureassets.Addon,
	"ai":             aiassets.Addon,
	"apps":           appsassets.Addon,
	"agents":         agentsassets.Addon,
}

// Manifest is the Addon the add-on called name ships. A field the kind does
// not have is an error, as it is for the add-on's own init.
func Manifest(name string) (*extensionsv1alpha1.Addon, error) {
	raw, ok := manifests[name]
	if !ok {
		return nil, fmt.Errorf("add-on %q ships no Addon manifest the catalog knows", name)
	}
	addon := &extensionsv1alpha1.Addon{}
	if err := yaml.UnmarshalStrict(raw, addon); err != nil {
		return nil, fmt.Errorf("the %s add-on's addon.yaml: %w", name, err)
	}
	if addon.Name != name {
		return nil, fmt.Errorf("the %s add-on's addon.yaml is the Addon %q", name, addon.Name)
	}
	return addon, nil
}

// manifestRequires is spec.requires of the add-on's manifest, split into
// required and optional add-on names, each in its manifest order.
func manifestRequires(name string) (required, optional []string, err error) {
	addon, err := Manifest(name)
	if err != nil {
		return nil, nil, err
	}
	for _, requirement := range addon.Spec.Requires {
		if requirement.Optional {
			optional = append(optional, requirement.Name)
		} else {
			required = append(required, requirement.Name)
		}
	}
	return required, optional, nil
}
