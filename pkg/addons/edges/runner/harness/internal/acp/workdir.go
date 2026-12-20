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

package acp

import (
	"os"
	"path/filepath"
	"strings"
)

// MatchAllowedWorkdir returns the matching canonical root from allowedWorkdirs
// when dir resolves to that directory or lies strictly inside it, without
// symlink escape or sibling prefix-matching bugs.
func MatchAllowedWorkdir(dir string, allowedWorkdirs []string) (string, bool) {
	if len(allowedWorkdirs) == 0 || strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return "", false
	}
	cleanDir := filepath.Clean(dir)
	if cleanDir != dir {
		return "", false
	}
	resolvedDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolvedDir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	for _, root := range allowedWorkdirs {
		root = strings.TrimSpace(root)
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil || resolvedRoot == string(filepath.Separator) {
			continue
		}
		rel, err := filepath.Rel(resolvedRoot, resolvedDir)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return resolvedRoot, true
		}
	}
	return "", false
}
