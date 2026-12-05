// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"embed"
	"fmt"
	"io/fs"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// assets is everything the add-on installs into its workspace: the APIExport
// and the APIResourceSchemas it names (kcp/), the kinds of its own workspace
// (crds/), the Templates of its catalog (templates/), and its Addon. They ship
// inside the binary, so init needs nothing but a kubeconfig.
//
//go:embed assets
var assets embed.FS

// portalDist is the add-on's micro-frontend: the build of portal/, one
// main.js the console loads and runs as <railgrid-addon-infrastructure>.
// `make build-infrastructure` builds it first; a binary built without it
// serves no UI.
//
//go:embed all:portal/dist
var portalDist embed.FS

// portalFiles is the built micro-frontend's files.
func portalFiles() fs.FS {
	files, err := fs.Sub(portalDist, "portal/dist")
	if err != nil {
		panic(err)
	}
	return files
}

func sub(dir string) fs.FS {
	files, err := fs.Sub(assets, dir)
	if err != nil {
		panic(err)
	}
	return files
}

// kcpFiles is the APIExport (apiexport.yaml) and its schemas.
func kcpFiles() fs.FS { return sub("assets/kcp") }

// templateFiles is the catalog init seeds, one Template per file.
func templateFiles() fs.FS { return sub("assets/templates") }

// apiExport is the APIExport this add-on ships.
func apiExport() (*unstructured.Unstructured, error) {
	return sdkinstall.LoadAPIExport(kcpFiles())
}

// addon is the Addon this add-on ships (assets/addon.yaml). A field the kind
// does not have is an error: a typo would otherwise be dropped in silence.
func addon() (*extensionsv1alpha1.Addon, error) {
	raw, err := assets.ReadFile("assets/addon.yaml")
	if err != nil {
		return nil, err
	}
	out := &extensionsv1alpha1.Addon{}
	if err := yaml.UnmarshalStrict(raw, out); err != nil {
		return nil, fmt.Errorf("assets/addon.yaml: %w", err)
	}
	return out, nil
}

// privateCRDs are the kinds of the add-on's own workspace, which the export
// does not serve as stored kinds: Template, the catalog, and EndpointSlice,
// which says where the server is.
func privateCRDs() ([]*unstructured.Unstructured, error) {
	entries, err := fs.ReadDir(assets, "assets/crds")
	if err != nil {
		return nil, err
	}
	var crds []*unstructured.Unstructured
	for _, entry := range entries {
		raw, err := assets.ReadFile("assets/crds/" + entry.Name())
		if err != nil {
			return nil, err
		}
		crd := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(raw, &crd.Object); err != nil {
			return nil, fmt.Errorf("assets/crds/%s: %w", entry.Name(), err)
		}
		crds = append(crds, crd)
	}
	return crds, nil
}
