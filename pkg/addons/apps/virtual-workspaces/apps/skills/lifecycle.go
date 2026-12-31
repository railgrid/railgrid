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

package skills

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	// maxResources and maxResourceBytes are what a Skill holds.
	maxResources     = 64
	maxResourceBytes = 64 << 10
	maxPackageBytes  = 4 << 20
	maxRequestBytes  = 5 << 20
	// exportFormat is the format an export is in and an import takes.
	exportFormat = "railgrid.skill.v1"
)

// resourceName is the pattern a Skill's resource name has.
var resourceName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

type resourceInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Digest  string `json:"digest,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

// mutationRequest is a skill to create, import or update: its parts, or
// (an import) the files of an export.
type mutationRequest struct {
	PackageName    string          `json:"packageName"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Instructions   string          `json:"instructions"`
	Resources      []resourceInput `json:"resources,omitempty"`
	ExpectedDigest string          `json:"expectedDigest,omitempty"`
	Format         string          `json:"format,omitempty"`
	Files          []resourceInput `json:"files,omitempty"`
}

type activationRequest struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type detailView struct {
	skillView
	Instructions string         `json:"instructions"`
	Resources    []resourceView `json:"resources,omitempty"`
}

type packageView struct {
	PackageName  string          `json:"packageName"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Instructions string          `json:"instructions"`
	Resources    []resourceInput `json:"resources"`
}

type exportView struct {
	Format      string         `json:"format"`
	PackageName string         `json:"packageName"`
	Digest      string         `json:"digest"`
	Files       []resourceView `json:"files"`
	Filename    string         `json:"filename"`
	Content     string         `json:"content"`
	Package     packageView    `json:"package"`
}

// requireFiles is the working copies, or the verb's 501.
func (s *Server) requireFiles() *verbs.Error {
	if s.opts.Files == nil {
		return verbs.Errorf(http.StatusNotImplemented, "NotImplemented", "project skill workspace is not configured")
	}
	return nil
}

// allowed checks the caller may verb the Skill name, which the add-on is
// about to do for them.
func (s *Server) allowed(ctx context.Context, call verbs.Call, verb, name string) error {
	if s.opts.Reviewer == nil {
		return verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "the add-on cannot check access to skills")
	}
	ok, err := s.opts.Reviewer.Allowed(ctx, call.Cluster, call.Caller, authorizationv1.ResourceAttributes{
		Group: aiv1alpha1.SchemeGroupVersion.Group, Version: aiv1alpha1.SchemeGroupVersion.Version,
		Resource: skillsResource, Name: name, Verb: verb,
	})
	if err != nil {
		klog.FromContext(ctx).Error(err, "Skill access review failed", "skill", name, "verb", verb)
		return verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "could not check access to skill %q", name)
	}
	if !ok {
		return forbidden(verb + " on skill " + name + " is not permitted")
	}
	return nil
}

// decode reads a mutation request, an import's files folded into it.
func decode(w http.ResponseWriter, r *http.Request) (mutationRequest, *verbs.Error) {
	var req mutationRequest
	if verr := verbs.DecodeInput(w, r, maxRequestBytes, &req); verr != nil {
		return req, verr
	}
	if err := normalizeImport(&req); err != nil {
		return req, verbs.BadRequest("%s", err.Error())
	}
	return req, nil
}

func (s *Server) create(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	s.createOrImport(w, r, call)
}

func (s *Server) importSkill(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	s.createOrImport(w, r, call)
}

// createOrImport is POST projects/{project}/skills-create and skills-import:
// a new Skill, on for the project.
func (s *Server) createOrImport(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	req, verr := decode(w, r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	name, document, resources, err := validateMutation(req)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := s.allowed(ctx, call, "create", name); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	obj, err := skillObject(name, document, resources)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := call.Workspace.Client.Create(ctx, obj); err != nil {
		if apierrors.IsAlreadyExists(err) {
			verbs.WriteError(w, r, call, conflict("skill "+name+" already exists"))
			return
		}
		verbs.WriteError(w, r, call, err)
		return
	}
	parsed, err := aiskills.ParseSkill(document, aiskills.DefaultLimits())
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	activation := aiskills.Activation{Enabled: true, Version: aiskills.ContentVersion(parsed.Content)}
	metaPath := projectMetadataPath(p)
	if err := setActivationAt(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), metaPath, aiskills.ScopeWorkspace, name, &activation); err != nil {
		// A Skill the project cannot use is not left behind.
		if derr := call.Workspace.Client.Delete(ctx, obj); derr != nil && !apierrors.IsNotFound(derr) {
			klog.FromContext(ctx).Error(derr, "Removing a skill whose activation failed", "skill", name)
		}
		verbs.WriteError(w, r, call, mutationErrorAt(err, metaPath))
		return
	}
	s.writeDetail(w, r, call, p, name)
}

// detail is GET projects/{project}/skill/{name}: one workspace skill, with its
// instructions and its resources.
func (s *Server) detail(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	name, err := validateName(call.Tail)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	s.writeDetail(w, r, call, p, name)
}

func (s *Server) writeDetail(w http.ResponseWriter, r *http.Request, call verbs.Call, p *appsv1alpha1.Project, name string) {
	snapshot, entry, err := s.workspaceEntry(r.Context(), call, p, name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	detail, err := detailWithContents(r.Context(), snapshot, entry)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, detail)
}

// update is PUT projects/{project}/skill/{name}: the Skill's new content, if
// it is still the one the caller read (expectedDigest).
func (s *Server) update(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	req, verr := decode(w, r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	name, document, resources, err := validateMutation(req)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	if routed, err := validateName(call.Tail); err != nil || routed != name {
		verbs.WriteError(w, r, call, verbs.BadRequest("packageName must match the project skill path"))
		return
	}
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	_, entry, err := s.workspaceEntry(ctx, call, p, name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if strings.TrimSpace(req.ExpectedDigest) == "" || req.ExpectedDigest != entry.Digest {
		verbs.WriteError(w, r, call, conflict("skill package digest is stale; reload before updating"))
		return
	}
	if err := s.allowed(ctx, call, "update", name); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("Skill"))
	if err := call.Workspace.Client.Get(ctx, client.ObjectKey{Name: name}, current); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	desired, err := skillObject(name, document, resources)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	current.Object["spec"] = desired.Object["spec"]
	if err := call.Workspace.Client.Update(ctx, current); err != nil {
		if apierrors.IsConflict(err) {
			verbs.WriteError(w, r, call, conflict("skill "+name+" changed; reload and retry"))
			return
		}
		verbs.WriteError(w, r, call, err)
		return
	}
	// The project keeps the skill as it had it, pinned to the content just
	// written: the caller approved it.
	parsed, err := aiskills.ParseSkill(document, aiskills.DefaultLimits())
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	activation := aiskills.Activation{Enabled: entry.Enabled, Version: aiskills.ContentVersion(parsed.Content)}
	metaPath := projectMetadataPath(p)
	if err := setActivationAt(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), metaPath, aiskills.ScopeWorkspace, name, &activation); err != nil {
		verbs.WriteError(w, r, call, mutationErrorAt(err, metaPath))
		return
	}
	s.writeDetail(w, r, call, p, name)
}

// remove is DELETE projects/{project}/skill/{name}?expectedDigest=: the Skill,
// if it is still the one the caller read, and the project's activation of
// it.
func (s *Server) remove(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	name, err := validateName(call.Tail)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	expected := strings.TrimSpace(r.URL.Query().Get("expectedDigest"))
	if expected == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("expectedDigest is required"))
		return
	}
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	_, entry, err := s.workspaceEntry(ctx, call, p, name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if !entry.Editable {
		verbs.WriteError(w, r, call, forbidden("bundled skills are read-only"))
		return
	}
	if expected != entry.Digest {
		verbs.WriteError(w, r, call, conflict("skill package digest is stale; reload before deleting"))
		return
	}
	if err := s.allowed(ctx, call, "delete", name); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("Skill"))
	obj.SetName(name)
	if err := call.Workspace.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		verbs.WriteError(w, r, call, err)
		return
	}
	metaPath := projectMetadataPath(p)
	if err := setActivationAt(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), metaPath, aiskills.ScopeWorkspace, name, nil); err != nil {
		verbs.WriteError(w, r, call, mutationErrorAt(err, metaPath))
		return
	}
	verbs.WriteResult(w, r, call, struct{}{})
}

// activate is POST projects/{project}/skills-activation: turn one skill, a
// bundled or a workspace one named by its exact qualified ID, on or off for
// the project, pinned to its content now.
func (s *Server) activate(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	var req activationRequest
	if verr := verbs.DecodeInput(w, r, 16<<10, &req); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" || len(id) > 512 {
		verbs.WriteError(w, r, call, verbs.BadRequest("id is required and must be bounded"))
		return
	}
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	snapshot, err := s.catalog(ctx, call, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	entry, err := snapshot.Get(id)
	if err != nil || entry.QualifiedName != id || (entry.Scope != aiskills.ScopeSystem && entry.Scope != aiskills.ScopeWorkspace) {
		verbs.WriteError(w, r, call, forbidden("skill activation requires an exact system or workspace qualified ID"))
		return
	}
	activation := aiskills.Activation{Enabled: req.Enabled, Version: entry.Version, Digest: entry.Digest}
	metaPath := projectMetadataPath(p)
	if err := setActivationAt(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), metaPath, entry.Scope, entry.PackagePath, &activation); err != nil {
		verbs.WriteError(w, r, call, mutationErrorAt(err, metaPath))
		return
	}
	updated, err := s.catalog(ctx, call, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	entry, err = updated.Get(id)
	if err != nil || entry.QualifiedName != id {
		verbs.WriteError(w, r, call, notFound("assistant skill qualified ID not found after activation"))
		return
	}
	if entry.Scope == aiskills.ScopeSystem {
		verbs.WriteResult(w, r, call, detailWithoutContents(entry))
		return
	}
	detail, err := detailWithContents(ctx, updated, entry)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, detail)
}

// export is GET projects/{project}/skill-export/{name}: a workspace skill as
// the files an import takes.
func (s *Server) export(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	if verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	name, err := validateName(call.Tail)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	snapshot, entry, err := s.workspaceEntry(ctx, call, p, name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	document, err := renderDocument(entry.Name, entry.Description, entry.Content)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	files := []resourceView{{Path: "SKILL.md", Size: int64(len(document)), Content: string(document)}}
	pkg := packageView{PackageName: entry.PackagePath, Name: entry.Name, Description: entry.Description, Instructions: entry.Content, Resources: []resourceInput{}}
	for _, resource := range entry.Resources {
		read, err := snapshot.ReadResource(ctx, entry.QualifiedName, resource.Path, aiskills.ResourceReadOptions{})
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		files = append(files, resourceView{Path: resource.Path, Size: read.Size, Digest: resource.Digest, Content: string(read.Content)})
		pkg.Resources = append(pkg.Resources, resourceInput{Path: resource.Path, Content: string(read.Content)})
	}
	content, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, exportView{
		Format: exportFormat, PackageName: entry.PackagePath, Digest: entry.Digest, Files: files,
		Filename: strings.ReplaceAll(entry.PackagePath, "/", "-") + ".json", Content: string(content), Package: pkg,
	})
}

// workspaceEntry is the workspace skill name in p's catalog.
func (s *Server) workspaceEntry(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, name string) (aiskills.Snapshot, aiskills.Entry, error) {
	snapshot, err := s.catalog(ctx, call, p)
	if err != nil {
		return aiskills.Snapshot{}, aiskills.Entry{}, err
	}
	for _, entry := range snapshot.Entries {
		if entry.Scope == aiskills.ScopeWorkspace && entry.PackagePath == name {
			return snapshot, entry, nil
		}
	}
	return aiskills.Snapshot{}, aiskills.Entry{}, notFound("project skill package not found")
}

func detailWithContents(ctx context.Context, snapshot aiskills.Snapshot, entry aiskills.Entry) (detailView, error) {
	detail := detailView{skillView: viewOf(entry), Instructions: entry.Content}
	for _, resource := range entry.Resources {
		read, err := snapshot.ReadResource(ctx, entry.QualifiedName, resource.Path, aiskills.ResourceReadOptions{})
		if err != nil {
			return detailView{}, err
		}
		detail.Resources = append(detail.Resources, resourceView{Path: resource.Path, Size: read.Size, Digest: resource.Digest, Content: string(read.Content)})
	}
	return detail, nil
}

func detailWithoutContents(entry aiskills.Entry) detailView {
	view := viewOf(entry)
	return detailView{skillView: view, Instructions: entry.Content, Resources: view.Resources}
}

// validateName is a Skill's name, which is its package path.
func validateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return "", errors.New("packageName must be a skill name: " + strings.Join(errs, "; "))
	}
	if _, err := aiskills.ValidatePackagePath(name); err != nil {
		return "", errors.New("packageName must be a skill name: " + err.Error())
	}
	return name, nil
}

// validateMutation is a request's Skill: its name, its document, and its
// resources, sorted.
func validateMutation(req mutationRequest) (string, []byte, []resourceInput, error) {
	name, err := validateName(req.PackageName)
	if err != nil {
		return "", nil, nil, err
	}
	if len(req.Resources) > maxResources {
		return "", nil, nil, errors.New("too many supporting resources")
	}
	if len(req.Instructions) > aiskills.DefaultMaxSkillBytes {
		return "", nil, nil, errors.New("instructions are too large")
	}
	if !utf8.ValidString(req.Instructions) || strings.ContainsRune(req.Instructions, '\x00') {
		return "", nil, nil, errors.New("instructions must be valid UTF-8 text without NUL bytes")
	}
	document, err := renderDocument(req.Name, req.Description, req.Instructions)
	if err != nil {
		return "", nil, nil, errors.New("skill frontmatter is invalid")
	}
	if _, err := aiskills.ParseSkill(document, aiskills.DefaultLimits()); err != nil {
		return "", nil, nil, errors.New("skill frontmatter or instructions are invalid: " + err.Error())
	}
	total := len(document)
	seen := make(map[string]struct{}, len(req.Resources))
	resources := make([]resourceInput, 0, len(req.Resources))
	for _, resource := range req.Resources {
		path, err := aiskills.ValidateResourcePath(resource.Path)
		if err != nil || path == "SKILL.md" || !resourceName.MatchString(path) || len(path) > 1024 {
			return "", nil, nil, errors.New("supporting resource path is invalid")
		}
		if _, dup := seen[path]; dup {
			return "", nil, nil, errors.New("supporting resource paths must be unique")
		}
		seen[path] = struct{}{}
		if len(resource.Content) > maxResourceBytes || !utf8.ValidString(resource.Content) || strings.ContainsRune(resource.Content, '\x00') {
			return "", nil, nil, errors.New("supporting resource content is too large or invalid")
		}
		if total += len(resource.Content); total > maxPackageBytes {
			return "", nil, nil, errors.New("skill package exceeds the aggregate size bound")
		}
		resources = append(resources, resourceInput{Path: path, Content: resource.Content})
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].Path < resources[j].Path })
	return name, document, resources, nil
}

// normalizeImport folds an import's files into the request: SKILL.md is the
// name, description and instructions, the rest the resources.
func normalizeImport(req *mutationRequest) error {
	if len(req.Files) == 0 {
		return nil
	}
	if req.Format != "" && req.Format != exportFormat {
		return errors.New("unsupported skill export format")
	}
	var document string
	resources := make([]resourceInput, 0, len(req.Files))
	for _, file := range req.Files {
		if file.Path == "SKILL.md" {
			if document != "" {
				return errors.New("skill import contains duplicate SKILL.md files")
			}
			document = file.Content
			continue
		}
		resources = append(resources, file)
	}
	if document == "" {
		return errors.New("skill import requires SKILL.md")
	}
	parsed, err := aiskills.ParseSkill([]byte(document), aiskills.DefaultLimits())
	if err != nil {
		return errors.New("skill import SKILL.md is invalid: " + err.Error())
	}
	req.Name, req.Description, req.Instructions, req.Resources = parsed.Name, parsed.Description, parsed.Content, resources
	return nil
}

// renderDocument is a SKILL.md of name, description and instructions.
func renderDocument(name, description, instructions string) ([]byte, error) {
	frontmatter, err := yaml.Marshal(struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}{Name: name, Description: description})
	if err != nil {
		return nil, err
	}
	document := append([]byte("---\n"), frontmatter...)
	document = append(document, []byte("---\n")...)
	return append(document, []byte(instructions)...), nil
}

// skillObject is the Skill name with document and resources.
func skillObject(name string, document []byte, resources []resourceInput) (*unstructured.Unstructured, error) {
	skill := &aiv1alpha1.Skill{Spec: aiv1alpha1.SkillSpec{Document: string(document)}}
	for _, resource := range resources {
		skill.Spec.Resources = append(skill.Spec.Resources, aiv1alpha1.SkillResource{Name: resource.Path, Content: resource.Content})
	}
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(skill)
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{Object: content}
	obj.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("Skill"))
	obj.SetName(name)
	return obj, nil
}

// mutationError is a failed write to a project's activations at MetadataPath.
func mutationError(err error) error {
	return mutationErrorAt(err, MetadataPath)
}

// mutationErrorAt is a failed write to a project's activations at metadataPath.
func mutationErrorAt(err error, metadataPath string) error {
	var mutation *workspace.MutationError
	if errors.As(err, &mutation) {
		switch mutation.Code {
		case workspace.MutationErrorStale, workspace.MutationErrorConflict, workspace.MutationErrorTargetExists:
			return conflict("project skill activations changed; reload and retry")
		case workspace.MutationErrorTargetNotFound:
			return notFound("project skill activations not found")
		case workspace.MutationErrorInvalid, workspace.MutationErrorVersionRequired:
			return verbs.BadRequest("project skill activation change is invalid")
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return notFound("project skill activations not found")
	}
	if errors.Is(err, errMetadataInvalid) {
		return conflict("project skill activations cannot be read; fix " + metadataPath + " in the working copy")
	}
	return err
}
