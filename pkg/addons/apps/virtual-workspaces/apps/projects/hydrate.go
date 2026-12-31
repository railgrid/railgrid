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

package projects

// Loading the working copy from git: hydrate (a branch, over the working
// copy, keeping what the checkout did not have) and restore (one commit,
// exactly). Both read the tree through the code add-on's checkout verb, as
// the add-on, pinned to the Repository's incarnation.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

type hydrateRequest struct {
	// Ref is the branch, tag or commit to load; empty is the default branch.
	Ref string `json:"ref,omitempty"`
}

type hydrateResponse struct {
	RepositoryRef string   `json:"repositoryRef"`
	Ref           string   `json:"ref,omitempty"`
	CommitSHA     string   `json:"commitSHA,omitempty"`
	Written       []string `json:"written,omitempty"`
	// SourceRevision is the working copy's revision after the load, from
	// the Project's ledger.
	SourceRevision uint64 `json:"sourceRevision,omitempty"`
	// Skipped are the repository's paths that did not land: what the
	// checkout left out, and what the working copy refused.
	Skipped []string `json:"skipped,omitempty"`
}

// checkoutRepository reads the project Repository's tree at ref. The
// Repository is read first, as the add-on: the verb is pinned to its UID.
func (s *Server) checkoutRepository(ctx context.Context, call verbs.Call, ref, at string) (codecommit.Checkout, error) {
	repo, err := getObject(ctx, call.Workspace.Client, bindings.RepositoryGVK, ref)
	if err != nil {
		return codecommit.Checkout{}, codeRequestError("get Code repository", err)
	}
	uid := strings.TrimSpace(string(repo.GetUID()))
	if uid == "" {
		return codecommit.Checkout{}, fmt.Errorf("the Code repository %q has no UID to pin the checkout to", ref)
	}
	out, err := s.opts.Checkout(ctx, call, codecommit.CheckoutRequest{Cluster: call.Cluster, RepositoryRef: ref, RepositoryUID: uid, Ref: at})
	if err != nil {
		return codecommit.Checkout{}, fmt.Errorf("checkout repository: %w", err)
	}
	return out, nil
}

// hydrate loads the project Repository's tree at ref into the working copy:
// its files overwrite the working copy's, and files only the working copy
// has stay. The loaded paths are git's own content, so they come back
// clean, as one source revision.
func (s *Server) hydrate(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, ref string) (hydrateResponse, error) {
	files, verr := s.requireFiles()
	if verr != nil {
		return hydrateResponse{}, verr
	}
	ctx = withLedger(ctx, call.Workspace.Client)
	repositoryRef := linkedRepository(p)
	if repositoryRef == "" {
		return hydrateResponse{}, verbs.BadRequest("project has no Code repository to hydrate from")
	}
	scope := scopeOf(ctx, call, p)
	// The checkout may take long enough for someone to write the working
	// copy: the replacement is fenced on the revision read now.
	expected, err := files.SourceRevision(ctx, scope)
	if err != nil {
		return hydrateResponse{}, fmt.Errorf("read workspace source revision before repository checkout: %w", err)
	}
	effectiveRef := strings.TrimSpace(ref)
	if effectiveRef == "" {
		effectiveRef = projectBranchOf(p)
	}
	out, err := s.checkoutRepository(ctx, call, repositoryRef, effectiveRef)
	if err != nil {
		return hydrateResponse{}, err
	}
	if ownedPath := projectPathOf(p); ownedPath != "." {
		filtered := make([]codecommit.CheckoutFile, 0, len(out.Files))
		for _, f := range out.Files {
			if fileUnderPath(ownedPath, f.Path) {
				filtered = append(filtered, f)
			}
		}
		out.Files = filtered
	}
	imported, err := seed.Import(ctx, files, scope, expected, out)
	if err != nil {
		return hydrateResponse{}, err
	}
	return hydrateResponse{
		RepositoryRef: repositoryRef, Ref: imported.Ref, CommitSHA: imported.CommitSHA, Skipped: imported.Skipped,
		Written: imported.Written, SourceRevision: imported.SourceRevision,
	}, nil
}

// hydrateWorkspace is POST projects/{project}/hydrate-workspace.
func (s *Server) hydrateWorkspace(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req hydrateRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if p.DeletionTimestamp != nil {
		verbs.WriteError(w, r, call, conflict("project is being deleted"))
		return
	}
	resp, err := s.hydrate(r.Context(), call, p, req.Ref)
	if err != nil {
		verbs.WriteError(w, r, call, loadError(err, "project files changed while the repository was loading; refresh the workspace and try again"))
		return
	}
	verbs.WriteResult(w, r, call, resp)
}

// loadError is a failed load from git: a working copy that moved is a
// conflict, the caller's mistake theirs, anything else the code add-on's.
func loadError(err error, moved string) error {
	var verr *verbs.Error
	switch {
	case errors.As(err, &verr):
		return verr
	case errors.Is(err, workspace.ErrSourceRevisionConflict), errors.Is(err, workspace.ErrMutationConflict):
		return conflict("%s", moved)
	}
	return badGateway("%v", err)
}

type restoreRequest struct {
	CommitSHA              string    `json:"commitSHA"`
	ExpectedSourceRevision *revision `json:"expectedSourceRevision"`
}

// revision is a source revision as a JSON number or a numeric string: the
// view answers a number, and callers that carry it through a shell quote
// it. Anything that is not a non-negative integer is refused.
type revision uint64

func (r *revision) UnmarshalJSON(data []byte) error {
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, `"`) {
		var quoted string
		if err := json.Unmarshal(data, &quoted); err != nil {
			return err
		}
		text = strings.TrimSpace(quoted)
	}
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return fmt.Errorf("expectedSourceRevision must be a non-negative integer (as a number or a numeric string), got %s", strings.TrimSpace(string(data)))
	}
	*r = revision(value)
	return nil
}

type restoreResponse struct {
	CommitSHA      string   `json:"commitSHA"`
	Written        []string `json:"written"`
	Deleted        []string `json:"deleted"`
	SourceRevision uint64   `json:"sourceRevision"`
	// Skipped are the repository's paths the checkout could not return;
	// their working-copy files are left as they are.
	Skipped []string `json:"skipped,omitempty"`
}

// restoreWorkspace is POST projects/{project}/restore-workspace: restores
// ONLY the Project's owned <path>/** from the target commit so rolling back
// one monorepo Project never reverts sibling apps. For root projects ("."),
// exact full-tree restore behavior is preserved.
func (s *Server) restoreWorkspace(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req restoreRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	req.CommitSHA = strings.TrimSpace(req.CommitSHA)
	if req.ExpectedSourceRevision == nil || *req.ExpectedSourceRevision == 0 {
		verbs.WriteError(w, r, call, verbs.BadRequest("expectedSourceRevision is required"))
		return
	}
	p, files, ctx, ok := s.fileWriteCall(w, r, call)
	if !ok {
		return
	}
	repositoryRef := linkedRepository(p)
	// Synchronously enforce path-overlap checks before controller status catches up
	// so a direct CR patch to path: "." cannot bypass sibling protection during restore.
	if repositoryRef != "" {
		repo, _ := getObject(ctx, call.Workspace.Client, bindings.RepositoryGVK, repositoryRef)
		projList := &appsv1alpha1.ProjectList{}
		if err := call.Workspace.Client.List(ctx, projList); err != nil {
			verbs.WriteError(w, r, call, fmt.Errorf("checking repository path overlaps: %w", err))
			return
		}
		if verr := checkLivePathOverlapWithList(projList.Items, repo, p); verr != nil {
			verbs.WriteError(w, r, call, verr)
			return
		}
		if sibName, sibPath, err := findAttachedSiblingOverlap(projList.Items, repo, p); err != nil {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "InvalidPath", "%v", err))
			return
		} else if sibName != "" {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "PathOverlap",
				"path %q overlaps sibling project %q (path %q); resolve the path conflict before restoring",
				projectPathOf(p), sibName, sibPath))
			return
		}
	}
	closure := projectClosureOf(p)
	ownedPath := projectPathOf(p)
	known, localNonClosure := s.commitKnownForProject(ctx, call, p, repositoryRef, closure, req.CommitSHA)
	if localNonClosure {
		verbs.WriteError(w, r, call, verbs.BadRequest("commit %q is not a successful commit for this project's closure", req.CommitSHA))
		return
	}
	if !known {
		if _, err := succeededCommit(ctx, call.Workspace.Client, repositoryRef, projectBranchOf(p), closure.spec(), req.CommitSHA); err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
	}
	scope := scopeOf(ctx, call, p)
	current, err := files.SourceRevision(ctx, scope)
	if err != nil {
		verbs.WriteError(w, r, call, fmt.Errorf("read workspace source revision: %w", err))
		return
	}
	expected := uint64(*req.ExpectedSourceRevision)
	if current != expected {
		verbs.WriteError(w, r, call, conflict("project files changed since History was loaded; refresh History and try again"))
		return
	}

	// Load target commit files into memory (preferring local git history, and
	// falling back to checkoutRepository when the commit is absent due to
	// shallow --depth=50 history), then apply atomically through
	// FileStore.ReplaceTree under lockMutation with ledger revision fencing.
	var (
		tree            []workspace.File
		preserve        []string
		preserveOmitted bool
		skipped         []string
		fromHistory     bool
	)
	if s.opts.History != nil {
		if swScope, _, ok := sourceWorkspaceScope(ctx, call.Workspace.Client, call.Cluster, p); ok {
			targetEntries, listErr := s.opts.History.ListTreeAtCommit(ctx, swScope, req.CommitSHA, ownedPath)
			switch {
			case listErr == nil:
				tree = make([]workspace.File, 0, len(targetEntries))
				readFailed := false
				for _, entry := range targetEntries {
					if ownedPath != "." && !fileUnderPath(ownedPath, entry.Path) {
						continue
					}
					if isTransientWorkspacePath(entry.Path) {
						continue
					}
					data, readErr := s.opts.History.ReadAtCommit(ctx, swScope, req.CommitSHA, entry.Path)
					if readErr != nil {
						if isMissingGitCommitErr(readErr) {
							readFailed = true
							break
						}
						verbs.WriteError(w, r, call, fmt.Errorf("read %q at commit %s: %w", entry.Path, req.CommitSHA, readErr))
						return
					}
					tree = append(tree, workspace.File{Path: entry.Path, Content: string(data)})
				}
				if !readFailed {
					fromHistory = true
				}
			case isMissingGitCommitErr(listErr):
				// Commit is older than the local shallow clone window; fall back to checkoutRepository.
			default:
				verbs.WriteError(w, r, call, fmt.Errorf("inspect commit %s at path %q: %w", req.CommitSHA, ownedPath, listErr))
				return
			}
		}
	}

	if !fromHistory {
		out, err := s.checkoutRepository(ctx, call, repositoryRef, req.CommitSHA)
		if err != nil {
			verbs.WriteError(w, r, call, loadError(fmt.Errorf("checkout repository at commit %s: %w", req.CommitSHA, err), ""))
			return
		}
		tree, err = exactRestoreFiles(req.CommitSHA, out)
		if err != nil {
			verbs.WriteError(w, r, call, badGateway("%v", err))
			return
		}
		var complete bool
		preserve, complete = skippedPaths(out.Skipped)
		preserveOmitted = !complete
		skipped = out.Skipped
		if ownedPath != "." {
			filtered := make([]workspace.File, 0, len(tree))
			for _, f := range tree {
				if fileUnderPath(ownedPath, f.Path) {
					filtered = append(filtered, f)
				}
			}
			tree = filtered
		}
	}

	if ownedPath != "." {
		// Scope restore strictly to ownedPath/** so sibling apps and root
		// files are never overwritten or deleted.
		listed, listErr := files.ListFiles(ctx, scope, workspace.ListOptions{Limit: workspace.MaxListLimit})
		if listErr != nil {
			verbs.WriteError(w, r, call, fmt.Errorf("list workspace files before restore: %w", listErr))
			return
		}
		if listed.Truncated {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusUnprocessableEntity, "WorkspaceTooLarge", "workspace exceeds the %d-file listing limit; cannot safely restore %q without truncating preserved paths", listed.Limit, ownedPath))
			return
		}
		hasOwnedNow := false
		for _, f := range listed.Files {
			if fileUnderPath(ownedPath, f.Path) {
				hasOwnedNow = true
			} else {
				preserve = append(preserve, f.Path)
			}
		}
		if len(tree) == 0 && hasOwnedNow {
			verbs.WriteError(w, r, call, verbs.BadRequest("commit %s has no files under %q; refusing to wipe existing project files", req.CommitSHA, ownedPath))
			return
		}
	}
	result, err := files.ReplaceTree(ctx, scope, workspace.ReplaceTreeOptions{
		Files:                  tree,
		ExpectedSourceRevision: &expected,
		PreservePaths:          preserve,
		PreserveOmitted:        preserveOmitted,
	})
	if err != nil {
		if errors.Is(err, workspace.ErrSourceRevisionConflict) || errors.Is(err, workspace.ErrMutationConflict) {
			verbs.WriteError(w, r, call, conflict("project files changed while the selected commit was loading; refresh History and try again"))
			return
		}
		verbs.WriteError(w, r, call, fmt.Errorf("replace project files: %w", err))
		return
	}
	sourceRev := result.SourceRevision
	if sourceRev == 0 {
		sourceRev = expected
	}
	verbs.WriteResult(w, r, call, restoreResponse{
		CommitSHA: req.CommitSHA, Written: result.Written, Deleted: result.Deleted,
		SourceRevision: sourceRev, Skipped: skipped,
	})
}

func isTransientWorkspacePath(rel string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if seg == ".assistant-snapshots" || strings.HasPrefix(seg, ".workspace-write-") {
			return true
		}
	}
	return false
}

func isMissingGitCommitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not a valid object name") ||
		strings.Contains(msg, "not a tree object") ||
		strings.Contains(msg, "bad object") ||
		strings.Contains(msg, "unknown revision") ||
		strings.Contains(msg, "missing object") ||
		strings.Contains(msg, "does not exist in")
}

// commitKnownForProject checks whether sha appears in the local closure-filtered
// History.Log. When absent from Log, it probes whether sha exists locally in git:
// if present locally (and Log was not truncated), localNonClosure=true so callers
// reject non-closure sibling commits instead of falling back; if absent locally
// (e.g. older than shallow --depth=50), both return false so callers fall back
// to RepositoryCommit verification + checkoutRepository.
func (s *Server) commitKnownForProject(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, repoRef string, closure projectClosure, sha string) (known bool, localNonClosure bool) {
	if s.opts.History == nil || repoRef == "" || !fullCommitSHA(sha) {
		return false, false
	}
	swScope, _, ok := sourceWorkspaceScope(ctx, call.Workspace.Client, call.Cluster, p)
	if !ok {
		return false, false
	}
	const logLimit = 200
	commits, err := s.opts.History.Log(ctx, swScope, workspace.LogOptions{ClosurePaths: closure.Patterns(), Limit: logLimit})
	if err != nil {
		return false, false
	}
	for _, c := range commits {
		if strings.EqualFold(strings.TrimSpace(c.SHA), sha) {
			return true, false
		}
	}
	if len(commits) < logLimit {
		if _, listErr := s.opts.History.ListTreeAtCommit(ctx, swScope, sha, "."); listErr == nil {
			return false, true
		}
	}
	return false, false
}

// linkedRepository is the Repository the project's source is in, or "".
func linkedRepository(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return ""
	}
	return strings.TrimSpace(p.Spec.Repository.RepositoryRef)
}

// succeededCommit is the RepositoryCommit of the project's Repository touching
// closure on branch that landed as sha: a restore goes only to a commit the
// project made.
func succeededCommit(ctx context.Context, reader client.Reader, repositoryRef, branch string, closure workspace.ClosureSpec, sha string) (*unstructured.Unstructured, error) {
	if repositoryRef == "" {
		return nil, verbs.BadRequest("project has no Code repository")
	}
	if sha == "" {
		return nil, verbs.BadRequest("commitSHA is required")
	}
	if !fullCommitSHA(sha) {
		return nil, verbs.BadRequest("commitSHA must be a full 40- or 64-character hexadecimal Git object ID")
	}
	commits, err := buildrun.ListCommitsForClosure(ctx, reader, repositoryRef, branch, closure)
	if err != nil {
		return nil, codeRequestError("list repository commits", err)
	}
	for i := range commits {
		if buildrun.CommitPhase(&commits[i]) == "Succeeded" && buildrun.CommitSHA(&commits[i]) == sha {
			return &commits[i], nil
		}
	}
	return nil, verbs.BadRequest("commit %q is not a successful commit for this project's repository", sha)
}

func fullCommitSHA(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// skipReasons are the suffixes the checkout appends to a skipped path
// ("public/logo.png (binary)").
var skipReasons = []string{" (binary)", " (file too large)", " (file-count cap)", " (total-size cap)"}

// skippedPaths are the paths of the checkout's skip entries. complete is
// false when an entry names none (the host truncated the tree, or the list
// was capped): a file the checkout omitted may then still be at the commit,
// and a restore must delete nothing.
func skippedPaths(skipped []string) (paths []string, complete bool) {
	complete = true
	for _, entry := range skipped {
		found := false
		for _, reason := range skipReasons {
			if p, ok := strings.CutSuffix(entry, reason); ok && strings.TrimSpace(p) != "" {
				paths, found = append(paths, p), true
				break
			}
		}
		if !found {
			complete = false
		}
	}
	return paths, complete
}

// exactRestoreFiles checks that the checkout is the commit asked for and
// decodes its files, before anything is written.
func exactRestoreFiles(sha string, out codecommit.Checkout) ([]workspace.File, error) {
	if got := strings.TrimSpace(out.CommitSHA); got != strings.TrimSpace(sha) {
		return nil, fmt.Errorf("checkout returned commit %q instead of requested commit %q", got, sha)
	}
	files := make([]workspace.File, 0, len(out.Files))
	for _, file := range out.Files {
		data, err := codecommit.DecodeContent(file.Content, file.Encoding)
		if err != nil {
			return nil, fmt.Errorf("checkout file %q: %w", file.Path, err)
		}
		files = append(files, workspace.File{Path: file.Path, Content: string(data)})
	}
	return files, nil
}
