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

package release

// Build verification. A Template's components with an imageInput are built
// by the repository's own CI into one image each, and the published packages
// are the evidence: the code add-on mirrors them into Package objects (image
// repository, and per version its tags and digest). A component is built for
// a commit when its package has a version tagged sha-<commit>.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// buildComponent is one component a release builds an image of.
type buildComponent struct {
	Name       string
	ImageInput string
}

// buildComponents is the Template's components with an imageInput, sorted.
func buildComponents(info templateinfo.Info) []buildComponent {
	out := make([]buildComponent, 0, len(info.Components))
	for name, comp := range info.Components {
		if comp.ImageInput == "" {
			continue
		}
		out = append(out, buildComponent{Name: name, ImageInput: comp.ImageInput})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BuildComponent is one component's build for a commit.
type BuildComponent struct {
	Name       string `json:"name"`
	ImageInput string `json:"imageInput"`
	Built      bool   `json:"built"`
	Image      string `json:"image,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Tag        string `json:"tag,omitempty"`
}

// BuildRun is what the CI run of a commit says. It explains missing images;
// the images decide.
type BuildRun struct {
	Found      bool          `json:"found"`
	RunID      int64         `json:"runID,omitempty"`
	URL        string        `json:"url,omitempty"`
	HeadSHA    string        `json:"headSHA,omitempty"`
	Status     string        `json:"status,omitempty"`
	Conclusion string        `json:"conclusion,omitempty"`
	Jobs       []BuildRunJob `json:"jobs,omitempty"`
}

// BuildRunJob is one job of a BuildRun.
type BuildRunJob struct {
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	FailureLog string `json:"failureLog,omitempty"`
}

// BuildCheck is whether a project's release is built.
type BuildCheck struct {
	// Status is built (every component has an image), incomplete (some do),
	// none, or unsupported (no Template with buildable components).
	Status string `json:"status"`
	// CommitSHA is the commit whose sha-<commit> images were looked for.
	CommitSHA  string           `json:"commitSHA,omitempty"`
	Components []BuildComponent `json:"components,omitempty"`
	Missing    []string         `json:"missing,omitempty"`
	Note       string           `json:"note"`
	Run        *BuildRun        `json:"run,omitempty"`
	RunError   string           `json:"runError,omitempty"`
}

const unsupportedNote = "this project is not backed by a template with launchable build components; select a template (e.g. application or simple-webapp) before building for launch"

// imageRef is a component's image for one commit.
type imageRef struct {
	Image  string // <imageRepository>@<digest>
	Digest string
	Tag    string
}

// repositoryRef is the project's code Repository, or "".
func repositoryRef(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return ""
	}
	return strings.TrimSpace(p.Spec.Repository.RepositoryRef)
}

func projectBranch(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return ""
	}
	return strings.TrimSpace(p.Spec.Repository.Branch)
}

func projectPathOf(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return "."
	}
	norm, err := workspace.NormalizeRepoPath(p.Spec.Repository.Path)
	if err != nil || norm == "" {
		return "."
	}
	return norm
}

func projectClosureOf(p *appsv1alpha1.Project) workspace.ClosureSpec {
	if p == nil || p.Spec.Repository == nil {
		return workspace.ClosureSpec{Path: "."}
	}
	sub := projectPathOf(p)
	wf := strings.TrimSpace(p.Spec.Repository.WorkflowFile)
	if wf != "" || (sub != "." && strings.TrimSpace(p.Name) != "") {
		wf = (seed.SubpathOptions{
			ProjectName:  p.Name,
			Path:         sub,
			WorkflowFile: wf,
		}).EffectiveWorkflowFile("")
	}
	return workspace.ClosureSpec{
		Path:         sub,
		IncludePaths: p.Spec.Repository.IncludePaths,
		WorkflowFile: wf,
	}
}

func closurePatterns(closure workspace.ClosureSpec) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	p := closure.Path
	if p == "" {
		p = "."
	}
	if p == "." {
		add(".")
	} else {
		add(p + "/**")
	}
	for _, inc := range closure.IncludePaths {
		add(inc)
	}
	if closure.WorkflowFile != "" {
		add(closure.WorkflowFile)
	}
	return out
}

func publishedHistoryRef(sw *appsv1alpha1.SourceWorkspace) string {
	if sw == nil {
		return ""
	}
	if sw.Spec.PublishMode == appsv1alpha1.SourcePublishModePullRequest {
		return strings.TrimSpace(sw.Status.PublishedCommitSHA)
	}
	return strings.TrimSpace(sw.Status.UpstreamCommitSHA)
}

func sourceWorkspaceScope(ctx context.Context, r client.Reader, cluster string, p *appsv1alpha1.Project) (workspace.SourceWorkspaceScope, *appsv1alpha1.SourceWorkspace, bool) {
	if p == nil || r == nil {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	repoRef := repositoryRef(p)
	var repo *unstructured.Unstructured
	if repoRef != "" {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(bindings.RepositoryGVK)
		if err := r.Get(ctx, client.ObjectKey{Name: repoRef}, obj); err == nil {
			repo = obj
		}
	}
	expectedName := bindings.EffectiveSourceWorkspaceName(p, repo)
	name := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if name == "" {
		name = expectedName
	}
	if name == "" {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	if expectedName != "" && name != expectedName {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	sw := &appsv1alpha1.SourceWorkspace{}
	if err := r.Get(ctx, client.ObjectKey{Name: name}, sw); err != nil {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	if repoRef != "" {
		if strings.TrimSpace(sw.Spec.RepositoryRef) != repoRef {
			return workspace.SourceWorkspaceScope{}, nil, false
		}
		wantBranch := bindings.ResolveRepositoryBranch(p, repo)
		if swBranch := strings.TrimSpace(sw.Spec.Branch); swBranch != "" && swBranch != wantBranch {
			return workspace.SourceWorkspaceScope{}, nil, false
		}
	} else if strings.TrimSpace(sw.Spec.RepositoryRef) != "" {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	return workspace.SourceWorkspaceScope{Cluster: cluster, Name: sw.Name, UID: string(sw.UID)}, sw, true
}

func currentCommitSHAForProject(ctx context.Context, reader client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project) (string, error) {
	repo := repositoryRef(p)
	if repo == "" {
		return "", nil
	}
	closure := projectClosureOf(p)
	if history != nil {
		if swScope, sw, ok := sourceWorkspaceScope(ctx, reader, cluster, p); ok {
			if ref := publishedHistoryRef(sw); ref != "" {
				gitCommits, err := history.Log(ctx, swScope, workspace.LogOptions{
					Ref:          ref,
					ClosurePaths: closurePatterns(closure),
					Limit:        1,
				})
				if err == nil && len(gitCommits) > 0 {
					return strings.TrimSpace(gitCommits[0].SHA), nil
				}
			}
		}
	}
	return buildrun.CurrentCommitSHAForClosure(ctx, reader, repo, projectBranch(p), closure)
}

// packagePrefixFor returns the effective lowercased GHCR package prefix
// (under owner/) for matching published component packages.
//   - Explicit spec.repository.packagePrefix wins.
//   - Otherwise uses the GitHub repo name from spec.repository.name (taking the
//     final segment when stored as "owner/repo"), falling back to repositoryRef.
//   - When path != ".", default is "<repo>/<project>".
//   - When path == ".", default is "<repo>" (matching "<repo>/<component>" or "<component>").
func packagePrefixFor(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return ""
	}
	if explicit := strings.Trim(strings.TrimSpace(p.Spec.Repository.PackagePrefix), "/"); explicit != "" {
		return strings.ToLower(explicit)
	}
	repo := strings.Trim(strings.TrimSpace(p.Spec.Repository.Name), "/")
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	if repo == "" {
		repo = strings.Trim(strings.TrimSpace(p.Spec.Repository.RepositoryRef), "/")
	}
	if projectPathOf(p) != "." && strings.TrimSpace(p.Name) != "" {
		if repo != "" {
			return strings.ToLower(repo + "/" + strings.TrimSpace(p.Name))
		}
		return strings.ToLower(strings.TrimSpace(p.Name))
	}
	return strings.ToLower(repo)
}

func isSubpathProject(p *appsv1alpha1.Project) bool {
	return projectPathOf(p) != "."
}

func listOf(kind string) *unstructured.UnstructuredList {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(codev1alpha1.SchemeGroupVersion.String())
	list.SetKind(kind + "List")
	return list
}

// listPackages is the Packages of repository. The label narrows the list;
// belonging is checked again on each one.
func listPackages(ctx context.Context, reader client.Reader, repository string) ([]unstructured.Unstructured, error) {
	list := listOf("Package")
	if err := reader.List(ctx, list, client.MatchingLabels{codev1alpha1.LabelRepository: repository}); err != nil {
		return nil, fmt.Errorf("list published packages: %w", err)
	}
	return list.Items, nil
}

// imagesFromPackages maps each component to its image tagged for commit.
// When packagePrefix is non-empty and strict is true (subpath or explicit
// prefix), only packages matching "<packagePrefix>/<component>" match so
// sibling monorepo projects never collide on shared component names like "web".
func imagesFromPackages(items []unstructured.Unstructured, repository string, components []buildComponent, commit string) map[string]imageRef {
	return imagesFromPackagesWithPrefix(items, repository, "", false, components, commit)
}

func imagesFromPackagesWithPrefix(items []unstructured.Unstructured, repository, packagePrefix string, strict bool, components []buildComponent, commit string) map[string]imageRef {
	repository, commit = strings.TrimSpace(repository), strings.TrimSpace(commit)
	out := make(map[string]imageRef, len(components))
	if repository == "" || commit == "" {
		return out
	}
	for _, comp := range components {
		pkg := packageForComponent(items, comp.Name, repository, packagePrefix, strict)
		if pkg == nil {
			continue
		}
		imageRepository, _, _ := unstructured.NestedString(pkg.Object, "status", "imageRepository")
		imageRepository = strings.TrimSpace(imageRepository)
		digest, tag := versionForCommit(pkg, commit)
		if !validImageRepository(imageRepository) || !validDigest(digest) {
			continue
		}
		out[comp.Name] = imageRef{Image: imageRepository + "@" + digest, Digest: digest, Tag: tag}
	}
	return out
}

// validImageRepository and validDigest admit only an immutable reference: a
// repository with no tag or digest of its own, and an <algorithm>:<hex>.
func validImageRepository(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.ContainsAny(value, "@ \t\r\n")
}

func validDigest(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "@/ \t\r\n") {
		return false
	}
	algorithm, encoded, ok := strings.Cut(value, ":")
	return ok && strings.TrimSpace(algorithm) != "" && strings.TrimSpace(encoded) != ""
}

// packageForComponent is the repository's Package the build published the
// component as: "<packagePrefix>/<component>" when strict (subpath or explicit
// packagePrefix), else "<repo>/<component>" or the component's name.
// Matching is case-insensitive because GHCR normalizes package names to lowercase.
func packageForComponent(items []unstructured.Unstructured, component, repository, packagePrefix string, strict bool) *unstructured.Unstructured {
	compLower := strings.ToLower(strings.TrimSpace(component))
	prefix := strings.ToLower(strings.Trim(strings.TrimSpace(packagePrefix), "/"))
	if prefix != "" {
		exact := prefix + "/" + compLower
		suffix := "/" + exact
		for i := range items {
			if !buildrun.BelongsToRepository(&items[i], repository) {
				continue
			}
			name, _, _ := unstructured.NestedString(items[i].Object, "status", "packageName")
			name = strings.ToLower(strings.Trim(strings.TrimSpace(name), "/"))
			if name == exact || strings.HasSuffix(name, suffix) {
				return &items[i]
			}
		}
		if strict {
			return nil
		}
	}
	suffix := "/" + compLower
	for i := range items {
		if !buildrun.BelongsToRepository(&items[i], repository) {
			continue
		}
		name, _, _ := unstructured.NestedString(items[i].Object, "status", "packageName")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == compLower || strings.HasSuffix(name, suffix) {
			return &items[i]
		}
	}
	return nil
}

// versionForCommit is the digest tagged exactly sha-<commit>. Every version
// is looked at: the mirror's order is recency, not provenance.
func versionForCommit(pkg *unstructured.Unstructured, commit string) (digest, tag string) {
	want := "sha-" + strings.ToLower(strings.TrimSpace(commit))
	versions, _, _ := unstructured.NestedSlice(pkg.Object, "status", "versions")
	for _, raw := range versions {
		version, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		candidate, _ := version["digest"].(string)
		if candidate = strings.TrimSpace(candidate); candidate == "" {
			continue
		}
		tags, _ := version["tags"].([]any)
		for _, rawTag := range tags {
			if t, _ := rawTag.(string); t == want {
				return candidate, t
			}
		}
	}
	return "", ""
}

// CheckBuild is the build of the project's current commit: what promotion
// is gated on.
func CheckBuild(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (BuildCheck, error) {
	return CheckBuildWithHistory(ctx, reader, "", nil, p)
}

// CheckBuildWithHistory resolves the project's current commit via git-backed
// HistoryReader when available (with a valid HEAD), falling back to
// RepositoryCommit CRs only when git history is unavailable or unborn.
func CheckBuildWithHistory(ctx context.Context, reader client.Reader, cluster string, history workspace.HistoryReader, p *appsv1alpha1.Project) (BuildCheck, error) {
	if p == nil || p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return BuildCheck{Status: "unsupported", Note: unsupportedNote}, nil
	}
	info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
	if err != nil {
		return BuildCheck{}, err
	}
	components := buildComponents(info)
	if len(components) == 0 {
		return BuildCheck{Status: "unsupported", Note: "the project's template declares no launchable build components"}, nil
	}
	commit, err := currentCommitSHAForProject(ctx, reader, cluster, history, p)
	if err != nil {
		return BuildCheck{}, err
	}
	return checkBuildForCommit(ctx, reader, p, components, commit)
}

// checkBuildAtCommit is the build of one commit the caller chose.
func checkBuildAtCommit(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, commit string) (BuildCheck, error) {
	if p == nil || p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return BuildCheck{Status: "unsupported", Note: unsupportedNote}, nil
	}
	info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
	if err != nil {
		return BuildCheck{}, err
	}
	components := buildComponents(info)
	if len(components) == 0 {
		return BuildCheck{Status: "unsupported", Note: "the project's template declares no launchable build components"}, nil
	}
	return checkBuildForCommit(ctx, reader, p, components, commit)
}

func checkBuildForCommit(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, components []buildComponent, commit string) (BuildCheck, error) {
	commit = strings.TrimSpace(commit)
	images := map[string]imageRef{}
	if repository := repositoryRef(p); repository != "" && commit != "" {
		packages, err := listPackages(ctx, reader, repository)
		if err != nil {
			return BuildCheck{}, err
		}
		strict := isSubpathProject(p) || (p != nil && p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.PackagePrefix) != "")
		images = imagesFromPackagesWithPrefix(packages, repository, packagePrefixFor(p), strict, components, commit)
	}
	result := BuildCheck{CommitSHA: commit}
	result.Components, result.Missing = releaseComponents(components, images)
	built := len(components) - len(result.Missing)
	switch {
	case built == len(components):
		result.Status = "built"
		result.Note = fmt.Sprintf("all %d component image(s) are published; the project can be promoted to production", built)
	case built > 0:
		result.Status = "incomplete"
		result.Note = fmt.Sprintf("%d of %d component images are published (missing: %s). If the template declares repository-owned CI, check its Actions workflow; the missing images may still be building or the workflow may have failed", built, len(components), strings.Join(result.Missing, ", "))
	default:
		result.Status = "none"
		if commit == "" {
			result.Note = "no successful repository commit is available to identify the reviewed source revision; commit the project before promoting"
		} else {
			result.Note = fmt.Sprintf("no component images are published for reviewed commit %s yet. If the template declares repository-owned CI, its GitHub Actions workflow publishes one container image per component; they appear here once built. If images never appear, check the repository's Actions tab (Actions and package publishing must be enabled)", commit)
		}
	}
	return result, nil
}

// releaseComponents is each component's image, and the components with none,
// sorted.
func releaseComponents(components []buildComponent, images map[string]imageRef) ([]BuildComponent, []string) {
	rows := make([]BuildComponent, 0, len(components))
	missing := make([]string, 0, len(components))
	for _, comp := range components {
		row := BuildComponent{Name: comp.Name, ImageInput: comp.ImageInput}
		if image, ok := images[comp.Name]; ok && image.Image != "" {
			row.Built, row.Image, row.Digest, row.Tag = true, image.Image, image.Digest, image.Tag
		} else {
			missing = append(missing, comp.Name)
		}
		rows = append(rows, row)
	}
	sort.Strings(missing)
	return rows, missing
}

// observedRun is the CI run of commit as the Project reconciler last
// mirrored it (status.build, controllers/project/build.go), or why it could
// not be read. Nothing is asked for here: a read writes nothing.
func observedRun(p *appsv1alpha1.Project, commit string) (*BuildRun, string) {
	b := p.Status.Build
	commit = strings.TrimSpace(commit)
	if b == nil || commit == "" || b.CommitSHA != commit {
		return nil, ""
	}
	if b.Error != "" && b.Run == nil {
		return nil, b.Error
	}
	if b.Run == nil {
		return nil, ""
	}
	run := &BuildRun{
		Found: b.Run.Found, RunID: b.Run.RunID, URL: b.Run.URL, HeadSHA: b.Run.HeadSHA,
		Status: b.Run.Status, Conclusion: b.Run.Conclusion,
	}
	for _, job := range b.Run.Jobs {
		run.Jobs = append(run.Jobs, BuildRunJob{Name: job.Name, Status: job.Status, Conclusion: job.Conclusion, FailureLog: job.FailureLog})
	}
	return run, b.Error
}
