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

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/sourceworkspace"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// discoverMonorepo is POST studios/{studio}/discover-monorepo: inspects a
// repository's tree/branch for monorepo manifests and returns candidate
// Projects with auto-computed includePaths plus any existing Projects on that
// repository+branch.
func (s *Server) discoverMonorepo(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req discoverMonorepoRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	repoRef := strings.TrimSpace(req.ExistingRepositoryRef)
	if repoRef == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("existingRepositoryRef is required"))
		return
	}
	if err := validateDiscoverBranch(strings.TrimSpace(req.Branch)); err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
		return
	}
	ctx := r.Context()
	if s.opts.Reviewer == nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "the add-on cannot check access to repositories"))
		return
	}
	allowed, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
		Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories", Name: repoRef, Verb: "get",
	})
	if err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "could not check access to Repository %q", repoRef))
		return
	}
	if !allowed {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusForbidden, "Forbidden", "you do not have permission to read Repository %q", repoRef))
		return
	}
	c := call.Workspace.Client
	repo, err := getObject(ctx, c, bindings.RepositoryGVK, repoRef)
	if err != nil {
		if apierrors.IsNotFound(err) {
			verbs.WriteError(w, r, call, verbs.BadRequest("Code repository %q not found", repoRef))
			return
		}
		verbs.WriteError(w, r, call, codeRequestError("get Code repository", err))
		return
	}
	defaultBranch := ""
	for _, field := range [][]string{{"status", "defaultBranch"}, {"spec", "defaultBranch"}} {
		if val, _, _ := unstructured.NestedString(repo.Object, field...); strings.TrimSpace(val) != "" {
			defaultBranch = strings.TrimSpace(val)
			break
		}
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = defaultBranch
	}
	siblings, err := listProjectsOnRepository(ctx, c, repoRef, normalizeBranchForCompare(branch, defaultBranch), defaultBranch)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	existing := make([]existingProjectSummary, 0, len(siblings))
	for _, sib := range siblings {
		existing = append(existing, existingProjectSummary{
			Name:        sib.Name,
			DisplayName: sib.DisplayName,
			Path:        sib.Path,
			Branch:      sib.Branch,
		})
	}

	var allPaths []string
	contents := map[string]string{}
	loaded := false
	// Prefer a local git-backed SourceWorkspace checkout when available (no 500-file cap).
	if s.opts.History != nil {
		swName := appsv1alpha1.SourceWorkspaceName(repoRef, normalizeBranchForCompare(branch, defaultBranch))
		sw := &appsv1alpha1.SourceWorkspace{}
		if getErr := c.Get(ctx, client.ObjectKey{Name: swName}, sw); getErr == nil {
			swScope := workspace.SourceWorkspaceScope{Cluster: call.Cluster, Name: sw.Name, UID: string(sw.UID)}
			if head, headErr := s.opts.History.HeadCommit(ctx, swScope); headErr == nil && head != "" {
				if entries, listErr := s.opts.History.ListTreeAtCommit(ctx, swScope, head, "."); listErr == nil {
					for _, entry := range entries {
						allPaths = append(allPaths, entry.Path)
						if isDiscoveryManifestPath(entry.Path) {
							if data, readErr := s.opts.History.ReadAtCommit(ctx, swScope, head, entry.Path); readErr == nil {
								contents[entry.Path] = string(data)
							}
						}
					}
					loaded = true
				}
			}
		}
	}
	// For cold discovery (no SourceWorkspace checkout yet), use a lightweight
	// partial clone (--filter=blob:none --no-checkout) via code's
	// mint-clone-token so >500-file monorepos discover every app without
	// hitting code checkout's 500-file ceiling.
	if !loaded && call.Workspace.Config != nil {
		if paths, files, pErr := discoverViaPartialClone(ctx, c, call.Workspace.Config, call.Cluster, repo, branch); pErr == nil {
			allPaths = paths
			contents = files
			loaded = true
		} else if ctx.Err() != nil {
			verbs.WriteError(w, r, call, unavailable("%v", ctx.Err()))
			return
		}
	}
	// Fallback to the code add-on checkout verb when git/clone-token is unavailable.
	if !loaded {
		out, err := s.checkoutRepository(ctx, call, repoRef, branch)
		if err != nil {
			verbs.WriteError(w, r, call, loadError(err, ""))
			return
		}
		for _, f := range out.Files {
			allPaths = append(allPaths, f.Path)
			if isDiscoveryManifestPath(f.Path) {
				data, decErr := codecommit.DecodeContent(f.Content, f.Encoding)
				if decErr == nil {
					contents[f.Path] = string(data)
				}
			}
		}
	}
	verbs.WriteResult(w, r, call, discoverMonorepoTree(allPaths, contents, repoRef, normalizeBranchForCompare(branch, defaultBranch), existing))
}

var discoverConnectionGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Connection"}

const (
	discoverCloneTimeout   = 30 * time.Second
	discoverMaxStdoutBytes = 32 << 20
	discoverMaxStderrBytes = 64 << 10
	discoverMaxBlobBytes   = 2 << 20
)

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

func validateDiscoverBranch(branch string) error {
	if branch == "" {
		return nil
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q: must not start with '-'", branch)
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "@{") || strings.ContainsAny(branch, " \t\r\n:~^?*[]\\") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid branch name %q", branch)
		}
	}
	return nil
}

func redactDiscoverSecrets(msg, rawToken, encodedAuth string) string {
	if rawToken != "" {
		msg = strings.ReplaceAll(msg, rawToken, "[REDACTED]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(rawToken), "[REDACTED]")
	}
	if encodedAuth != "" {
		msg = strings.ReplaceAll(msg, encodedAuth, "[REDACTED]")
	}
	return msg
}

func discoverGitEnv(encodedAuth string) []string {
	pathVal := os.Getenv("PATH")
	if pathVal == "" {
		pathVal = "/usr/local/bin:/usr/bin:/bin"
	}
	configs := [][2]string{
		{"http.followRedirects", "false"},
		{"core.symlinks", "false"},
		{"core.hooksPath", "/dev/null"},
		{"core.fsmonitor", "false"},
		{"core.sshCommand", "false"},
		{"protocol.file.allow", "never"},
		{"protocol.ext.allow", "never"},
		{"submodule.recurse", "false"},
	}
	if encodedAuth != "" {
		configs = append(configs, [2]string{"http.extraHeader", "Authorization: Basic " + encodedAuth})
	}
	env := make([]string, 0, 7+len(configs)*2)
	env = append(env,
		"PATH="+pathVal,
		"GIT_TERMINAL_PROMPT=0",
		"HOME=/nonexistent",
		"XDG_CONFIG_HOME=/nonexistent",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(configs)),
	)
	for i, kv := range configs {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]),
		)
	}
	return env
}

// discoverViaPartialClone performs a lightweight temporary partial clone with
// no working-tree checkout, lists all paths with `git ls-tree`, and batch-reads
// only discovery manifest blobs with `git cat-file --batch` so >500-file
// monorepos discover cleanly without leaking credentials or running hooks.
func discoverViaPartialClone(ctx context.Context, c client.Reader, cfg *rest.Config, cluster string, repo *unstructured.Unstructured, branch string) ([]string, map[string]string, error) {
	connName, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef")
	connName = strings.TrimSpace(connName)
	var conn *unstructured.Unstructured
	if connName != "" {
		conn = &unstructured.Unstructured{}
		conn.SetGroupVersionKind(discoverConnectionGVK)
		if err := c.Get(ctx, client.ObjectKey{Name: connName}, conn); err != nil {
			conn = nil
		}
	}
	owner, _, _ := unstructured.NestedString(repo.Object, "spec", "owner")
	if strings.TrimSpace(owner) == "" && conn != nil {
		owner, _, _ = unstructured.NestedString(conn.Object, "spec", "owner")
	}
	name, _, _ := unstructured.NestedString(repo.Object, "spec", "name")
	slug := strings.TrimSpace(owner) + "/" + strings.TrimSpace(name)
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(name) == "" {
		return nil, nil, fmt.Errorf("repository slug incomplete")
	}
	connUID := ""
	if conn != nil {
		connUID = string(conn.GetUID())
	}
	codeClient := &sourceworkspace.HTTPCodeClient{
		Configs: func(context.Context, string) (*rest.Config, error) { return cfg, nil },
	}
	creds, err := codeClient.MintCloneToken(ctx, sourceworkspace.RepoIdentity{
		Cluster:       cluster,
		RepositoryRef: repo.GetName(),
		RepositoryUID: string(repo.GetUID()),
		ConnectionUID: connUID,
		Slug:          slug,
	})
	if err != nil {
		return nil, nil, err
	}
	return discoverViaPartialCloneWithCreds(ctx, creds, branch)
}

func discoverViaPartialCloneWithCreds(ctx context.Context, creds workspace.CloneCredentials, branch string) ([]string, map[string]string, error) {
	return discoverViaPartialCloneWithCredsOpt(ctx, creds, branch, false)
}

func discoverViaPartialCloneWithCredsOpt(ctx context.Context, creds workspace.CloneCredentials, branch string, allowHTTP bool) ([]string, map[string]string, error) {
	remote := strings.TrimSpace(creds.RemoteURL)
	if strings.HasPrefix(remote, "-") {
		return nil, nil, fmt.Errorf("invalid clone URL")
	}
	parsedURL, err := url.Parse(remote)
	if err != nil || parsedURL.Host == "" {
		return nil, nil, fmt.Errorf("invalid clone URL")
	}
	if parsedURL.User != nil {
		return nil, nil, fmt.Errorf("clone URL must not embed userinfo credentials")
	}
	isHTTPS := parsedURL.Scheme == "https"
	isHTTP := allowHTTP && parsedURL.Scheme == "http"
	if !isHTTPS && !isHTTP {
		return nil, nil, fmt.Errorf("unsupported clone URL scheme (https required)")
	}
	br := strings.TrimSpace(branch)
	if err := validateDiscoverBranch(br); err != nil {
		return nil, nil, err
	}

	cloneCtx, cancel := context.WithTimeout(ctx, discoverCloneTimeout)
	defer cancel()

	tmpDir, err := os.MkdirTemp("", "railgrid-discover-*")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	encodedAuth := ""
	if creds.Token != "" {
		username := strings.TrimSpace(creds.Username)
		if username == "" {
			username = "x-access-token"
		}
		encodedAuth = base64.StdEncoding.EncodeToString([]byte(username + ":" + creds.Token))
	}
	gitEnv := discoverGitEnv(encodedAuth)

	runGit := func(dir string, stdin io.Reader, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(cloneCtx, "git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Env = gitEnv
		cmd.Stdin = stdin
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = 2 * time.Second
		stdout := &limitedBuffer{limit: discoverMaxStdoutBytes}
		stderr := &limitedBuffer{limit: discoverMaxStderrBytes}
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			msg := redactDiscoverSecrets(strings.TrimSpace(stderr.String()), creds.Token, encodedAuth)
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		if stdout.truncated {
			return nil, fmt.Errorf("git %s: output exceeded %d-byte limit", args[0], discoverMaxStdoutBytes)
		}
		return stdout.Bytes(), nil
	}

	cloneArgs := []string{"clone", "--depth=1", "--filter=blob:none", "--no-checkout", "--single-branch"}
	if br != "" {
		cloneArgs = append(cloneArgs, "--branch", br)
	}
	cloneArgs = append(cloneArgs, "--", remote, tmpDir)
	if _, err := runGit("", nil, cloneArgs...); err != nil {
		return nil, nil, err
	}
	if _, err := runGit(tmpDir, nil, "rev-parse", "--verify", "HEAD"); err != nil {
		if cloneCtx.Err() != nil {
			return nil, nil, cloneCtx.Err()
		}
		// Empty/unborn repository has no commits or files yet.
		return nil, map[string]string{}, nil
	}
	treeOut, err := runGit(tmpDir, nil, "ls-tree", "-r", "-l", "-z", "--", "HEAD")
	if err != nil {
		return nil, nil, err
	}
	var allPaths []string
	var manifestPaths []string
	for _, entry := range strings.Split(string(treeOut), "\x00") {
		if entry == "" {
			continue
		}
		meta, filePath, ok := strings.Cut(entry, "\t")
		if !ok || filePath == "" {
			continue
		}
		allPaths = append(allPaths, filePath)
		fields := strings.Fields(meta)
		if len(fields) < 4 {
			continue
		}
		mode, objType, sizeStr := fields[0], fields[1], fields[3]
		if objType != "blob" || (mode != "100644" && mode != "100755") {
			continue
		}
		size, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || size < 0 || size > discoverMaxBlobBytes {
			continue
		}
		if isDiscoveryManifestPath(filePath) && !strings.ContainsAny(filePath, "\r\n") {
			manifestPaths = append(manifestPaths, filePath)
		}
	}
	contents := make(map[string]string, len(manifestPaths))
	if len(manifestPaths) > 0 {
		var reqBuf strings.Builder
		for _, p := range manifestPaths {
			reqBuf.WriteString("HEAD:")
			reqBuf.WriteString(p)
			reqBuf.WriteByte('\n')
		}
		batchOut, err := runGit(tmpDir, strings.NewReader(reqBuf.String()), "cat-file", "--batch")
		if err != nil {
			return nil, nil, err
		}
		parseCatFileBatch(batchOut, manifestPaths, contents)
	}
	return allPaths, contents, nil
}

func parseCatFileBatch(data []byte, paths []string, out map[string]string) {
	rd := bufio.NewReader(bytes.NewReader(data))
	for _, p := range paths {
		header, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		header = strings.TrimSuffix(header, "\n")
		if strings.HasSuffix(header, " missing") || strings.HasSuffix(header, " ambiguous") || strings.HasSuffix(header, " excluded") {
			continue
		}
		fields := strings.Fields(header)
		if len(fields) < 3 {
			return
		}
		objType := fields[1]
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return
		}
		if objType != "blob" || size > discoverMaxBlobBytes {
			if _, err := io.CopyN(io.Discard, rd, size+1); err != nil {
				return
			}
			continue
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(rd, buf); err != nil {
			return
		}
		// Consume trailing newline delimiter after object body.
		if _, err := rd.ReadByte(); err != nil {
			return
		}
		out[p] = string(buf)
	}
}

// discoverMonorepoRequest is POST studios/{studio}/discover-monorepo input.
type discoverMonorepoRequest struct {
	ExistingRepositoryRef string `json:"existingRepositoryRef"`
	Branch                string `json:"branch,omitempty"`
}

// existingProjectSummary identifies an already-registered Project on a repo.
type existingProjectSummary struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Path        string `json:"path"`
	Branch      string `json:"branch,omitempty"`
}

// monorepoCandidate is one discovered candidate Project inside a repository.
type monorepoCandidate struct {
	Path              string   `json:"path"`
	SuggestedName     string   `json:"suggestedName"`
	DisplayName       string   `json:"displayName"`
	SuggestedTemplate string   `json:"suggestedTemplate"`
	IncludePaths      []string `json:"includePaths,omitempty"`
	Kind              string   `json:"kind,omitempty"`
	ExistingProject   string   `json:"existingProject,omitempty"`
	Markers           []string `json:"markers,omitempty"`
}

// discoverMonorepoResponse is POST studios/{studio}/discover-monorepo output.
type discoverMonorepoResponse struct {
	RepositoryRef    string                   `json:"repositoryRef"`
	Branch           string                   `json:"branch,omitempty"`
	WorkspaceFiles   []string                 `json:"workspaceFiles,omitempty"`
	Candidates       []monorepoCandidate      `json:"candidates"`
	ExistingProjects []existingProjectSummary `json:"existingProjects,omitempty"`
}

var (
	// rootWorkspaceManifestCandidates are shared config/lockfiles automatically
	// included in discovered Tier 2 closures when present at repository root.
	rootJSFiles = []string{
		"pnpm-workspace.yaml",
		"package.json",
		"pnpm-lock.yaml",
		"package-lock.json",
		"yarn.lock",
		"bun.lockb",
		"bun.lock",
		"turbo.json",
		"tsconfig.base.json",
		"tsconfig.json",
	}
	rootGoFiles = []string{
		"go.work",
		"go.work.sum",
		"go.mod",
		"go.sum",
	}
	rootPyFiles = []string{
		"pyproject.toml",
		"uv.lock",
		"poetry.lock",
		"requirements.txt",
	}
	rootRustFiles = []string{
		"Cargo.toml",
		"Cargo.lock",
	}
	ignoredDiscoveryDirs = map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		"dist":         true,
		"build":        true,
		"target":       true,
		".venv":        true,
		"__pycache__":  true,
		".next":        true,
		".turbo":       true,
		"testdata":     true,
		"fixtures":     true,
	}
)

// isDiscoveryManifestPath reports whether a repo-relative path should be read
// during monorepo workspace discovery.
func isDiscoveryManifestPath(filePath string) bool {
	clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(filePath), "./"))
	if clean == "" || clean == "." {
		return false
	}
	for _, seg := range strings.Split(clean, "/") {
		if ignoredDiscoveryDirs[seg] {
			return false
		}
	}
	base := path.Base(clean)
	switch base {
	case "pnpm-workspace.yaml", "pnpm-workspace.yml",
		"package.json", "turbo.json",
		"go.work", "go.mod",
		"pyproject.toml", "Cargo.toml",
		"Dockerfile":
		return true
	}
	if strings.HasPrefix(base, "Dockerfile.") {
		return true
	}
	return false
}

func isRootWorkspaceFile(filePath string) bool {
	clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(filePath), "./"))
	for _, list := range [][]string{rootJSFiles, rootGoFiles, rootPyFiles, rootRustFiles} {
		for _, candidate := range list {
			if clean == candidate {
				return true
			}
		}
	}
	return false
}

// discoverMonorepoTree inspects a repository's file list and selected manifest
// contents to identify workspace roots, candidate Projects, and transitive
// internal includePaths.
func discoverMonorepoTree(allPaths []string, contents map[string]string, repoRef, branch string, existing []existingProjectSummary) discoverMonorepoResponse {
	resp := discoverMonorepoResponse{
		RepositoryRef:    strings.TrimSpace(repoRef),
		Branch:           strings.TrimSpace(branch),
		Candidates:       []monorepoCandidate{},
		ExistingProjects: existing,
	}
	pathSet := make(map[string]bool, len(allPaths))
	var cleanPaths []string
	for _, raw := range allPaths {
		p := path.Clean(strings.TrimPrefix(strings.TrimSpace(raw), "./"))
		if p == "" || p == "." || pathSet[p] {
			continue
		}
		if hasIgnoredSegment(p) {
			continue
		}
		pathSet[p] = true
		cleanPaths = append(cleanPaths, p)
	}
	sort.Strings(cleanPaths)

	// Collect root workspace files present in the repo.
	var workspaceFiles []string
	for _, p := range cleanPaths {
		if isRootWorkspaceFile(p) {
			workspaceFiles = append(workspaceFiles, p)
		}
	}
	resp.WorkspaceFiles = workspaceFiles

	// Collect JS/Go/Python/Rust workspace glob patterns (including !negations) from root manifests.
	jsInclude, jsExclude := parseJSWorkspaceGlobs(contents)
	goWorkDirs := parseGoWorkDirs(contents["go.work"])
	uvInclude, uvExclude := parseUVWorkspaceGlobs(contents["pyproject.toml"])
	cargoInclude, cargoExclude := parseCargoWorkspaceGlobs(contents["Cargo.toml"])

	hasMonorepoRoot := len(jsInclude) > 0 || len(goWorkDirs) > 0 || len(uvInclude) > 0 || len(cargoInclude) > 0 || pathSet["turbo.json"]

	// Discover all directories containing manifest files or Dockerfiles.
	dirMarkers := map[string][]string{}
	addMarker := func(dir, marker string) {
		if dir == "" {
			dir = "."
		}
		for _, m := range dirMarkers[dir] {
			if m == marker {
				return
			}
		}
		dirMarkers[dir] = append(dirMarkers[dir], marker)
	}
	for _, p := range cleanPaths {
		dir := path.Dir(p)
		base := path.Base(p)
		switch {
		case base == "package.json":
			addMarker(dir, "package.json")
		case base == "go.mod":
			addMarker(dir, "go.mod")
		case base == "pyproject.toml":
			addMarker(dir, "pyproject.toml")
		case base == "Cargo.toml":
			addMarker(dir, "Cargo.toml")
		case base == "Dockerfile" || strings.HasPrefix(base, "Dockerfile."):
			addMarker(dir, base)
		case base == "main.go" && strings.HasPrefix(dir, "cmd/"):
			addMarker(dir, "main.go")
		case base == "index.html" && dir == ".":
			addMarker(dir, "index.html")
		}
	}

	// Build internal package indexes for transitive includePaths resolution.
	jsPkgByName := map[string]jsPackageInfo{}
	jsPkgByDir := map[string]jsPackageInfo{}
	for dir, markers := range dirMarkers {
		if dir == "." || !containsString(markers, "package.json") {
			continue
		}
		raw := contents[path.Join(dir, "package.json")]
		info := parseJSPackage(dir, raw)
		if info.Name != "" {
			jsPkgByName[info.Name] = info
		}
		jsPkgByDir[dir] = info
	}

	uvPkgByName := map[string]string{}
	for dir, markers := range dirMarkers {
		if dir == "." || !containsString(markers, "pyproject.toml") {
			continue
		}
		if name := parseTOMLProjectName(contents[path.Join(dir, "pyproject.toml")]); name != "" {
			uvPkgByName[normalizePyName(name)] = dir
		}
	}

	rootGoModule := parseGoModulePath(contents["go.mod"])

	// Identify candidate app directories.
	candidateDirs := map[string]string{} // dir -> kind
	addCandidate := func(dir, kind string) {
		if dir == "" {
			dir = "."
		}
		if _, exists := candidateDirs[dir]; !exists {
			candidateDirs[dir] = kind
		}
	}

	// 1. JS workspace members (excluding likely library-only packages unless Dockerfile present).
	for dir := range dirMarkers {
		if dir == "." {
			continue
		}
		if matchesAnyGlob(jsInclude, dir) && !matchesAnyGlob(jsExclude, dir) && containsString(dirMarkers[dir], "package.json") {
			if isLikelyAppDir(dir, dirMarkers[dir]) {
				addCandidate(dir, "node")
			}
		}
	}

	// 2. Go workspaces and cmd/* binaries.
	for _, dir := range goWorkDirs {
		if dir != "." && len(dirMarkers[dir]) > 0 && isLikelyAppDir(dir, dirMarkers[dir]) {
			addCandidate(dir, "go")
		}
	}
	if rootGoModule != "" {
		for dir, markers := range dirMarkers {
			if strings.HasPrefix(dir, "cmd/") && (containsString(markers, "main.go") || hasDockerfile(markers)) {
				// Only direct cmd/<name> directories unless deeper Dockerfile exists.
				if strings.Count(dir, "/") == 1 || hasDockerfile(markers) {
					addCandidate(dir, "go")
				}
			}
		}
	}

	// 3. Python uv workspace members.
	for dir := range dirMarkers {
		if dir == "." {
			continue
		}
		if matchesAnyGlob(uvInclude, dir) && !matchesAnyGlob(uvExclude, dir) && containsString(dirMarkers[dir], "pyproject.toml") {
			if isLikelyAppDir(dir, dirMarkers[dir]) {
				addCandidate(dir, "python")
			}
		}
	}

	// 4. Cargo workspace members.
	for dir := range dirMarkers {
		if dir == "." {
			continue
		}
		if matchesAnyGlob(cargoInclude, dir) && !matchesAnyGlob(cargoExclude, dir) && containsString(dirMarkers[dir], "Cargo.toml") {
			if isLikelyAppDir(dir, dirMarkers[dir]) {
				addCandidate(dir, "rust")
			}
		}
	}

	// 5. Any directory with a Dockerfile (excluding nested dirs inside an existing candidate).
	for dir, markers := range dirMarkers {
		if hasDockerfile(markers) {
			if dir == "." && hasMonorepoRoot {
				continue
			}
			kind := inferDirKind(markers)
			if kind == "" {
				kind = "docker"
			}
			addCandidate(dir, kind)
		}
	}

	// Fallback: if no sub-app candidates were found, check root "." markers.
	if len(candidateDirs) == 0 {
		if markers := dirMarkers["."]; len(markers) > 0 {
			addCandidate(".", inferDirKind(markers))
		}
	}

	// If root "." is present alongside sub-apps in a monorepo, drop ".".
	if len(candidateDirs) > 1 {
		delete(candidateDirs, ".")
	}

	// Exclude nested directories inside an already-selected parent candidate
	// so sibling candidates never overlap on Project creation.
	allCandidateDirs := make([]string, 0, len(candidateDirs))
	for d := range candidateDirs {
		allCandidateDirs = append(allCandidateDirs, d)
	}
	sort.Slice(allCandidateDirs, func(i, j int) bool {
		if len(allCandidateDirs[i]) != len(allCandidateDirs[j]) {
			return len(allCandidateDirs[i]) < len(allCandidateDirs[j])
		}
		return allCandidateDirs[i] < allCandidateDirs[j]
	})
	var dirs []string
	for _, d := range allCandidateDirs {
		nested := false
		for _, parent := range dirs {
			if parent != "." && strings.HasPrefix(d, parent+"/") {
				nested = true
				break
			}
		}
		if !nested {
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)

	usedNames := map[string]int{}
	for _, dir := range dirs {
		kind := candidateDirs[dir]
		markers := append([]string(nil), dirMarkers[dir]...)
		sort.Strings(markers)
		includes := computeCandidateIncludes(dir, kind, pathSet, contents, jsPkgByName, jsPkgByDir, uvPkgByName, rootGoModule)
		name := suggestCandidateName(dir, repoRef, jsPkgByDir[dir].Name)
		origName := name
		if count := usedNames[origName]; count > 0 {
			usedNames[origName]++
			alt := slugify(strings.ReplaceAll(dir, "/", "-"))
			if alt != "" && usedNames[alt] == 0 {
				name = alt
			} else {
				name = fmt.Sprintf("%s-%d", origName, count+1)
			}
		}
		usedNames[name]++
		cand := monorepoCandidate{
			Path:              dir,
			SuggestedName:     name,
			DisplayName:       humanizeName(name),
			SuggestedTemplate: suggestTemplate(kind, dir, markers, contents),
			IncludePaths:      includes,
			Kind:              kind,
			ExistingProject:   findExistingOverlap(dir, existing),
			Markers:           markers,
		}
		resp.Candidates = append(resp.Candidates, cand)
	}
	return resp
}

func hasIgnoredSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if ignoredDiscoveryDirs[seg] {
			return true
		}
	}
	return false
}

func hasDockerfile(markers []string) bool {
	for _, m := range markers {
		if m == "Dockerfile" || strings.HasPrefix(m, "Dockerfile.") {
			return true
		}
	}
	return false
}

func inferDirKind(markers []string) string {
	switch {
	case containsString(markers, "package.json"):
		return "node"
	case containsString(markers, "go.mod") || containsString(markers, "main.go"):
		return "go"
	case containsString(markers, "pyproject.toml"):
		return "python"
	case containsString(markers, "Cargo.toml"):
		return "rust"
	case hasDockerfile(markers):
		return "docker"
	case containsString(markers, "index.html"):
		return "static"
	default:
		return ""
	}
}

func isLikelyAppDir(dir string, markers []string) bool {
	if hasDockerfile(markers) {
		return true
	}
	top := strings.ToLower(strings.Split(dir, "/")[0])
	switch top {
	case "apps", "services", "cmd", "web", "api", "frontend", "backend":
		return true
	case "packages", "libs", "shared", "internal", "pkg", "crates":
		return false
	}
	return true
}

func computeCandidateIncludes(
	dir, kind string,
	pathSet map[string]bool,
	contents map[string]string,
	jsPkgByName map[string]jsPackageInfo,
	jsPkgByDir map[string]jsPackageInfo,
	uvPkgByName map[string]string,
	rootGoModule string,
) []string {
	if dir == "." {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] || fileUnderPath(dir, p) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}

	switch kind {
	case "node":
		for _, f := range rootJSFiles {
			if pathSet[f] {
				add(f)
			}
		}
		// Transitively resolve internal workspace package dependencies.
		queue := []jsPackageInfo{jsPkgByDir[dir]}
		visited := map[string]bool{dir: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, dep := range cur.Deps {
				pkg, ok := jsPkgByName[dep]
				if !ok || visited[pkg.Dir] {
					continue
				}
				visited[pkg.Dir] = true
				add(pkg.Dir + "/**")
				queue = append(queue, pkg)
			}
		}
	case "go":
		for _, f := range rootGoFiles {
			if pathSet[f] {
				add(f)
			}
		}
		// Include replace directives pointing to relative sibling modules.
		modFile := path.Join(dir, "go.mod")
		if _, ok := contents[modFile]; !ok {
			modFile = "go.mod"
		}
		for _, rel := range parseGoModReplaces(contents[modFile], path.Dir(modFile)) {
			add(rel + "/**")
		}
		// Root-module cmd/* binaries commonly depend on shared internal/ and pkg/.
		if rootGoModule != "" && strings.HasPrefix(dir, "cmd/") {
			for _, sharedDir := range []string{"internal", "pkg", "api"} {
				if hasAnyUnder(pathSet, sharedDir) {
					add(sharedDir + "/**")
				}
			}
		}
	case "python":
		for _, f := range rootPyFiles {
			if pathSet[f] {
				add(f)
			}
		}
		for _, dep := range parseUVWorkspaceSources(contents[path.Join(dir, "pyproject.toml")]) {
			if pkgDir, ok := uvPkgByName[normalizePyName(dep)]; ok && pkgDir != dir {
				add(pkgDir + "/**")
			}
		}
	case "rust":
		for _, f := range rootRustFiles {
			if pathSet[f] {
				add(f)
			}
		}
		for _, rel := range parseCargoPathDeps(contents[path.Join(dir, "Cargo.toml")], dir) {
			add(rel + "/**")
		}
	case "docker":
		// Include root lockfiles only if present and not tied to another dir.
		for _, f := range []string{"pnpm-workspace.yaml", "package.json", "go.work", "go.mod"} {
			if pathSet[f] {
				add(f)
			}
		}
	}
	return out
}

func hasAnyUnder(pathSet map[string]bool, dir string) bool {
	prefix := dir + "/"
	for p := range pathSet {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func suggestCandidateName(dir, repoRef, pkgName string) string {
	var raw string
	if dir == "." {
		raw = repoRef
	} else {
		raw = path.Base(dir)
		if raw == "" || raw == "." {
			raw = pkgName
		}
	}
	// Strip npm scope if used.
	if i := strings.LastIndex(raw, "/"); i >= 0 {
		raw = raw[i+1:]
	}
	s := slugify(raw)
	if s == "" {
		return "app"
	}
	return s
}

func humanizeName(slug string) string {
	parts := strings.Split(slug, "-")
	for i, part := range parts {
		if part == "" {
			continue
		}
		runes := []rune(part)
		runes[0] = unicode.ToUpper(runes[0])
		parts[i] = string(runes)
	}
	return strings.Join(parts, " ")
}

func suggestTemplate(kind, dir string, markers []string, contents map[string]string) string {
	lowerDir := strings.ToLower(dir)
	if strings.Contains(lowerDir, "api") || strings.Contains(lowerDir, "backend") || strings.Contains(lowerDir, "server") {
		return "application"
	}
	if kind == "node" {
		pkgPath := "package.json"
		if dir != "." {
			pkgPath = path.Join(dir, "package.json")
		}
		lowerPkg := strings.ToLower(contents[pkgPath])
		if strings.Contains(lowerPkg, "\"pg\"") || strings.Contains(lowerPkg, "\"prisma\"") ||
			strings.Contains(lowerPkg, "\"drizzle-orm\"") || strings.Contains(lowerPkg, "\"express\"") ||
			strings.Contains(lowerPkg, "\"fastify\"") || strings.Contains(lowerPkg, "\"@nestjs/") {
			return "application"
		}
		return "simple-webapp"
	}
	if kind == "go" || kind == "python" || kind == "rust" {
		return "application"
	}
	if containsString(markers, "index.html") {
		return "simple-webapp"
	}
	return "simple-webapp"
}

func findExistingOverlap(dir string, existing []existingProjectSummary) string {
	sorted := append([]existingProjectSummary(nil), existing...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Path != sorted[j].Path {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Name < sorted[j].Name
	})
	for _, ex := range sorted {
		if pathsOverlap(dir, ex.Path) {
			return ex.Name
		}
	}
	return ""
}

// --- Manifest parsers (zero external dependencies) ---

type jsPackageInfo struct {
	Dir  string
	Name string
	Deps []string
}

func parseJSPackage(dir, raw string) jsPackageInfo {
	info := jsPackageInfo{Dir: dir}
	if strings.TrimSpace(raw) == "" {
		return info
	}
	var doc struct {
		Name             string            `json:"name"`
		Dependencies     map[string]string `json:"dependencies"`
		DevDependencies  map[string]string `json:"devDependencies"`
		PeerDependencies map[string]string `json:"peerDependencies"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return info
	}
	info.Name = strings.TrimSpace(doc.Name)
	seen := map[string]bool{}
	for _, deps := range []map[string]string{doc.Dependencies, doc.DevDependencies, doc.PeerDependencies} {
		for dep := range deps {
			if !seen[dep] {
				seen[dep] = true
				info.Deps = append(info.Deps, dep)
			}
		}
	}
	sort.Strings(info.Deps)
	return info
}

func parseJSWorkspaceGlobs(contents map[string]string) (include, exclude []string) {
	var globs []string
	// pnpm-workspace.yaml / .yml
	for _, name := range []string{"pnpm-workspace.yaml", "pnpm-workspace.yml"} {
		if raw := contents[name]; raw != "" {
			globs = append(globs, parsePNPMWorkspaceYAML(raw)...)
		}
	}
	// package.json workspaces
	if raw := contents["package.json"]; raw != "" {
		var doc struct {
			Workspaces json.RawMessage `json:"workspaces"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err == nil && len(doc.Workspaces) > 0 {
			var arr []string
			if json.Unmarshal(doc.Workspaces, &arr) == nil {
				globs = append(globs, arr...)
			} else {
				var obj struct {
					Packages []string `json:"packages"`
				}
				if json.Unmarshal(doc.Workspaces, &obj) == nil {
					globs = append(globs, obj.Packages...)
				}
			}
		}
	}
	return splitGlobs(globs)
}

func parsePNPMWorkspaceYAML(raw string) []string {
	var out []string
	inPackages := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !inPackages {
			if strings.HasPrefix(trimmed, "packages:") {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "packages:"))
				if rest != "" {
					out = append(out, parseInlineList(rest)...)
				} else {
					inPackages = true
				}
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "-") {
			// Another top-level YAML key ended packages:.
			if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
				break
			}
			continue
		}
		item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
		item = strings.Trim(item, `"'`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseInlineList(raw string) []string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.Trim(strings.TrimSpace(part), `"'`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseGoWorkDirs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	inBlock := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if inBlock {
			if trimmed == ")" {
				inBlock = false
				continue
			}
			dir := strings.Trim(trimmed, `"`)
			if clean, err := normalizeRepoPath(dir); err == nil {
				out = append(out, clean)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "use ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "use "))
			if rest == "(" {
				inBlock = true
				continue
			}
			dir := strings.Trim(rest, `"`)
			if clean, err := normalizeRepoPath(dir); err == nil {
				out = append(out, clean)
			}
		}
	}
	return out
}

func parseGoModulePath(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`)
		}
	}
	return ""
}

func parseGoModReplaces(raw, modDir string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	inBlock := false
	addReplace := func(line string) {
		_, rhs, ok := strings.Cut(line, "=>")
		if !ok {
			return
		}
		target := strings.TrimSpace(rhs)
		if fields := strings.Fields(target); len(fields) > 0 {
			target = fields[0]
		}
		if !strings.HasPrefix(target, ".") {
			return
		}
		joined := path.Clean(path.Join(modDir, target))
		if joined != "." && !strings.HasPrefix(joined, "..") {
			out = append(out, joined)
		}
	}
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if inBlock {
			if trimmed == ")" {
				inBlock = false
				continue
			}
			addReplace(trimmed)
			continue
		}
		if strings.HasPrefix(trimmed, "replace ") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "replace "))
			if rest == "(" {
				inBlock = true
				continue
			}
			addReplace(rest)
		}
	}
	return out
}

func parseUVWorkspaceGlobs(raw string) (include, exclude []string) {
	include, exclude = splitGlobs(parseTOMLSectionArray(raw, "tool.uv.workspace", "members"))
	exInc, _ := splitGlobs(parseTOMLSectionArray(raw, "tool.uv.workspace", "exclude"))
	exclude = append(exclude, exInc...)
	return include, exclude
}

func parseCargoWorkspaceGlobs(raw string) (include, exclude []string) {
	include, exclude = splitGlobs(parseTOMLSectionArray(raw, "workspace", "members"))
	exInc, _ := splitGlobs(parseTOMLSectionArray(raw, "workspace", "exclude"))
	exclude = append(exclude, exInc...)
	return include, exclude
}

func parseTOMLSectionArray(raw, section, key string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	inSection := false
	var buf strings.Builder
	collecting := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inSection = sec == section
			collecting = false
			continue
		}
		if !inSection {
			continue
		}
		if collecting {
			buf.WriteString(" ")
			buf.WriteString(trimmed)
			if strings.Contains(trimmed, "]") {
				break
			}
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == key {
			buf.WriteString(strings.TrimSpace(v))
			if strings.Contains(v, "]") {
				break
			}
			collecting = true
		}
	}
	return parseInlineList(buf.String())
}

func parseTOMLProjectName(raw string) string {
	inProject := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inProject = strings.TrimSpace(trimmed[1:len(trimmed)-1]) == "project"
			continue
		}
		if inProject {
			if k, v, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == "name" {
				return strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	return ""
}

var uvSourceRE = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*=\s*\{[^}]*workspace\s*=\s*true[^}]*\}`)

func parseUVWorkspaceSources(raw string) []string {
	var out []string
	inSection := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inSection = strings.TrimSpace(trimmed[1:len(trimmed)-1]) == "tool.uv.sources"
			continue
		}
		if inSection {
			if m := uvSourceRE.FindStringSubmatch(trimmed); len(m) == 2 {
				out = append(out, m[1])
			}
		}
	}
	return out
}

var cargoPathDepRE = regexp.MustCompile(`path\s*=\s*["']([^"']+)["']`)

func parseCargoPathDeps(raw, dir string) []string {
	var out []string
	inDeps := false
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inDeps = sec == "dependencies" || sec == "dev-dependencies" || sec == "build-dependencies"
			continue
		}
		if inDeps {
			if m := cargoPathDepRE.FindStringSubmatch(trimmed); len(m) == 2 {
				joined := path.Clean(path.Join(dir, m[1]))
				if joined != "." && !strings.HasPrefix(joined, "..") {
					out = append(out, joined)
				}
			}
		}
	}
	return out
}

func normalizePyName(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "_", "-")
}

func splitGlobs(in []string) (include, exclude []string) {
	seenInc := map[string]bool{}
	seenExc := map[string]bool{}
	for _, g := range in {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		neg := strings.HasPrefix(g, "!")
		if neg {
			g = strings.TrimSpace(strings.TrimPrefix(g, "!"))
		}
		g = path.Clean(strings.TrimPrefix(g, "./"))
		if g == "" || g == "." || strings.HasPrefix(g, "..") {
			continue
		}
		if neg {
			if !seenExc[g] {
				seenExc[g] = true
				exclude = append(exclude, g)
			}
		} else {
			if !seenInc[g] {
				seenInc[g] = true
				include = append(include, g)
			}
		}
	}
	return include, exclude
}

func matchesAnyGlob(globs []string, dir string) bool {
	for _, g := range globs {
		if g == dir {
			return true
		}
		if strings.ContainsAny(g, "*?[") && matchClosureGlob(g, dir) {
			return true
		}
	}
	return false
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
