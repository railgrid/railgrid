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

package bindings

import (
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// RepositoryGVK is the code add-on's Repository.
var RepositoryGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Repository"}

// A project's claim on a code Repository: ProjectLabel names the project and
// RepositoryProjectUIDAnnotation its incarnation, so a project deleted and
// recreated under the same name does not inherit its predecessor's
// repository.
const (
	RepositoryProjectUIDAnnotation = "apps.ai.railgrid.ai/project-uid"
	// RepositoryAdoptedAnnotation marks a Repository a project imported
	// rather than created. It is never deleted with the project.
	RepositoryAdoptedAnnotation = "apps.ai.railgrid.ai/adopted"
	// RepositoryCreateOnlyAnnotation asks the code add-on to create the
	// remote and never to take over one that exists: a name already taken
	// on the host is a RepositoryIdentityConflict rather than someone
	// else's code.
	RepositoryCreateOnlyAnnotation = "code.railgrid.ai/create-only"
)

// On the Project.
const (
	// SupersededRepositoryAnnotation names a Repository the project moved
	// away from and still has to release. It survives a failure between the
	// Project write and the Repository write.
	SupersededRepositoryAnnotation = "apps.ai.railgrid.ai/superseded-repository"
	// RepositoryNameAttemptsAnnotation counts the automatic renames after a
	// name conflict on the git host, up to MaxRepositoryNameAttempts.
	RepositoryNameAttemptsAnnotation = "apps.ai.railgrid.ai/repository-name-attempts"
	// InitializeRepositoryAnnotation asks for the project's working copy to
	// be committed whole into the named, new Repository, after a rename
	// replaced the one it was going to go to. It is the working-copy commit
	// flow's to read, and that flow is not ported yet: until it is, the
	// intent is recorded and nothing acts on it.
	InitializeRepositoryAnnotation = "apps.ai.railgrid.ai/initialize-repository"
)

// MaxRepositoryNameAttempts bounds the automatic renames.
const MaxRepositoryNameAttempts = 5

const maxSubPathLength = 512

// ValidateSubPath validates an optional monorepo subdirectory path on a
// ProjectRepositoryBinding. Empty targets the repository root. Non-empty paths
// must be clean, relative, slash-separated paths without leading or trailing
// slashes, duplicate slashes, backslashes, NUL/control characters, surrounding
// whitespace, or "." / ".." segments.
func ValidateSubPath(subPath string) (string, error) {
	if subPath == "" {
		return "", nil
	}
	if strings.TrimSpace(subPath) != subPath {
		return "", fmt.Errorf("invalid subPath %q: must not have leading or trailing whitespace", subPath)
	}
	if len(subPath) > maxSubPathLength {
		return "", fmt.Errorf("invalid subPath %q: exceeds %d characters", subPath, maxSubPathLength)
	}
	if strings.ContainsAny(subPath, "\\\x00\r\n") {
		return "", fmt.Errorf("invalid subPath %q: must be a clean slash-separated relative path", subPath)
	}
	if strings.HasPrefix(subPath, "/") || strings.HasSuffix(subPath, "/") {
		return "", fmt.Errorf("invalid subPath %q: must be a relative path without leading or trailing slashes", subPath)
	}
	if strings.Contains(subPath, "//") {
		return "", fmt.Errorf("invalid subPath %q: must not contain empty path segments", subPath)
	}
	for _, seg := range strings.Split(subPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid subPath %q: must not contain '.' or '..' segments", subPath)
		}
	}
	clean := path.Clean(subPath)
	if clean != subPath || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid subPath %q: must be a clean relative path", subPath)
	}
	return clean, nil
}

// RepositorySubPath returns and validates the project's configured repository
// subPath, or "" when the project has no repository or targets the root.
func RepositorySubPath(p *appsv1alpha1.Project) (string, error) {
	if p == nil || p.Spec.Repository == nil {
		return "", nil
	}
	return ValidateSubPath(p.Spec.Repository.SubPath)
}

// RepoPath translates a working-copy relative path into a repository-relative
// path under subPath. When subPath is empty, relPath is returned unchanged.
func RepoPath(subPath, relPath string) string {
	if subPath == "" {
		return relPath
	}
	if relPath == "" {
		return subPath
	}
	return subPath + "/" + relPath
}

// StripSubPath strips a validated subPath prefix from a repository-relative
// path, returning the working-copy path and true when repoPath lies strictly
// beneath subPath. When subPath is empty, repoPath is returned unchanged.
func StripSubPath(subPath, repoPath string) (string, bool) {
	if subPath == "" {
		return repoPath, true
	}
	prefix := subPath + "/"
	if !strings.HasPrefix(repoPath, prefix) {
		return "", false
	}
	trimmed := strings.TrimPrefix(repoPath, prefix)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

// SubPathSlug turns a validated subPath (for example "addons/billing") into a
// workflow-filename slug ("addons-billing").
func SubPathSlug(subPath string) string {
	if subPath == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(subPath) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}
