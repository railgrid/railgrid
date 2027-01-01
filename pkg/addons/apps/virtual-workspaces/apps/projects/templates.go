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

// The development templates: the infrastructure Templates a project's
// sandbox can run, read from the workspace's catalog as the add-on, and the
// development binding a selected one becomes.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	templateKind = "Template"
	// platformOwnedLabel marks a Template reserved for the platform (the
	// coding sandbox, say): never offered, never selectable for a project.
	platformOwnedLabel = "railgrid.ai/platform-owned"

	// noPreviewTemplatesMessage is the answer when no Template can give a
	// new app its browser preview.
	noPreviewTemplatesMessage = "No development templates are available for app creation. A template needs spec.exposure: public and a development component port to provide a browser preview by default."
)

// template is what the verbs read off a Template: templateinfo's, and what
// creation needs besides.
type template struct {
	templateinfo.Info
	// Exposure is the Template's reachability ("public").
	Exposure string
	// PlatformOwned is a Template reserved for the platform.
	PlatformOwned bool
	// ScaffoldRepo and ScaffoldRef pin the starter code a new project's
	// working copy is seeded with; empty when the Template ships none.
	ScaffoldRepo string
	ScaffoldRef  string
	// Auth is whether the Template supports Railgrid sign-in.
	Auth authSupport
}

// readTemplate reads the Template name from the workspace's catalog.
func readTemplate(ctx context.Context, reader client.Reader, name string) (template, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return template{}, verbs.BadRequest("template name is required")
	}
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(templateinfo.InstanceAPIVersion)
	obj.SetKind(templateKind)
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, obj); err != nil {
		return template{}, err
	}
	return templateFrom(obj)
}

// templateFrom reads a template off a Template object.
func templateFrom(obj *unstructured.Unstructured) (template, error) {
	info, err := templateinfo.FromUnstructured(obj)
	if err != nil {
		return template{}, err
	}
	t := template{Info: info, PlatformOwned: obj.GetLabels()[platformOwnedLabel] == "true", Auth: authSupportOf(obj)}
	t.Exposure, _, _ = unstructured.NestedString(obj.Object, "spec", "exposure")
	repo, _, _ := unstructured.NestedString(obj.Object, "spec", "development", "scaffold", "repository")
	ref, _, _ := unstructured.NestedString(obj.Object, "spec", "development", "scaffold", "ref")
	t.ScaffoldRepo, t.ScaffoldRef = strings.TrimSpace(repo), strings.TrimSpace(ref)
	return t, nil
}

// WorkspacePaths is each development component's working-copy directory.
func (t template) WorkspacePaths() map[string]string {
	if len(t.Components) == 0 {
		return nil
	}
	out := make(map[string]string, len(t.Components))
	for name, component := range t.Components {
		out[name] = component.WorkspacePath
	}
	return out
}

// supportsBrowserPreview is a Template whose URL is published and whose
// sandbox serves traffic: what a new app needs to show itself. The project's
// preview policy still decides who reaches it.
func (t template) supportsBrowserPreview() bool {
	if t.Exposure != "public" {
		return false
	}
	for _, component := range t.Components {
		if component.Port != "" {
			return true
		}
	}
	return false
}

func validateDevelopmentTemplate(t template) error {
	if strings.TrimSpace(t.Name) == "" {
		return fmt.Errorf("template name is required")
	}
	if len(t.Components) == 0 {
		return fmt.Errorf("template %q declares no development components; it cannot back a development environment", t.Name)
	}
	return nil
}

func validatePreviewTemplate(t template) error {
	if !t.supportsBrowserPreview() {
		return verbs.BadRequest("Development template %q does not provide a browser preview by default. App creation requires spec.exposure: public and a development component port.", t.Name)
	}
	return nil
}

func validateTemplateSelection(t template) error {
	if t.PlatformOwned {
		return fmt.Errorf("template %q is platform-owned and cannot be selected for a project", t.Name)
	}
	return nil
}

// resolveCreateTemplate is the Template a new project is created with,
// refused with the reason a person can act on.
func resolveCreateTemplate(ctx context.Context, reader client.Reader, name string) (template, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return template{}, verbs.BadRequest("Development template name is required.")
	}
	t, err := readTemplate(ctx, reader, name)
	if apierrors.IsNotFound(err) {
		return template{}, verbs.BadRequest("development template %q was not found; retry or choose another template", name)
	}
	if err != nil {
		return template{}, err
	}
	if err := validateTemplateSelection(t); err != nil {
		return template{}, verbs.BadRequest("%v", err)
	}
	if err := validateDevelopmentTemplate(t); err != nil {
		return template{}, verbs.BadRequest("development template %q cannot back a development environment: %v", name, err)
	}
	return t, nil
}

// instanceNameMaxBase bounds the project's part of an Instance's name: a
// Template derives its children's names from it with suffixes, and those are
// DNS labels.
const instanceNameMaxBase = 30

// developmentInstanceName is the project's development Instance:
// "<project>-dev", the project's part shortened with a hash when long.
func developmentInstanceName(p *appsv1alpha1.Project) string {
	if p == nil || strings.TrimSpace(p.Name) == "" {
		return ""
	}
	base := strings.TrimSpace(p.Name)
	if len(base) > instanceNameMaxBase {
		sum := sha256.Sum256([]byte(base))
		base = strings.TrimRight(base[:instanceNameMaxBase-9], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return base + "-dev"
}

// developmentBinding is the binding of the project's development sandbox to
// an Instance of t.
func developmentBinding(p *appsv1alpha1.Project, t template) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	name := developmentInstanceName(p)
	if name == "" {
		return appsv1alpha1.ProjectProviderBindingSpec{}, fmt.Errorf("project has no name")
	}
	values := map[string]any{"name": name, "railgridMode": "development"}
	if len(t.PreviewAccessModes) > 0 {
		values[bindings.AccessField] = bindings.PreviewAccess(p)
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return appsv1alpha1.ProjectProviderBindingSpec{}, err
	}
	return appsv1alpha1.ProjectProviderBindingSpec{
		Name:     bindings.DevelopmentBinding,
		Provider: bindings.DevelopmentProvider,
		Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
		ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
			Name:       name,
			APIVersion: templateinfo.InstanceAPIVersion,
			Kind:       templateinfo.InstanceKind,
			Resource:   templateinfo.InstanceResource,
		},
		Values: runtime.RawExtension{Raw: raw},
	}, nil
}

// applyDevelopmentTemplate makes t the project's Template and its sandbox's:
// the development environment's own binding is replaced, any reference the
// environment holds is kept.
func applyDevelopmentTemplate(p *appsv1alpha1.Project, t template) error {
	if p == nil {
		return fmt.Errorf("project is required")
	}
	if err := validateDevelopmentTemplate(t); err != nil {
		return err
	}
	binding, err := developmentBinding(p, t)
	if err != nil {
		return err
	}
	p.Spec.Template = &appsv1alpha1.ProjectTemplateSpec{Name: t.Name}
	replaced := false
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != bindings.DevelopmentEnvironment {
			continue
		}
		kept := env.Bindings[:0]
		for _, existing := range env.Bindings {
			if strings.TrimSpace(existing.Name) == bindings.DevelopmentBinding && existing.Kind != appsv1alpha1.ProjectBindingKindProviderReference {
				// The Secrets the sandbox was handed (the development
				// add-on's kubeconfig) stay with it while the new Template
				// takes secret files too.
				if binding, err = keepSecretFiles(existing, binding, t); err != nil {
					return err
				}
				continue
			}
			kept = append(kept, existing)
		}
		env.Bindings = append(kept, binding)
		replaced = true
	}
	if !replaced {
		p.Spec.Environments = append(p.Spec.Environments, appsv1alpha1.ProjectEnvironmentSpec{
			Name:      bindings.DevelopmentEnvironment,
			Mode:      appsv1alpha1.ProjectEnvironmentModeLive,
			Promotion: appsv1alpha1.ProjectPromotionManual,
			Bindings:  []appsv1alpha1.ProjectProviderBindingSpec{binding},
		})
	}
	return nil
}

// keepSecretFiles carries the secret files of the development binding old
// into next, when t declares secret files.
func keepSecretFiles(old, next appsv1alpha1.ProjectProviderBindingSpec, t template) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	properties, _ := t.ProductionSchema["properties"].(map[string]any)
	if _, ok := properties[bindings.SecretFilesField]; !ok {
		return next, nil
	}
	oldValues, err := bindings.Values(old)
	if err != nil {
		return next, nil
	}
	files, _ := oldValues[bindings.SecretFilesField].(map[string]any)
	if len(files) == 0 {
		return next, nil
	}
	values, err := bindings.Values(next)
	if err != nil {
		return next, err
	}
	values[bindings.SecretFilesField] = files
	raw, err := json.Marshal(values)
	if err != nil {
		return next, err
	}
	next.Values.Raw = raw
	return next, nil
}

// developmentTemplateView is one entry of development-template-list.
type developmentTemplateView struct {
	Name                  string                    `json:"name"`
	DisplayName           string                    `json:"displayName,omitempty"`
	Description           string                    `json:"description,omitempty"`
	Category              string                    `json:"category,omitempty"`
	Components            map[string]string         `json:"components"`
	PreviewAccessModes    []string                  `json:"previewAccessModes,omitempty"`
	InstanceKind          string                    `json:"instanceKind"`
	ResourceKinds         []developmentResourceKind `json:"resourceKinds,omitempty"`
	BrowserPreview        bool                      `json:"browserPreview"`
	HasScaffold           bool                      `json:"hasScaffold,omitempty"`
	RailgridAuthSupported bool                      `json:"railgridAuthSupported"`
	RailgridAuthReason    string                    `json:"railgridAuthReason"`
	// Provides is what the Template declares it provides: where a project of
	// it keeps its data, what runs and what a person opens, the same facts
	// the planning model is given. Absent when the Template declares none.
	Provides *templateinfo.Provides `json:"provides,omitempty"`
}

// developmentResourceKind is a kind of runtime object a development
// Instance of the Template creates; Conditional ones depend on its inputs.
type developmentResourceKind struct {
	Kind        string `json:"kind"`
	Conditional bool   `json:"conditional,omitempty"`
}

// developmentResourceKinds reads, off a kro-backed Template's resource
// graph, the kinds its development Instance creates.
func developmentResourceKinds(obj *unstructured.Unstructured, t template) []developmentResourceKind {
	backend, _, _ := unstructured.NestedString(obj.Object, "spec", "backend")
	if backend != "kro" {
		return nil
	}
	nodes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "backendConfig", "resources")
	kinds := make(map[string]bool)
	if len(t.Components) > 0 {
		for _, kind := range []string{"ConfigMap", "Job", "PersistentVolumeClaim", "Role", "RoleBinding", "Secret", "Service", "ServiceAccount"} {
			kinds[kind] = false
		}
	}
	for _, raw := range nodes {
		node, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _, _ := unstructured.NestedString(node, "template", "kind")
		if kind == "" {
			continue
		}
		id, _, _ := unstructured.NestedString(node, "id")
		_, component := t.Components[id]
		_, componentDeployment := t.Components[strings.TrimSuffix(id, "Deployment")]
		if kind == "Deployment" && (component || componentDeployment) {
			kinds[kind] = false
			continue
		}
		when, _, err := unstructured.NestedStringSlice(node, "includeWhen")
		_, forEach := node["forEach"]
		conditional := forEach || err != nil
		excluded := false
		for _, condition := range when {
			switch strings.TrimSpace(condition) {
			case `${schema.spec.railgridMode != "development"}`, `${false}`:
				excluded = true
			case `${schema.spec.railgridMode == "development"}`, `${true}`:
			default:
				conditional = true
			}
		}
		if existing, found := kinds[kind]; !excluded && (!found || existing) {
			kinds[kind] = conditional
		}
	}
	out := make([]developmentResourceKind, 0, len(kinds))
	for kind, conditional := range kinds {
		out = append(out, developmentResourceKind{Kind: kind, Conditional: conditional})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Conditional != out[j].Conditional {
			return !out[i].Conditional
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// listTemplates is every Template of the workspace's catalog a project may
// run, sorted by name.
func listTemplates(ctx context.Context, reader client.Reader) ([]developmentTemplateView, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(templateinfo.InstanceAPIVersion)
	list.SetKind(templateKind + "List")
	if err := reader.List(ctx, list); err != nil {
		if apimeta.IsNoMatchError(err) || apierrors.IsForbidden(err) {
			return []developmentTemplateView{}, nil
		}
		return nil, err
	}
	out := make([]developmentTemplateView, 0, len(list.Items))
	for i := range list.Items {
		obj := &list.Items[i]
		t, err := templateFrom(obj)
		if err != nil || t.PlatformOwned || len(t.Components) == 0 {
			continue
		}
		view := developmentTemplateView{
			Name:                  t.Name,
			Components:            t.WorkspacePaths(),
			HasScaffold:           t.ScaffoldRepo != "",
			BrowserPreview:        t.supportsBrowserPreview(),
			PreviewAccessModes:    append([]string(nil), t.PreviewAccessModes...),
			InstanceKind:          templateinfo.InstanceKind,
			ResourceKinds:         developmentResourceKinds(obj, t),
			RailgridAuthSupported: t.Auth.Supported,
			RailgridAuthReason:    t.Auth.Reason,
			Provides:              t.Provides,
		}
		view.DisplayName, _, _ = unstructured.NestedString(obj.Object, "spec", "displayName")
		view.Description, _, _ = unstructured.NestedString(obj.Object, "spec", "description")
		view.Category, _, _ = unstructured.NestedString(obj.Object, "spec", "category")
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// creationTemplates are the Templates a new app may be created with: the
// ones that give it a browser preview.
func creationTemplates(ctx context.Context, reader client.Reader) ([]developmentTemplateView, error) {
	templates, err := listTemplates(ctx, reader)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(templates, func(t developmentTemplateView) bool { return !t.BrowserPreview }), nil
}

// developmentTemplates is GET studios/{studio}/development-template-list.
func (s *Server) developmentTemplates(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	templates, err := listTemplates(r.Context(), call.Workspace.Client)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, map[string]any{"templates": templates})
}

type templateSelectRequest struct {
	Template string `json:"template,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
}

type templateSelectResponse struct {
	Template   string            `json:"template"`
	Components map[string]string `json:"components"`
	Project    json.RawMessage   `json:"project,omitempty"`
	Source     string            `json:"source,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

const (
	autoTemplateMaxPaths        = 120
	autoTemplateMaxSnippetBytes = 1536
	autoTemplateMaxTotalBytes   = 4096
)

var autoTemplateManifestPaths = []string{
	"AGENTS.md",
	"package.json",
	"portal/package.json",
	"web/package.json",
	"api/package.json",
	"api/go.mod",
	"frontend/package.json",
	"backend/package.json",
	"backend/go.mod",
	"go.mod",
	"pyproject.toml",
	"requirements.txt",
	"Dockerfile",
	"Makefile",
	".github/workflows/build.yaml",
}

func pickFallbackTemplate(templates []developmentTemplateView) string {
	if len(templates) == 0 {
		return ""
	}
	for _, t := range templates {
		if t.Name == "simple-webapp" {
			return t.Name
		}
	}
	for _, t := range templates {
		if !strings.HasPrefix(t.Name, "addon") && t.BrowserPreview && t.HasScaffold {
			return t.Name
		}
	}
	for _, t := range templates {
		if !strings.HasPrefix(t.Name, "addon") && t.BrowserPreview {
			return t.Name
		}
	}
	for _, t := range templates {
		if t.BrowserPreview {
			return t.Name
		}
	}
	return templates[0].Name
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func (s *Server) collectProjectTemplateEvidence(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) templateAssessmentEvidence {
	var evidence templateAssessmentEvidence
	if s.opts.Files == nil {
		return evidence
	}
	ledCtx := withLedger(ctx, call.Workspace.Client)
	scope := scopeOf(ctx, call, p)
	closure := projectClosureOf(p)
	listOpts := workspace.ListOptions{Limit: workspace.MaxListLimit}
	if closure.Path != "." {
		listOpts.Filter = closure.InClosure
	}
	listed, err := s.opts.Files.ListFiles(ledCtx, scope, listOpts)
	if err != nil {
		klog.FromContext(ctx).V(2).Info("Could not list project files for template assessment", "project", p.Name, "err", err.Error())
		return evidence
	}
	present := make(map[string]string, len(listed.Files))
	paths := make([]string, 0, len(listed.Files))
	for _, f := range listed.Files {
		clean := path.Clean(strings.TrimPrefix(f.Path, "/"))
		if clean == "" || clean == "." {
			continue
		}
		if _, seen := present[clean]; !seen {
			present[clean] = f.Path
			paths = append(paths, clean)
		}
	}
	sort.Strings(paths)
	if listed.Truncated || len(paths) > autoTemplateMaxPaths {
		evidence.Truncated = true
	}
	if len(paths) > autoTemplateMaxPaths {
		paths = paths[:autoTemplateMaxPaths]
	}
	evidence.Paths = paths

	total := 0
	for _, candidate := range autoTemplateManifestPaths {
		if total >= autoTemplateMaxTotalBytes {
			break
		}
		var actualPath string
		var ok bool
		snippetPath := candidate
		if closure.Path != "." {
			subCandidate := path.Join(closure.Path, candidate)
			if ap, found := present[subCandidate]; found {
				actualPath, ok, snippetPath = ap, true, subCandidate
			}
		}
		if !ok {
			actualPath, ok = present[candidate]
		}
		if !ok {
			continue
		}
		remaining := autoTemplateMaxTotalBytes - total
		limit := min(autoTemplateMaxSnippetBytes, remaining)
		read, err := s.opts.Files.ReadFile(ledCtx, scope, workspace.ReadOptions{Path: actualPath, MaxBytes: limit})
		if err != nil || read.Binary || strings.TrimSpace(read.Content) == "" {
			continue
		}
		snippet := truncateUTF8(read.Content, limit)
		evidence.Snippets = append(evidence.Snippets, templateAssessmentSnippet{
			Path:    snippetPath,
			Content: snippet,
		})
		total += len(snippet)
	}
	return evidence
}

func (s *Server) autoSelectTemplate(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (*appsv1alpha1.Project, template, string, string, error) {
	if p.DeletionTimestamp != nil {
		return nil, template{}, "", "", conflict("project is being deleted")
	}
	templates, err := listTemplates(ctx, call.Workspace.Client)
	if err != nil {
		return nil, template{}, "", "", err
	}
	if len(templates) == 0 {
		return nil, template{}, "", "", verbs.BadRequest("no development templates are available in this workspace")
	}
	chosenName := pickFallbackTemplate(templates)
	source := "fallback"
	reason := fmt.Sprintf("Defaulted to %s.", chosenName)

	evidence := s.collectProjectTemplateEvidence(ctx, call, p)
	if len(evidence.Paths) > 0 {
		inferred, inferErr := s.inferTemplateFromFiles(ctx, call, p, evidence, templates)
		if inferErr == nil && inferred.TemplateName != "" {
			chosenName = inferred.TemplateName
			source = "inferred"
			if inferred.Reason != "" {
				reason = inferred.Reason
			} else {
				reason = fmt.Sprintf("Matched repository files to %s.", chosenName)
			}
		} else if inferErr != nil {
			klog.FromContext(ctx).V(2).Info("Auto template assessment fell back", "project", p.Name, "fallback", chosenName, "err", inferErr.Error())
		}
		if fresh, freshErr := call.Project(ctx); freshErr == nil && fresh != nil {
			p = fresh
		}
	}

	updated, t, err := s.selectTemplate(ctx, call, p, chosenName)
	if err != nil {
		return nil, template{}, "", "", err
	}
	return updated, t, source, reason, nil
}

// setTemplate is POST projects/{project}/set-template: the project's
// development sandbox runs the named Template from now on. Only the Project
// is written: the reconciler replaces the development Instance it owns with
// one of the new Template, and seeds the scaffold into a working copy that
// has none (status.seed).
func (s *Server) setTemplate(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req templateSelectRequest
	if err := verbs.DecodeInput(w, r, 0, &req); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	var (
		updated *appsv1alpha1.Project
		t       template
		source  string
		reason  string
	)
	if strings.TrimSpace(req.Template) == "" && req.Auto {
		updated, t, source, reason, err = s.autoSelectTemplate(r.Context(), call, p)
	} else {
		updated, t, err = s.selectTemplate(r.Context(), call, p, req.Template)
	}
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	raw, _ := json.Marshal(updated)
	verbs.WriteResult(w, r, call, templateSelectResponse{
		Template:   t.Name,
		Components: t.WorkspacePaths(),
		Project:    raw,
		Source:     source,
		Reason:     reason,
	})
}

const selectTemplateMaxAttempts = 3

// selectTemplate writes t as the project's Template and its development
// binding's, retrying on optimistic concurrency conflicts against the latest
// version of the Project.
func (s *Server) selectTemplate(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, name string) (*appsv1alpha1.Project, template, error) {
	if p.DeletionTimestamp != nil {
		return nil, template{}, conflict("project is being deleted")
	}
	t, err := readTemplate(ctx, call.Workspace.Client, name)
	if err != nil {
		return nil, template{}, err
	}
	if err := validateTemplateSelection(t); err != nil {
		return nil, template{}, verbs.BadRequest("%v", err)
	}
	if err := validateDevelopmentTemplate(t); err != nil {
		return nil, template{}, verbs.BadRequest("%v", err)
	}
	current := p
	for attempt := 0; attempt < selectTemplateMaxAttempts; attempt++ {
		if current.DeletionTimestamp != nil {
			return nil, template{}, conflict("project is being deleted")
		}
		if current.Spec.Template != nil && strings.TrimSpace(current.Spec.Template.Name) == t.Name {
			return current, t, nil
		}
		next := current.DeepCopy()
		if err := applyDevelopmentTemplate(next, t); err != nil {
			return nil, template{}, err
		}
		err = call.Workspace.Client.Update(ctx, next)
		if err == nil {
			return next, t, nil
		}
		if !apierrors.IsConflict(err) || attempt+1 >= selectTemplateMaxAttempts {
			return nil, template{}, err
		}
		refreshed, getErr := call.Project(ctx)
		if getErr != nil {
			return nil, template{}, getErr
		}
		current = refreshed
	}
	return nil, template{}, conflict("project was modified concurrently")
}
