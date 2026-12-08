//go:build linux

/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package main

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestAgentImportsOnlyTheStandardLibraryAndSys keeps the agent a small static
// binary with nothing to patch but Go itself. It is copied into arbitrary
// tenant toolchain images and runs beside tenant code, and it lives in the
// repository's module, where every other dependency is one import away.
func TestAgentImportsOnlyTheStandardLibraryAndSys(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") && path != "golang.org/x/sys" && !strings.HasPrefix(path, "golang.org/x/sys/") {
				t.Errorf("%s imports %s: the dev agent may import only the standard library and golang.org/x/sys", file, path)
			}
		}
	}
}
