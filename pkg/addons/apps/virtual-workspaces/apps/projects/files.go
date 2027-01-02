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

// The working copy's files, for the code explorer: the live development
// source, what the sandbox runs. A read needs the verb; a write also needs
// the project not to be on its way out, and an exact file version, so two
// writers never overwrite each other. Every write marks its paths
// uncommitted, which the Project reconciler commits.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	// uploadMaxFiles bounds one upload.
	uploadMaxFiles = 100
	// uploadMaxBytes bounds one upload's decoded files: what one commit or
	// sync carries.
	uploadMaxBytes = 48 << 20
	// uploadMaxInputBytes bounds an upload's body: its files as base64, in
	// JSON.
	uploadMaxInputBytes = uploadMaxBytes*4/3 + 1<<20
	// writeMaxInputBytes bounds files-content's body: one binary file as
	// base64, in JSON.
	writeMaxInputBytes = workspace.MaxBinaryWriteBytes*4/3 + 1<<20
)

// fileContentView is files-content's read. Every member is always there: a
// binary file has no content and a whole-file version.
type fileContentView struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Version   string `json:"version"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
	Size      int64  `json:"size"`
}

// fileWriteView is one written file.
type fileWriteView struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
	Binary  bool   `json:"binary"`
	// Created is a file that did not exist before the write.
	Created bool `json:"created,omitempty"`
}

// fileContent is a file's bytes as a body carries them: UTF-8 text as it
// is, anything else as base64 (encoding "base64").
type fileContent struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

func (f fileContent) bytes() ([]byte, error) {
	return codecommit.DecodeContent(f.Content, f.Encoding)
}

// fileEntryView extends workspace.FileInfo with monorepo ownership metadata.
type fileEntryView struct {
	Path         string `json:"path"`
	Size         int64  `json:"size,omitempty"`
	Ownership    string `json:"ownership,omitempty"`
	OwnerProject string `json:"ownerProject,omitempty"`
}

type listFilesView struct {
	Files     []fileEntryView `json:"files"`
	Truncated bool            `json:"truncated,omitempty"`
	Limit     int             `json:"limit,omitempty"`
	Scope     string          `json:"scope,omitempty"`
}

// listFiles is GET projects/{project}/file-list: defaults to the Project's closure
// (path + includePaths + workflowFile); pass ?scope=workspace to browse the
// full shared SourceWorkspace. Each entry reports ownership metadata.
func (s *Server) listFiles(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, files, ctx, ok := s.fileCall(w, r, call)
	if !ok {
		return
	}
	scope := scopeOf(ctx, call, p)
	revision, err := files.SourceRevision(ctx, scope)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if revision > 1 {
		exists, err := files.SourceTreeExists(ctx, scope)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if !exists {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "WorkspaceSourceUnavailable", "Project files are unavailable on this replica. Restore the project workspace volume or recover saved files from Git before editing."))
			return
		}
	}
	listScope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if listScope != "workspace" {
		listScope = "closure"
	}
	closure := projectClosureOf(p)
	listOpts := workspace.ListOptions{Limit: workspace.MaxListLimit}
	if listScope != "workspace" && closure.Path != "." {
		listOpts.Filter = func(rel string) bool {
			return closure.InClosure(rel) || workspace.IsRootWorkspaceManifest(rel)
		}
	}
	list, err := files.ListFiles(ctx, scope, listOpts)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	siblings, err := listSiblingProjects(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	entries := make([]fileEntryView, 0, len(list.Files))
	for _, f := range list.Files {
		own, owner := classifyOwnership(closure, siblings, f.Path)
		entries = append(entries, fileEntryView{
			Path:         f.Path,
			Size:         f.Size,
			Ownership:    own,
			OwnerProject: owner,
		})
	}
	verbs.WriteResult(w, r, call, listFilesView{
		Files:     entries,
		Truncated: list.Truncated,
		Limit:     list.Limit,
		Scope:     listScope,
	})
}

// readFile is GET projects/{project}/files-content?path=: one file, bounded,
// with its version.
func (s *Server) readFile(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, files, ctx, ok := s.fileCall(w, r, call)
	if !ok {
		return
	}
	filePath, verr := pathParam(r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	content, err := files.ReadFile(ctx, scopeOf(ctx, call, p), workspace.ReadOptions{Path: filePath, MaxBytes: workspace.MaxReadMaxBytes})
	if err != nil {
		verbs.WriteError(w, r, call, fileError(err))
		return
	}
	verbs.WriteResult(w, r, call, fileContentView{
		Path: content.Path, Content: content.Content, Version: content.Version,
		Binary: content.Binary, Truncated: content.Truncated, Size: content.Size,
	})
}

// readFileRaw is GET projects/{project}/files-raw?path=[&download=1]: a
// file's bytes, for a preview or a download, with its version as the ETag.
// It answers with the file rather than an envelope, so it can be an image's
// source.
func (s *Server) readFileRaw(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, files, ctx, ok := s.fileCall(w, r, call)
	if !ok {
		return
	}
	filePath, verr := pathParam(r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	f, meta, err := files.OpenVersionedFile(ctx, scopeOf(ctx, call, p), filePath)
	if err != nil {
		verbs.WriteError(w, r, call, fileError(err))
		return
	}
	defer func() { _ = f.Close() }()
	etag := `"` + meta.Version + `"`
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match != "" && etagMatches(match, meta.Version) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	name := path.Base(meta.Path)
	header := w.Header()
	header.Set("Content-Type", rawContentType(name))
	header.Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	header.Set("ETag", etag)
	header.Set("Cache-Control", "private, no-cache")
	header.Set("X-Content-Type-Options", "nosniff")
	// A person's file is served from the add-on's origin: a navigation to
	// one (HTML, SVG) must not run script or load anything.
	header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	disposition := "inline"
	if download, _ := strconv.ParseBool(r.URL.Query().Get("download")); download {
		disposition = "attachment"
	}
	header.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, contextReader{ctx: ctx, reader: f})
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// extensionTypes fills in web-asset types Go's table (and a minimal image's
// mime.types) lacks.
var extensionTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".bmp": "image/bmp", ".svg": "image/svg+xml",
	".glb": "model/gltf-binary", ".gltf": "model/gltf+json", ".obj": "model/obj", ".stl": "model/stl",
	".usdz": "model/vnd.usdz+zip", ".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf",
	".otf": "font/otf", ".ico": "image/vnd.microsoft.icon", ".mp3": "audio/mpeg", ".wav": "audio/wav",
	".ogg": "audio/ogg", ".mp4": "video/mp4", ".webm": "video/webm", ".zip": "application/zip",
}

// rawContentType is a file's Content-Type by its extension. A document type
// is served as text, so a raw file never becomes a page of the origin.
func rawContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	contentType, ok := extensionTypes[ext]
	if !ok {
		contentType = mime.TypeByExtension(ext)
	}
	if contentType == "" {
		return "application/octet-stream"
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "application/octet-stream"
	}
	switch mediaType {
	case "text/html", "application/xhtml+xml", "application/xml", "text/xml":
		return "text/plain; charset=utf-8"
	}
	return contentType
}

// writeFile is PUT projects/{project}/files-content?path=, with
// {"input": {"content", "encoding"}}: If-None-Match: * creates the file
// only, If-Match: "<version>" replaces it only while it is that version.
func (s *Server) writeFile(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	filePath, verr := pathParam(r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	createOnly := false
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match != "" {
		if match != "*" {
			verbs.WriteError(w, r, call, verbs.BadRequest("If-None-Match supports only * (create only)"))
			return
		}
		createOnly = true
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if createOnly && ifMatch != "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("If-Match and If-None-Match cannot be combined"))
		return
	}
	expected := etagValue(ifMatch)
	if !createOnly && (ifMatch == "" || ifMatch == "*" || strings.HasPrefix(ifMatch, "W/") || strings.Contains(ifMatch, ",") || expected == "") {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusPreconditionRequired, "PreconditionRequired", "Use If-None-Match: * to create a file or If-Match with its exact current version to replace it"))
		return
	}
	var body fileContent
	if err := verbs.DecodeInput(w, r, writeMaxInputBytes, &body); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	data, err := body.bytes()
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
		return
	}
	if len(data) > workspace.MaxBinaryWriteBytes {
		verbs.WriteError(w, r, call, tooLarge("file exceeds the %d-byte binary limit", workspace.MaxBinaryWriteBytes))
		return
	}
	p, files, ctx, ok := s.fileWriteCall(w, r, call)
	if !ok {
		return
	}
	if verr := checkWriteBoundary(ctx, call.Workspace.Client, p, filePath); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	opts := workspace.PutOptions{Path: filePath, Data: data, CreateOnly: createOnly}
	if !createOnly {
		opts.ExpectedVersion = expected
	}
	result, err := files.PutFile(ctx, scopeOf(ctx, call, p), opts)
	if err != nil {
		verbs.WriteError(w, r, call, writeError(err, true))
		return
	}
	// The write marked the path uncommitted with its revision.
	verbs.WriteResult(w, r, call, fileWriteView{Path: result.Path, Size: result.Size, Version: result.Version, Binary: result.Binary, Created: result.Created})
}

// deleteFile is DELETE projects/{project}/files-content?path=, with the
// file's exact version in If-Match.
func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	filePath, verr := pathParam(r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	expected := etagValue(raw)
	if expected == "" || expected == "*" || strings.HasPrefix(raw, "W/") || strings.Contains(raw, ",") {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusPreconditionRequired, "PreconditionRequired", "If-Match with the exact current file version is required for deletion"))
		return
	}
	p, files, ctx, ok := s.fileWriteCall(w, r, call)
	if !ok {
		return
	}
	if verr := checkWriteBoundary(ctx, call.Workspace.Client, p, filePath); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	if _, err := files.DeleteFile(ctx, scopeOf(ctx, call, p), workspace.DeleteOptions{Path: filePath, ExpectedVersion: expected}); err != nil {
		var mutation *workspace.MutationError
		if errors.As(err, &mutation) && mutation.Code == workspace.MutationErrorTargetNotFound {
			verbs.WriteError(w, r, call, notFound("file not found"))
			return
		}
		verbs.WriteError(w, r, call, writeError(err, true))
		return
	}
	// The deletion recorded itself in the ledger, which the development
	// sync and the commit follow.
	verbs.WriteResult(w, r, call, map[string]any{"path": filePath, "deleted": true})
}

// uploadRequest is files-upload's input: files into dir ("" is the root),
// replacing ones that exist only with overwrite and each one's version.
type uploadRequest struct {
	Dir              string            `json:"dir,omitempty"`
	Overwrite        bool              `json:"overwrite,omitempty"`
	ExpectedVersions map[string]string `json:"expectedVersions,omitempty"`
	Files            []uploadFile      `json:"files"`
}

type uploadFile struct {
	// Name is the file's name, or its path below dir.
	Name string `json:"name"`
	fileContent
}

// uploadFiles is POST projects/{project}/files-upload: every file created or
// replaced in one transaction, or none.
func (s *Server) uploadFiles(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req uploadRequest
	if err := verbs.DecodeInput(w, r, uploadMaxInputBytes, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if len(req.Files) == 0 {
		verbs.WriteError(w, r, call, verbs.BadRequest("files is required"))
		return
	}
	if len(req.Files) > uploadMaxFiles {
		verbs.WriteError(w, r, call, verbs.BadRequest("upload contains more than %d files", uploadMaxFiles))
		return
	}
	if len(req.ExpectedVersions) > 0 && !req.Overwrite {
		verbs.WriteError(w, r, call, verbs.BadRequest("expectedVersions requires overwrite=true"))
		return
	}
	p, files, ctx, ok := s.fileWriteCall(w, r, call)
	if !ok {
		return
	}
	scope := scopeOf(ctx, call, p)
	dir := strings.Trim(strings.TrimSpace(req.Dir), "/")

	// Hoist sibling project lookup outside the per-file loop (avoid N+1 API calls).
	closure, siblings, err := loadWriteBoundary(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.AsError(err))
		return
	}

	// Every target is checked before anything is written, so a refused
	// upload changes nothing: its path, duplicates, its bound, whether it
	// exists.
	type planned struct {
		path     string
		data     []byte
		expected string
	}
	plan := make([]planned, 0, len(req.Files))
	seen := map[string]bool{}
	var targetExistsPaths []string
	var total int64
	for _, file := range req.Files {
		name := strings.TrimSpace(strings.ReplaceAll(file.Name, "\\", "/"))
		if name == "" {
			verbs.WriteError(w, r, call, verbs.BadRequest("every uploaded file needs a filename"))
			return
		}
		target, err := workspace.CleanProjectPath(path.Join(dir, name))
		if err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
			return
		}
		if verr := checkWriteBoundaryWith(closure, siblings, target); verr != nil {
			verbs.WriteError(w, r, call, verr)
			return
		}
		if seen[target] {
			verbs.WriteError(w, r, call, verbs.BadRequest("upload contains %q more than once", target))
			return
		}
		seen[target] = true
		data, err := file.bytes()
		if err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("read %q: %v", target, err))
			return
		}
		if len(data) > workspace.MaxBinaryWriteBytes {
			verbs.WriteError(w, r, call, tooLarge("file %q exceeds the %d-byte binary limit", target, workspace.MaxBinaryWriteBytes))
			return
		}
		if total += int64(len(data)); total > uploadMaxBytes {
			verbs.WriteError(w, r, call, tooLarge("upload exceeds the %d-byte request limit", uploadMaxBytes))
			return
		}
		if large := workspace.ValidateFileBytes(target, data); large != nil {
			verbs.WriteError(w, r, call, writeError(large, false))
			return
		}
		exists, err := files.FileExists(ctx, scope, target)
		if err != nil {
			verbs.WriteError(w, r, call, fileError(err))
			return
		}
		expected := strings.TrimSpace(req.ExpectedVersions[target])
		switch {
		case exists && !req.Overwrite:
			targetExistsPaths = append(targetExistsPaths, target)
			continue
		case exists && (expected == "" || expected == "*"):
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusPreconditionRequired, "PreconditionRequired", "expectedVersions is required for every replaced file"))
			return
		case !exists && expected != "":
			verbs.WriteError(w, r, call, writeError(&workspace.MutationError{Code: workspace.MutationErrorTargetNotFound, Path: target, ChangedFiles: []string{target}, Message: "file was removed since it was read"}, false))
			return
		}
		if data == nil {
			data = []byte{}
		}
		plan = append(plan, planned{path: target, data: data, expected: expected})
	}
	if len(targetExistsPaths) > 0 {
		verbs.WriteError(w, r, call, writeError(&workspace.MutationError{
			Code:         workspace.MutationErrorTargetExists,
			Path:         targetExistsPaths[0],
			ChangedFiles: targetExistsPaths,
			Message:      "file already exists; read its version before replacing it",
		}, false))
		return
	}
	for raw := range req.ExpectedVersions {
		clean, err := workspace.CleanProjectPath(raw)
		if err != nil || clean != raw {
			verbs.WriteError(w, r, call, verbs.BadRequest("expectedVersions keys must be canonical project file paths"))
			return
		}
		if !seen[clean] {
			verbs.WriteError(w, r, call, verbs.BadRequest("expectedVersions may include only uploaded file paths"))
			return
		}
	}

	changes := make([]workspace.ManagedFileChange, 0, len(plan))
	for _, upload := range plan {
		operation := workspace.ManagedFileCreate
		if upload.expected != "" {
			operation = workspace.ManagedFileReplace
		}
		changes = append(changes, workspace.ManagedFileChange{Path: upload.path, Operation: operation, Data: upload.data, ExpectedVersion: upload.expected})
	}
	mutations, err := files.ApplyManagedTransaction(ctx, scope, changes)
	if err != nil {
		verbs.WriteError(w, r, call, writeError(err, false))
		return
	}
	// The transaction marked what it changed uncommitted.
	results := make([]fileWriteView, 0, len(mutations))
	for _, result := range mutations {
		results = append(results, fileWriteView{Path: result.Path, Size: result.Size, Version: result.Version, Binary: result.Binary})
	}
	verbs.WriteResult(w, r, call, map[string]any{"files": results})
}

func checkSourceWorkspaceWritable(p *appsv1alpha1.Project) *verbs.Error {
	if p == nil {
		return nil
	}
	cond := apimeta.FindStatusCondition(p.Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
	if cond != nil && cond.Status == metav1.ConditionFalse {
		switch cond.Reason {
		case "PathOverlap", "InvalidPath", "InvalidIncludePath":
			msg := strings.TrimSpace(cond.Message)
			if msg == "" {
				msg = fmt.Sprintf("project source workspace is not ready (%s)", cond.Reason)
			}
			return verbs.Errorf(http.StatusConflict, cond.Reason, "%s", msg)
		}
	}
	return nil
}

func loadWriteBoundary(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (projectClosure, []siblingProject, error) {
	closure := projectClosureOf(p)
	repoRef := linkedRepository(p)
	if repoRef == "" || reader == nil {
		return closure, nil, nil
	}
	var repo *unstructured.Unstructured
	repo, _ = getObject(ctx, reader, bindings.RepositoryGVK, repoRef)
	list := &appsv1alpha1.ProjectList{}
	if err := reader.List(ctx, list); err != nil {
		return closure, nil, err
	}
	if verr := checkLivePathOverlapWithList(list.Items, repo, p); verr != nil {
		return closure, nil, verr
	}
	return closure, listSiblingProjectsFromList(list.Items, repo, p), nil
}

func checkWriteBoundaryWith(closure projectClosure, siblings []siblingProject, filePath string) *verbs.Error {
	if closure.Path == "." && len(siblings) == 0 {
		return nil
	}
	allowed, owner, reason := closure.allowsWrite(siblings, filePath)
	if allowed {
		return nil
	}
	if owner != "" {
		return verbs.Errorf(http.StatusConflict, "OwnedBySiblingProject", "%s", reason).
			WithConflict(&verbs.Conflict{
				Code:         "OwnedBySiblingProject",
				Path:         filePath,
				OwnerProject: owner,
				Message:      reason,
				ChangedFiles: []string{filePath},
			})
	}
	return verbs.Errorf(http.StatusConflict, "OutsideProjectClosure", "%s", reason).
		WithConflict(&verbs.Conflict{
			Code:         "OutsideProjectClosure",
			Path:         filePath,
			Message:      reason,
			ChangedFiles: []string{filePath},
		})
}

// checkWriteBoundary enforces monorepo closure write boundaries: writes are
// allowed to p.path/**, p.includePaths, and p.workflowFile. Writes targeting a
// sibling Project's owned path return HTTP 409 Conflict with code
// OwnedBySiblingProject so callers/agents target the sibling Project directly.
func checkWriteBoundary(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, filePath string) *verbs.Error {
	closure, siblings, err := loadWriteBoundary(ctx, reader, p)
	if err != nil {
		return verbs.AsError(err)
	}
	return checkWriteBoundaryWith(closure, siblings, filePath)
}

// fileCall is a read of the working copy: the Project, the store and a
// context carrying the ledger, or the verb answered.
func (s *Server) fileCall(w http.ResponseWriter, r *http.Request, call verbs.Call) (*appsv1alpha1.Project, *workspace.FileStore, context.Context, bool) {
	files, verr := s.requireFiles()
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return nil, nil, nil, false
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return nil, nil, nil, false
	}
	return p, files, withLedger(r.Context(), call.Workspace.Client), true
}

// fileWriteCall is fileCall for a write: a project on its way out or blocked
// by SourceWorkspace path/overlap errors takes none.
func (s *Server) fileWriteCall(w http.ResponseWriter, r *http.Request, call verbs.Call) (*appsv1alpha1.Project, *workspace.FileStore, context.Context, bool) {
	p, files, ctx, ok := s.fileCall(w, r, call)
	if !ok {
		return nil, nil, nil, false
	}
	if p.DeletionTimestamp != nil {
		verbs.WriteError(w, r, call, conflict("project is being deleted"))
		return nil, nil, nil, false
	}
	if verr := checkSourceWorkspaceWritable(p); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return nil, nil, nil, false
	}
	return p, files, ctx, true
}

// pathParam is the path query parameter, as a working-copy path.
func pathParam(r *http.Request) (string, *verbs.Error) {
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		return "", verbs.BadRequest("path query parameter is required")
	}
	clean, err := workspace.CleanProjectPath(raw)
	if err != nil {
		return "", verbs.BadRequest("%v", err)
	}
	return clean, nil
}

// etagValue is one entity tag without its weak prefix and quotes.
func etagValue(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "W/"))
	return strings.Trim(raw, `"`)
}

func etagMatches(header, version string) bool {
	for _, candidate := range strings.Split(header, ",") {
		if value := etagValue(candidate); value == "*" || value == version {
			return true
		}
	}
	return false
}

func tooLarge(format string, args ...any) *verbs.Error {
	return verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", format, args...)
}

// fileError is a read's failure, as the caller learns it.
func fileError(err error) error {
	var mutation *workspace.MutationError
	if errors.As(err, &mutation) && mutation.Code == workspace.MutationErrorConflict {
		return writeError(err, false)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return notFound("file not found")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return unavailable("%v", err)
	}
	return err
}

// writeError is a write's failure. A failed precondition (the file exists,
// is gone, or changed) is 412 for files-content, whose preconditions are
// headers, and 409 for files-upload.
func writeError(err error, conditional bool) error {
	var large *workspace.FileTooLargeError
	if errors.As(err, &large) {
		return tooLarge("%s", large.Error())
	}
	var mutation *workspace.MutationError
	if errors.As(err, &mutation) {
		detail := conflictOf(mutation)
		switch mutation.Code {
		case workspace.MutationErrorTargetExists, workspace.MutationErrorStale, workspace.MutationErrorTargetNotFound:
			if conditional {
				return verbs.Errorf(http.StatusPreconditionFailed, "PreconditionFailed", "%s", mutation.Message).WithConflict(detail)
			}
			return conflict("%s", mutation.Message).WithConflict(detail)
		case workspace.MutationErrorConflict:
			return conflict("%s", mutation.Message).WithConflict(detail)
		}
		return verbs.BadRequest("%s", mutation.Message)
	}
	return fileError(err)
}

// conflictOf is a refused write's detail: the
// workspace's code and the paths that changed under the caller.
func conflictOf(mutation *workspace.MutationError) *verbs.Conflict {
	return &verbs.Conflict{Code: string(mutation.Code), Path: mutation.Path, ChangedFiles: append([]string(nil), mutation.ChangedFiles...)}
}
