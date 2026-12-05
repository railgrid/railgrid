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
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

const (
	// buildWorkflowFileName and legacyBuildWorkflowFileName are the
	// workflows of projects whose Template declares none: the canonical one
	// first, the older one only when asking for the first fails.
	buildWorkflowFileName       = "railgrid-app-studio-build.yml"
	legacyBuildWorkflowFileName = "build.yaml"

	buildRunCacheTTL      = 8 * time.Second
	buildRunErrorCacheTTL = 3 * time.Second
	buildRunLookupTimeout = 12 * time.Second
	buildRunPollInterval  = 500 * time.Millisecond
	// buildRunMaxLogLines bounds the failure log of each failed job.
	buildRunMaxLogLines = 200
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

// listCommits is the RepositoryCommits of repository, newest first.
func listCommits(ctx context.Context, reader client.Reader, repository string) ([]unstructured.Unstructured, error) {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return nil, nil
	}
	list := listOf("RepositoryCommit")
	if err := reader.List(ctx, list, client.MatchingLabels{codev1alpha1.LabelRepository: repository}); err != nil {
		return nil, fmt.Errorf("list repository commits: %w", err)
	}
	commits := make([]unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		if belongsToRepository(&list.Items[i], repository) {
			commits = append(commits, list.Items[i])
		}
	}
	sort.SliceStable(commits, func(i, j int) bool { return newerCommit(&commits[i], &commits[j]) })
	return commits, nil
}

// belongsToRepository checks both the label and spec.repositoryRef: a list
// may return what its selector did not ask for.
func belongsToRepository(obj *unstructured.Unstructured, repository string) bool {
	if obj == nil || repository == "" || obj.GetLabels()[codev1alpha1.LabelRepository] != repository {
		return false
	}
	specRef, _, _ := unstructured.NestedString(obj.Object, "spec", "repositoryRef")
	return strings.TrimSpace(specRef) == repository
}

func newerCommit(candidate, selected *unstructured.Unstructured) bool {
	if selected == nil {
		return true
	}
	candidateTime, selectedTime := candidate.GetCreationTimestamp().Time, selected.GetCreationTimestamp().Time
	if !candidateTime.Equal(selectedTime) {
		return candidateTime.After(selectedTime)
	}
	return candidate.GetName() > selected.GetName()
}

func commitPhase(commit *unstructured.Unstructured) string {
	phase, _, _ := unstructured.NestedString(commit.Object, "status", "phase")
	return strings.TrimSpace(phase)
}

func commitSHA(commit *unstructured.Unstructured) string {
	sha, _, _ := unstructured.NestedString(commit.Object, "status", "commitSHA")
	return strings.TrimSpace(sha)
}

// currentCommitSHA is the newest Succeeded RepositoryCommit's SHA: the source
// the user reviewed.
func currentCommitSHA(ctx context.Context, reader client.Reader, repository string) (string, error) {
	commits, err := listCommits(ctx, reader, repository)
	if err != nil {
		return "", err
	}
	for i := range commits {
		if commitPhase(&commits[i]) == "Succeeded" {
			return commitSHA(&commits[i]), nil
		}
	}
	return "", nil
}

// imagesFromPackages maps each component to its image tagged for commit.
func imagesFromPackages(items []unstructured.Unstructured, repository string, components []buildComponent, commit string) map[string]imageRef {
	repository, commit = strings.TrimSpace(repository), strings.TrimSpace(commit)
	out := make(map[string]imageRef, len(components))
	if repository == "" || commit == "" {
		return out
	}
	for _, comp := range components {
		pkg := packageForComponent(items, comp.Name, repository)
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
// component as: "<repo>/<component>", or the component's name.
func packageForComponent(items []unstructured.Unstructured, component, repository string) *unstructured.Unstructured {
	suffix := "/" + component
	for i := range items {
		if !belongsToRepository(&items[i], repository) {
			continue
		}
		name, _, _ := unstructured.NestedString(items[i].Object, "status", "packageName")
		if name = strings.TrimSpace(name); name == component || strings.HasSuffix(name, suffix) {
			return &items[i]
		}
	}
	return nil
}

// versionForCommit is the digest tagged exactly sha-<commit>. Every version
// is looked at: the mirror's order is recency, not provenance.
func versionForCommit(pkg *unstructured.Unstructured, commit string) (digest, tag string) {
	want := "sha-" + strings.TrimSpace(commit)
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
	commit, err := currentCommitSHA(ctx, reader, repositoryRef(p))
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
		images = imagesFromPackages(packages, repository, components, commit)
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

// buildRuns observes CI runs through the code add-on's RepositoryBuildStatus,
// a request object its reconciler answers: created as the add-on, read back
// once it is answered, and deleted. Answers are kept for a few seconds and
// concurrent lookups of one commit share one request.
type buildRuns struct {
	mu       sync.Mutex
	cache    map[string]buildRunEntry
	inflight map[string]chan struct{}
	// lookup is the request, replaceable in tests.
	lookup func(ctx context.Context, c client.Client, repository, workflow, commit string) (*BuildRun, error)
}

type buildRunEntry struct {
	run       *BuildRun
	errorText string
	expiresAt time.Time
}

const buildRunUnavailable = "Build status temporarily unavailable."

// workflowCandidates is the workflow the Template declares, or the two the
// projects of a Template that declares none used.
func workflowCandidates(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) ([]string, error) {
	if p != nil && p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != "" {
		info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
		if err != nil {
			return nil, err
		}
		if info.BuildWorkflowPath != "" {
			return []string{path.Base(info.BuildWorkflowPath)}, nil
		}
	}
	return []string{buildWorkflowFileName, legacyBuildWorkflowFileName}, nil
}

// observe is the CI run of commit, or why it could not be read. A failure is
// a value: the images already observed stay what decides.
func (b *buildRuns) observe(ctx context.Context, c client.Client, cluster string, p *appsv1alpha1.Project, commit string) (*BuildRun, string) {
	commit, repository := strings.TrimSpace(commit), repositoryRef(p)
	if commit == "" || repository == "" {
		return nil, ""
	}
	candidates, err := workflowCandidates(ctx, c, p)
	if err != nil {
		return nil, buildRunUnavailable
	}
	key := strings.Join([]string{cluster, repository, strings.Join(candidates, "\x1f"), commit}, "\x00")
	for {
		now := time.Now()
		b.mu.Lock()
		if entry, ok := b.cache[key]; ok && now.Before(entry.expiresAt) {
			b.mu.Unlock()
			return entry.run, entry.errorText
		}
		if done := b.inflight[key]; done != nil {
			b.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, buildRunUnavailable
			}
		}
		if b.cache == nil {
			b.cache, b.inflight = map[string]buildRunEntry{}, map[string]chan struct{}{}
		}
		for cacheKey, entry := range b.cache {
			if !now.Before(entry.expiresAt) {
				delete(b.cache, cacheKey)
			}
		}
		done := make(chan struct{})
		b.inflight[key] = done
		b.mu.Unlock()

		lookupCtx, cancel := context.WithTimeout(ctx, buildRunLookupTimeout)
		run, err := b.firstAnswer(lookupCtx, c, repository, candidates, commit)
		cancel()
		entry := buildRunEntry{run: run, expiresAt: time.Now().Add(buildRunCacheTTL)}
		if err != nil {
			entry = buildRunEntry{errorText: buildRunUnavailable, expiresAt: time.Now().Add(buildRunErrorCacheTTL)}
		}
		b.mu.Lock()
		b.cache[key] = entry
		delete(b.inflight, key)
		close(done)
		b.mu.Unlock()
		return entry.run, entry.errorText
	}
}

// firstAnswer asks for each candidate workflow in turn until one answers; an
// answer, found or not, is final.
func (b *buildRuns) firstAnswer(ctx context.Context, c client.Client, repository string, candidates []string, commit string) (*BuildRun, error) {
	lookup := b.lookup
	if lookup == nil {
		lookup = lookupBuildRun
	}
	var failures []string
	for _, candidate := range candidates {
		run, err := lookup(ctx, c, repository, candidate, commit)
		if err == nil {
			return run, nil
		}
		failures = append(failures, fmt.Sprintf("workflow %q failed: %v", candidate, err))
	}
	return nil, fmt.Errorf("build workflow candidates failed: %s", strings.Join(failures, "; "))
}

// lookupBuildRun creates a RepositoryBuildStatus for the run of workflow at
// commit, waits for the code add-on to answer it, and deletes it.
func lookupBuildRun(ctx context.Context, c client.Client, repository, workflow, commit string) (*BuildRun, error) {
	request := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"repositoryRef":    repository,
			"workflowFileName": workflow,
			"ref":              commit,
			"action":           string(codev1alpha1.RepositoryBuildStatusActionStatus),
			"maxLogLines":      int64(buildRunMaxLogLines),
		},
	}}
	request.SetAPIVersion(codev1alpha1.SchemeGroupVersion.String())
	request.SetKind("RepositoryBuildStatus")
	request.SetGenerateName(buildStatusNamePrefix(repository))
	request.SetLabels(map[string]string{codev1alpha1.LabelRepository: repository, appsv1alpha1.OwnerLabel: appsv1alpha1.Owner})
	if err := c.Create(ctx, request); err != nil {
		return nil, fmt.Errorf("create RepositoryBuildStatus: %w", err)
	}
	defer func() { _ = c.Delete(context.WithoutCancel(ctx), request) }()

	var answered *unstructured.Unstructured
	err := wait.PollUntilContextCancel(ctx, buildRunPollInterval, true, func(ctx context.Context) (bool, error) {
		got := request.DeepCopy()
		if err := c.Get(ctx, client.ObjectKeyFromObject(request), got); err != nil {
			return false, nil
		}
		switch phase, _, _ := unstructured.NestedString(got.Object, "status", "phase"); codev1alpha1.RepositoryBuildStatusPhase(phase) {
		case codev1alpha1.RepositoryBuildStatusPhaseSucceeded, codev1alpha1.RepositoryBuildStatusPhaseFailed:
			answered = got
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("RepositoryBuildStatus %s was not answered in time", request.GetName())
	}
	if phase, _, _ := unstructured.NestedString(answered.Object, "status", "phase"); phase != string(codev1alpha1.RepositoryBuildStatusPhaseSucceeded) {
		return nil, fmt.Errorf("RepositoryBuildStatus %s failed", request.GetName())
	}
	run := &BuildRun{}
	raw, found, _ := unstructured.NestedMap(answered.Object, "status", "run")
	if !found {
		return run, nil
	}
	run.Found, _, _ = unstructured.NestedBool(raw, "found")
	run.RunID, _, _ = unstructured.NestedInt64(raw, "runID")
	for field, into := range map[string]*string{"htmlURL": &run.URL, "headSHA": &run.HeadSHA, "status": &run.Status, "conclusion": &run.Conclusion} {
		value, _, _ := unstructured.NestedString(raw, field)
		*into = strings.TrimSpace(value)
	}
	jobs, _, _ := unstructured.NestedSlice(raw, "jobs")
	for _, j := range jobs {
		job, ok := j.(map[string]any)
		if !ok {
			continue
		}
		out := BuildRunJob{}
		out.Name, _, _ = unstructured.NestedString(job, "name")
		out.Status, _, _ = unstructured.NestedString(job, "status")
		out.Conclusion, _, _ = unstructured.NestedString(job, "conclusion")
		out.FailureLog, _, _ = unstructured.NestedString(job, "failureLog")
		run.Jobs = append(run.Jobs, out)
	}
	return run, nil
}

// buildStatusNamePrefix is a DNS-safe generateName for repository's requests.
func buildStatusNamePrefix(repository string) string {
	prefix := strings.ToLower(repository)
	if len(prefix) > 40 {
		prefix = strings.TrimRight(prefix[:40], "-.")
	}
	return prefix + "-build-"
}
