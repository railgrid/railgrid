// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// assets is everything the add-on installs into its workspace: the APIExport,
// the APIResourceSchemas it names, the kind that says where its server is,
// and its Addon. They ship inside the binary, so init needs
// nothing but a kubeconfig.
//
//go:embed assets
var assets embed.FS

// portalDist is the add-on's micro-frontend: the build of portal/, one
// main.js the console loads and runs as <railgrid-addon-edges>. `make
// build-edges` builds it first; a binary built without it serves no UI.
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

// kcpFiles is the APIExport (apiexport.yaml) and its schemas (schemas/).
func kcpFiles() fs.FS {
	files, err := fs.Sub(assets, "assets/kcp")
	if err != nil {
		panic(err)
	}
	return files
}

// apiExport is the APIExport this add-on ships.
func apiExport() (*unstructured.Unstructured, error) {
	return sdkinstall.LoadAPIExport(kcpFiles())
}

// urlPlaceholder stands in assets/addon.yaml for the address the server is
// reached at, which only an installation knows.
const urlPlaceholder = "{{url}}"

// addon is the Addon this add-on ships (assets/addon.yaml) for a server
// reached at url. A field the kind does not have is an error: a typo would
// otherwise be dropped in silence.
func addon(url string) (*extensionsv1alpha1.Addon, error) {
	raw, err := assets.ReadFile("assets/addon.yaml")
	if err != nil {
		return nil, err
	}
	raw = bytes.ReplaceAll(raw, []byte(urlPlaceholder), []byte(strings.TrimRight(url, "/")))
	out := &extensionsv1alpha1.Addon{}
	if err := yaml.UnmarshalStrict(raw, out); err != nil {
		return nil, fmt.Errorf("assets/addon.yaml: %w", err)
	}
	return out, nil
}

// endpointSliceCRD is the kind the add-on says where its server is in.
func endpointSliceCRD() (*unstructured.Unstructured, error) {
	raw, err := assets.ReadFile("assets/crds/endpointslices.edges.railgrid.ai.yaml")
	if err != nil {
		return nil, err
	}
	crd := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &crd.Object); err != nil {
		return nil, err
	}
	return crd, nil
}
