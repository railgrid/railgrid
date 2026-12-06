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

package repository

import (
	"errors"
	"fmt"
	"mime"
	"path"
	"regexp"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// Bounds on a run's repository block: the runner's and the code add-on's,
// checked at the verb so a request either would refuse is refused before
// a Run exists for it, with the field named.
const (
	maxListEntries    = 32
	maxListEntry      = 128
	maxCommand        = 4096
	maxCommitMessage  = 200
	maxArtifacts      = 8
	maxArtifactPath   = 1024
	maxPullTitle      = 256
	maxPullBody       = 16384
	artifactDirectory = "artifacts/"
)

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// reserved are the artifact names the runner exports itself.
var reserved = map[string]bool{
	agentsv1alpha1.ArtifactGitResult:   true,
	agentsv1alpha1.ArtifactGitBundle:   true,
	agentsv1alpha1.ArtifactScreenshots: true,
}

// Normalize checks a run's repository block and returns it trimmed, the
// base commit lower-cased. Every refusal names the field as the run verb's
// body spells it.
func Normalize(in *agentsv1alpha1.RunRepository) (*agentsv1alpha1.RunRepository, error) {
	if in == nil {
		return nil, nil
	}
	out := in.DeepCopy()
	out.RepositoryRef = strings.TrimSpace(out.RepositoryRef)
	if errs := validation.IsDNS1123Subdomain(out.RepositoryRef); len(errs) > 0 {
		return nil, errors.New("repository.repositoryRef must name a Repository of the workspace")
	}
	out.BaseCommit = strings.ToLower(strings.TrimSpace(out.BaseCommit))
	if !fullCommit.MatchString(out.BaseCommit) {
		return nil, errors.New("repository.baseCommit must be a full 40-hex commit id")
	}
	out.EnvironmentID = strings.TrimSpace(out.EnvironmentID)
	if out.EnvironmentID != "" && !identifier.MatchString(out.EnvironmentID) {
		return nil, errors.New("repository.environmentID must be a runner identifier (letters, digits, '.', '_' or '-'; at most 128)")
	}
	message, err := commitMessage(out.CommitMessage)
	if err != nil {
		return nil, err
	}
	out.CommitMessage = message
	out.Branch = strings.TrimSpace(out.Branch)
	if out.Branch != "" && !ValidBranch(out.Branch) {
		return nil, errors.New("repository.branch is not a branch name git and the forge take")
	}
	if pr := out.PullRequest; pr != nil {
		pr.Title, pr.Base = strings.TrimSpace(pr.Title), strings.TrimSpace(pr.Base)
		switch {
		case pr.Title == "" || len(pr.Title) > maxPullTitle || strings.ContainsAny(pr.Title, "\r\n"):
			return nil, fmt.Errorf("repository.pullRequest.title must be one line of at most %d bytes", maxPullTitle)
		case len(pr.Body) > maxPullBody:
			return nil, fmt.Errorf("repository.pullRequest.body must be at most %d bytes", maxPullBody)
		case pr.Base != "" && !ValidBranch(pr.Base):
			return nil, errors.New("repository.pullRequest.base is not a branch name")
		case pr.Base != "" && pr.Base == out.Branch:
			return nil, errors.New("repository.pullRequest.base is the branch the result is published to")
		}
	}
	if len(out.Artifacts) > maxArtifacts {
		return nil, fmt.Errorf("repository.artifacts must have at most %d entries", maxArtifacts)
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for i := range out.Artifacts {
		a := &out.Artifacts[i]
		a.Name, a.Path, a.MediaType = strings.TrimSpace(a.Name), strings.TrimSpace(a.Path), strings.TrimSpace(a.MediaType)
		switch {
		case !identifier.MatchString(a.Name):
			return nil, errors.New("repository.artifacts names must be runner identifiers")
		case reserved[a.Name]:
			return nil, fmt.Errorf("repository.artifacts name %q is the runner's own", a.Name)
		case names[a.Name]:
			return nil, fmt.Errorf("repository.artifacts repeats name %q", a.Name)
		}
		names[a.Name] = true
		if err := artifactPath(a.Path); err != nil {
			return nil, fmt.Errorf("repository.artifacts[%q].path %w", a.Name, err)
		}
		if paths[a.Path] {
			return nil, fmt.Errorf("repository.artifacts repeats path %q", a.Path)
		}
		paths[a.Path] = true
		if a.MediaType != "" {
			if t, _, err := mime.ParseMediaType(a.MediaType); err != nil || t == "" || len(a.MediaType) > 127 {
				return nil, fmt.Errorf("repository.artifacts[%q].mediaType is not a media type", a.Name)
			}
		}
	}
	if v := out.Verification; v != nil {
		if v.Names, err = list("repository.verification.names", v.Names, maxListEntry); err != nil {
			return nil, err
		}
		if v.Commands, err = list("repository.verification.commands", v.Commands, maxCommand); err != nil {
			return nil, err
		}
	}
	if out.RequiredToolchains, err = list("repository.requiredToolchains", out.RequiredToolchains, maxListEntry); err != nil {
		return nil, err
	}
	return out, nil
}

// artifactPath admits a clean relative path under artifacts/ with no hidden
// or traversing segment.
func artifactPath(p string) error {
	if len(p) <= len(artifactDirectory) || len(p) > maxArtifactPath || !strings.HasPrefix(p, artifactDirectory) ||
		strings.ContainsAny(p, `\:`) || path.Clean(p) != p || hasControl(p) {
		return errors.New("must be a clean relative path under artifacts/")
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
			return errors.New("contains a hidden or unsafe segment")
		}
	}
	if strings.HasPrefix(p, artifactDirectory+"screenshots/") {
		return errors.New("is under artifacts/screenshots/, which the runner exports as screenshots.json")
	}
	return nil
}

// commitMessage admits one printable line within the runner's bound; empty
// is the canonical message.
func commitMessage(message string) (string, error) {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > maxCommitMessage || strings.ContainsAny(message, "\r\n") {
		return "", fmt.Errorf("repository.commitMessage must be one line of at most %d bytes", maxCommitMessage)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("repository.commitMessage must not contain control characters")
		}
	}
	return trimmed, nil
}

func list(field string, values []string, maxEntry int) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > maxListEntries {
		return nil, fmt.Errorf("%s must have at most %d entries", field, maxListEntries)
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > maxEntry || hasControl(v) {
			return nil, fmt.Errorf("%s entries must be non-empty printable text of at most %d bytes", field, maxEntry)
		}
		out = append(out, v)
	}
	return out, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ValidBranch is the code add-on's rule for a branch name: what git and
// the forge both take.
func ValidBranch(branch string) bool {
	if branch == "" || len(branch) > 255 || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.HasSuffix(branch, ".") || strings.ContainsAny(branch, " ~^:?*[\\\t\r\n\x00") || strings.Contains(branch, "..") ||
		strings.Contains(branch, "@{") || strings.Contains(branch, "//") || branch == "@" {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
