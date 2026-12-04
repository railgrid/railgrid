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
	"encoding/base64"
	"io/fs"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// assets is everything the add-on installs into its workspace: the APIExport,
// the APIResourceSchemas it names, the kind that says where its server is,
// and the logo of its Addon. They ship inside
// the binary, so init needs nothing but a kubeconfig.
//
//go:embed assets
var assets embed.FS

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

// logo is the add-on's logo as the data: URI an Addon carries.
func logo() string {
	icon, err := assets.ReadFile("assets/icon.svg")
	if err != nil {
		panic(err)
	}
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(icon)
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
