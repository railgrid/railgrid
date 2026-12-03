//go:build tools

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

// Package tools pins the code generators that are run with `go run`, so they
// are built from the versions in go.mod (and its replace directives) and
// produce code that matches the libraries this module compiles against.
package tools

import (
	_ "k8s.io/code-generator/cmd/client-gen"
	_ "k8s.io/kube-openapi/cmd/openapi-gen"
)
