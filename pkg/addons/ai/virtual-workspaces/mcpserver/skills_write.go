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

package mcpserver

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

const (
	workspaceSkillIDPrefix = string(aiskills.ScopeWorkspace) + ":"
	// Matches SkillSpec.Document, SkillSpec.Resources, and aiskills bounds.
	maxSkillDocumentBytes   = aiskills.DefaultMaxSkillBytes
	maxSkillResources       = 64
	maxSkillResourceNameLen = 1024
	maxSkillResourceBytes   = aiskills.DefaultMaxResourceBytes
	// Total budget matching SharedSkill and keeping objects safely under etcd limits.
	maxSkillTotalBytes = aiskills.MaxSharedSkillBytes
	// Soft threshold for recommending progressive disclosure into resources.
	largeSkillBodyWarnBytes = 8192
)

// Matches SkillResource.Name kubebuilder pattern.
var skillResourceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

type validateSkillInput struct {
	Name      string                     `json:"name" jsonschema:"workspace Skill object name (or workspace:<name>); lowercase kebab-case DNS subdomain"`
	Document  string                     `json:"document" jsonschema:"full SKILL.md contents with YAML frontmatter (name, single-line description, optional tags) and markdown body"`
	Resources []aiv1alpha1.SkillResource `json:"resources,omitempty" jsonschema:"optional supporting files referenced by SKILL.md (relative path and text content)"`
}

type validateSkillOutput struct {
	Valid         bool     `json:"valid"`
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name,omitempty"`
	ParsedName    string   `json:"parsedName,omitempty"`
	Description   string   `json:"description,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	ResourcePaths []string `json:"resourcePaths,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
	Errors        []string `json:"errors,omitempty"`
}

type createSkillInput struct {
	Name      string                     `json:"name" jsonschema:"workspace Skill object name (or workspace:<name>); lowercase kebab-case DNS subdomain"`
	Document  string                     `json:"document" jsonschema:"full SKILL.md contents with YAML frontmatter (name, single-line description, optional tags) and markdown body"`
	Resources []aiv1alpha1.SkillResource `json:"resources,omitempty" jsonschema:"optional supporting files referenced by SKILL.md (relative path and text content)"`
}

type updateSkillInput struct {
	Name            string                     `json:"name" jsonschema:"workspace Skill object name (or workspace:<name>). Platform (system:*) and add-on (addon:*) skills are read-only."`
	Document        *string                    `json:"document,omitempty" jsonschema:"optional replacement SKILL.md contents; omit to keep the existing document"`
	UpsertResources []aiv1alpha1.SkillResource `json:"upsertResources,omitempty" jsonschema:"optional supporting files to add or replace by path; untouched existing files are preserved"`
	RemoveResources []string                   `json:"removeResources,omitempty" jsonschema:"optional supporting file paths to delete"`
	ResourceVersion string                     `json:"resourceVersion,omitempty" jsonschema:"optional Kubernetes resourceVersion for optimistic concurrency"`
}

type writeSkillOutput struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	ResourceVersion string   `json:"resourceVersion,omitempty"`
	ParsedName      string   `json:"parsedName"`
	Description     string   `json:"description"`
	Tags            []string `json:"tags,omitempty"`
	ResourcePaths   []string `json:"resourcePaths,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

type validatedSkill struct {
	Name          string
	ParsedName    string
	Description   string
	Tags          []string
	ResourcePaths []string
}

func registerSkillWriteTools(srv *mcp.Server, client func() (dynamic.Interface, error)) {
	yes := true
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes}
	createHint := &mcp.ToolAnnotations{ReadOnlyHint: false, IdempotentHint: false, OpenWorldHint: &yes}
	updateHint := &mcp.ToolAnnotations{ReadOnlyHint: false, IdempotentHint: true, OpenWorldHint: &yes}

	mcp.AddTool(srv, &mcp.Tool{
		Name: "validate_skill", Title: "Validate a skill draft", Annotations: readOnly,
		Description: "Validate a workspace Skill draft (object name, SKILL.md frontmatter/body, tags, and supporting files) against Railgrid rules and CRD limits without writing anything.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in validateSkillInput) (*mcp.CallToolResult, validateSkillOutput, error) {
		name, nameErr := normalizeWorkspaceSkillName(in.Name)
		if nameErr != nil {
			name = strings.TrimSpace(in.Name)
		}
		validated, warnings, errs := validateSkillDraft(name, in.Document, in.Resources)
		if nameErr != nil && len(errs) > 0 {
			// Ensure normalizeWorkspaceSkillName's clearer message leads for scope/prefix errors.
			errs[0] = nameErr.Error()
		} else if nameErr != nil {
			errs = append([]string{nameErr.Error()}, errs...)
		}
		if len(errs) > 0 {
			return nil, validateSkillOutput{
				Valid:    false,
				Warnings: warnings,
				Errors:   errs,
			}, nil
		}
		return nil, validateSkillOutput{
			Valid:         true,
			ID:            workspaceSkillIDPrefix + validated.Name,
			Name:          validated.Name,
			ParsedName:    validated.ParsedName,
			Description:   validated.Description,
			Tags:          validated.Tags,
			ResourcePaths: validated.ResourcePaths,
			Warnings:      warnings,
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "create_skill", Title: "Create a workspace skill", Annotations: createHint,
		Description: "Create a new workspace Skill object (SKILL.md and optional supporting files) as the caller. Validate the draft first with validate_skill.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in createSkillInput) (*mcp.CallToolResult, writeSkillOutput, error) {
		name, err := normalizeWorkspaceSkillName(in.Name)
		if err != nil {
			return nil, writeSkillOutput{}, err
		}
		validated, warnings, errs := validateSkillDraft(name, in.Document, in.Resources)
		if len(errs) > 0 {
			return nil, writeSkillOutput{}, fmt.Errorf("invalid skill draft: %s", strings.Join(errs, "; "))
		}
		dyn, err := client()
		if err != nil {
			return nil, writeSkillOutput{}, err
		}
		skill := &aiv1alpha1.Skill{
			TypeMeta: metav1.TypeMeta{
				APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Skill",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name: validated.Name,
			},
			Spec: aiv1alpha1.SkillSpec{
				Document:  in.Document,
				Resources: in.Resources,
			},
		}
		rawObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(skill)
		if err != nil {
			return nil, writeSkillOutput{}, fmt.Errorf("encoding skill %q: %w", validated.Name, err)
		}
		created, err := dyn.Resource(skillsGVR).Create(ctx, &unstructured.Unstructured{Object: rawObj}, metav1.CreateOptions{})
		if err != nil {
			if apierrors.IsAlreadyExists(err) {
				return nil, writeSkillOutput{}, fmt.Errorf("workspace skill %q already exists; use update_skill to modify it or choose a different name", validated.Name)
			}
			return nil, writeSkillOutput{}, fmt.Errorf("creating skill %q: %w", validated.Name, err)
		}
		out := writeSkillOutput{
			ID:              workspaceSkillIDPrefix + created.GetName(),
			Name:            created.GetName(),
			ResourceVersion: created.GetResourceVersion(),
			ParsedName:      validated.ParsedName,
			Description:     validated.Description,
			Tags:            validated.Tags,
			ResourcePaths:   validated.ResourcePaths,
			Warnings:        warnings,
		}
		return &mcp.CallToolResult{Meta: sources(skillsGVR, []unstructured.Unstructured{*created})}, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "update_skill", Title: "Update a workspace skill", Annotations: updateHint,
		Description: "Partially update an existing workspace Skill as the caller. Omit document to keep the existing SKILL.md; use upsertResources to add/replace named files and removeResources to delete named paths while keeping untouched files. Platform (system:*) and add-on (addon:*) skills are read-only.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateSkillInput) (*mcp.CallToolResult, writeSkillOutput, error) {
		name, err := normalizeWorkspaceSkillName(in.Name)
		if err != nil {
			return nil, writeSkillOutput{}, err
		}
		if in.Document == nil && len(in.UpsertResources) == 0 && len(in.RemoveResources) == 0 {
			return nil, writeSkillOutput{}, fmt.Errorf("nothing to update: provide at least one of document, upsertResources, or removeResources")
		}
		dyn, err := client()
		if err != nil {
			return nil, writeSkillOutput{}, err
		}
		existingObj, err := dyn.Resource(skillsGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil, writeSkillOutput{}, fmt.Errorf("workspace skill %q was not found; use create_skill to create it", name)
			}
			return nil, writeSkillOutput{}, fmt.Errorf("reading skill %q: %w", name, err)
		}
		if wanted := strings.TrimSpace(in.ResourceVersion); wanted != "" && existingObj.GetResourceVersion() != wanted {
			return nil, writeSkillOutput{}, fmt.Errorf("skill %q changed (expected resourceVersion %q, current is %q); re-read it with get_skill and retry with the latest resourceVersion", name, wanted, existingObj.GetResourceVersion())
		}
		var existing aiv1alpha1.Skill
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(existingObj.Object, &existing); err != nil {
			return nil, writeSkillOutput{}, fmt.Errorf("decoding skill %q: %w", name, err)
		}
		doc := existing.Spec.Document
		if in.Document != nil {
			doc = *in.Document
		}
		resources, missingRemovals, mergeErrs := mergeSkillResources(existing.Spec.Resources, in.UpsertResources, in.RemoveResources)
		if len(mergeErrs) > 0 {
			return nil, writeSkillOutput{}, fmt.Errorf("invalid resource update: %s", strings.Join(mergeErrs, "; "))
		}
		if in.Document == nil && len(in.UpsertResources) == 0 && len(missingRemovals) == len(in.RemoveResources) {
			return nil, writeSkillOutput{}, fmt.Errorf("none of the paths in removeResources matched an existing supporting file: %s", strings.Join(missingRemovals, ", "))
		}
		validated, warnings, errs := validateSkillDraft(name, doc, resources)
		if len(errs) > 0 {
			return nil, writeSkillOutput{}, fmt.Errorf("invalid updated skill: %s", strings.Join(errs, "; "))
		}
		for _, missing := range missingRemovals {
			warnings = append(warnings, fmt.Sprintf("removeResources path %q was not present on skill %q", missing, name))
		}
		specMap := map[string]any{
			"document": doc,
		}
		if len(resources) > 0 {
			resList := make([]any, 0, len(resources))
			for _, r := range resources {
				resList = append(resList, map[string]any{
					"name":    r.Name,
					"content": r.Content,
				})
			}
			specMap["resources"] = resList
		}
		updatedObj := existingObj.DeepCopy()
		updatedObj.Object["spec"] = specMap
		saved, err := dyn.Resource(skillsGVR).Update(ctx, updatedObj, metav1.UpdateOptions{})
		if err != nil {
			return nil, writeSkillOutput{}, fmt.Errorf("updating skill %q: %w", name, err)
		}
		out := writeSkillOutput{
			ID:              workspaceSkillIDPrefix + saved.GetName(),
			Name:            saved.GetName(),
			ResourceVersion: saved.GetResourceVersion(),
			ParsedName:      validated.ParsedName,
			Description:     validated.Description,
			Tags:            validated.Tags,
			ResourcePaths:   validated.ResourcePaths,
			Warnings:        warnings,
		}
		return &mcp.CallToolResult{Meta: sources(skillsGVR, []unstructured.Unstructured{*saved})}, out, nil
	})
}

func normalizeWorkspaceSkillName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("skill name is required")
	}
	if strings.HasPrefix(name, "system:") || strings.HasPrefix(name, "addon:") {
		return "", fmt.Errorf("skill %q is read-only (platform and add-on skills cannot be updated); use create_skill to fork a customized copy into the workspace", name)
	}
	name = strings.TrimPrefix(name, "workspace:")
	if name == "" || strings.ContainsAny(name, ":/\\") {
		return "", fmt.Errorf("skill name %q is invalid: pass a workspace Skill object name", raw)
	}
	return name, nil
}

func mergeSkillResources(existing, upsert []aiv1alpha1.SkillResource, remove []string) ([]aiv1alpha1.SkillResource, []string, []string) {
	var errs []string
	removeSet := make(map[string]bool, len(remove))
	removeOrder := make([]string, 0, len(remove))
	for _, raw := range remove {
		if raw == "" {
			errs = append(errs, "removeResources cannot contain an empty path")
			continue
		}
		if !removeSet[raw] {
			removeSet[raw] = true
			removeOrder = append(removeOrder, raw)
		}
	}
	upsertSet := make(map[string]bool, len(upsert))
	upsertByName := make(map[string]aiv1alpha1.SkillResource, len(upsert))
	upsertOrder := make([]string, 0, len(upsert))
	for _, r := range upsert {
		if r.Name == "" {
			errs = append(errs, "upsertResources entries must have a non-empty name")
			continue
		}
		if upsertSet[r.Name] {
			errs = append(errs, fmt.Sprintf("duplicate path %q in upsertResources", r.Name))
			continue
		}
		if removeSet[r.Name] {
			errs = append(errs, fmt.Sprintf("path %q cannot appear in both upsertResources and removeResources", r.Name))
			continue
		}
		upsertSet[r.Name] = true
		upsertByName[r.Name] = r
		upsertOrder = append(upsertOrder, r.Name)
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}

	merged := make([]aiv1alpha1.SkillResource, 0, len(existing)+len(upsert))
	seen := make(map[string]bool, len(existing)+len(upsert))
	removedFound := make(map[string]bool, len(removeSet))
	for _, r := range existing {
		if removeSet[r.Name] {
			removedFound[r.Name] = true
			continue
		}
		if replacement, ok := upsertByName[r.Name]; ok {
			merged = append(merged, replacement)
			seen[r.Name] = true
			continue
		}
		merged = append(merged, r)
		seen[r.Name] = true
	}
	for _, path := range upsertOrder {
		if !seen[path] {
			merged = append(merged, upsertByName[path])
		}
	}
	var missingRemovals []string
	for _, path := range removeOrder {
		if !removedFound[path] {
			missingRemovals = append(missingRemovals, path)
		}
	}
	return merged, missingRemovals, nil
}

func validateSkillDraft(name, document string, resources []aiv1alpha1.SkillResource) (validatedSkill, []string, []string) {
	var errs []string
	var warnings []string

	if name == "" {
		errs = append(errs, "name is required")
	} else if strings.HasPrefix(name, "system:") || strings.HasPrefix(name, "addon:") {
		errs = append(errs, fmt.Sprintf("skill %q is read-only (platform and add-on skills cannot be updated); use create_skill to fork a customized copy into the workspace", name))
	} else if strings.ContainsAny(name, ":/\\") {
		errs = append(errs, fmt.Sprintf("name %q cannot contain colons or slashes", name))
	} else if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
		errs = append(errs, fmt.Sprintf("name %q must be a valid DNS subdomain (lowercase kebab-case): %s", name, strings.Join(msgs, ", ")))
	}

	if document == "" {
		errs = append(errs, "document is required")
	} else if len(document) > maxSkillDocumentBytes {
		errs = append(errs, fmt.Sprintf("document exceeds %d bytes (%d bytes)", maxSkillDocumentBytes, len(document)))
	}

	var parsed aiskills.ParsedSkill
	if document != "" && len(document) <= maxSkillDocumentBytes {
		var err error
		parsed, err = aiskills.ParseSkill([]byte(document), aiskills.DefaultLimits())
		if err != nil {
			errs = append(errs, err.Error())
		}
	}

	if len(resources) > maxSkillResources {
		errs = append(errs, fmt.Sprintf("too many supporting files: %d (maximum %d)", len(resources), maxSkillResources))
	}
	totalBytes := len(document)
	seenPaths := make(map[string]bool, len(resources))
	resourcePaths := make([]string, 0, len(resources))
	for _, r := range resources {
		totalBytes += len(r.Name) + len(r.Content)
		if r.Name == "" {
			errs = append(errs, "supporting file name is required")
			continue
		}
		if len(r.Name) > maxSkillResourceNameLen {
			errs = append(errs, fmt.Sprintf("supporting file path %q exceeds %d bytes", r.Name, maxSkillResourceNameLen))
			continue
		}
		if strings.TrimSpace(r.Name) != r.Name {
			errs = append(errs, fmt.Sprintf("supporting file path %q cannot start or end with whitespace", r.Name))
			continue
		}
		if _, err := aiskills.ValidateResourcePath(r.Name); err != nil {
			errs = append(errs, fmt.Sprintf("supporting file path %q is invalid: %s", r.Name, err.Error()))
			continue
		}
		if !skillResourceNamePattern.MatchString(r.Name) {
			errs = append(errs, fmt.Sprintf("supporting file path %q must start with an alphanumeric or underscore and contain only letters, digits, '.', '_', '-', and '/'", r.Name))
			continue
		}
		if r.Name == "SKILL.md" || strings.HasSuffix(r.Name, "/SKILL.md") {
			errs = append(errs, fmt.Sprintf("supporting file path %q cannot be SKILL.md; put skill instructions in document instead", r.Name))
			continue
		}
		if seenPaths[r.Name] {
			errs = append(errs, fmt.Sprintf("duplicate supporting file path %q", r.Name))
			continue
		}
		seenPaths[r.Name] = true
		if len(r.Content) > maxSkillResourceBytes {
			errs = append(errs, fmt.Sprintf("supporting file %q exceeds %d bytes (%d bytes)", r.Name, maxSkillResourceBytes, len(r.Content)))
			continue
		}
		resourcePaths = append(resourcePaths, r.Name)
	}
	if totalBytes > maxSkillTotalBytes {
		errs = append(errs, fmt.Sprintf("skill total size exceeds %d bytes (%d bytes)", maxSkillTotalBytes, totalBytes))
	}

	if parsed.Name != "" {
		if parsed.DroppedTags > 0 {
			warnings = append(warnings, fmt.Sprintf("%d invalid or extra tag(s) were ignored (lowercase letters, digits, and hyphens, at most %d tags)", parsed.DroppedTags, aiskills.MaxSkillTags))
		}
		if name != "" && parsed.Name != name {
			warnings = append(warnings, fmt.Sprintf("frontmatter name %q differs from object name %q; the skill ID will be workspace:%s", parsed.Name, name, name))
		}
		if len(parsed.Content) > largeSkillBodyWarnBytes && len(resources) == 0 {
			warnings = append(warnings, fmt.Sprintf("SKILL.md body is %d bytes with no supporting files; consider moving detailed references or templates into resources", len(parsed.Content)))
		}
	}

	if len(errs) > 0 {
		return validatedSkill{}, warnings, errs
	}
	return validatedSkill{
		Name:          name,
		ParsedName:    parsed.Name,
		Description:   parsed.Description,
		Tags:          parsed.Tags,
		ResourcePaths: resourcePaths,
	}, warnings, nil
}
