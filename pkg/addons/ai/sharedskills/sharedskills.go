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

// Package sharedskills is the platform's skills: SharedSkills of the ai
// add-on's own workspace, which every workspace that binds the add-on reads.
//
// SharedSkill is a kind of the add-on's own workspace: its CRD is installed
// there, and the objects are written there (the ones the add-on ships by
// init, the rest by an operator). kcp's cache publishes them (a
// ClusterCachedResource), and the export's sharedskills resource names the
// endpoint slice of that as its virtual storage, so a bound workspace lists
// the platform's skills, read-only. In the add-on's workspace itself the
// SharedSkill CRD keeps the resource, and its binding of its own export
// leaves sharedskills alone.
package sharedskills

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// Name names the ClusterCachedResource that publishes the SharedSkills and
// its endpoint slice, which the export's sharedskills resource references
// (assets/kcp/apiexport.yaml).
const Name = "sharedskills"

// SeededLabel marks a SharedSkill init wrote from the skills the add-on
// ships: init keeps those in step with the binary, and leaves every other
// SharedSkill alone.
const SeededLabel = "ai.railgrid.ai/seeded"

var (
	cachedResourcesGVR      = schema.GroupVersionResource{Group: "cache.kcp.io", Version: "v1alpha1", Resource: "clustercachedresources"}
	cachedEndpointSlicesGVR = schema.GroupVersionResource{Group: "cache.kcp.io", Version: "v1alpha1", Resource: "clustercachedresourceendpointslices"}
	// GVR is the SharedSkills.
	GVR = aiv1alpha1.SchemeGroupVersion.WithResource("sharedskills")
)

// Publish ensures the ClusterCachedResource of the SharedSkills and the
// endpoint slice the export names. Both are immutable where it matters, so
// an existing one is left as it is.
func Publish(ctx context.Context, client dynamic.Interface) error {
	cached := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cachedResourcesGVR.GroupVersion().String(),
		"kind":       "ClusterCachedResource",
		"metadata":   map[string]any{"name": Name},
		"spec": map[string]any{
			"group":    aiv1alpha1.GroupName,
			"version":  aiv1alpha1.Version,
			"resource": GVR.Resource,
		},
	}}
	if _, err := client.Resource(cachedResourcesGVR).Create(ctx, cached, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ClusterCachedResource %s: %w", Name, err)
	}
	slice := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": cachedEndpointSlicesGVR.GroupVersion().String(),
		"kind":       "ClusterCachedResourceEndpointSlice",
		"metadata":   map[string]any{"name": Name},
		"spec": map[string]any{
			"clusterCachedResource": map[string]any{"name": Name},
			"export":                map[string]any{"name": aiv1alpha1.APIExportName},
		},
	}}
	if _, err := client.Resource(cachedEndpointSlicesGVR).Create(ctx, slice, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ClusterCachedResourceEndpointSlice %s: %w", Name, err)
	}
	return nil
}

// WaitForIdentity returns once kcp has given the cached SharedSkills an
// identity, which is when a bound workspace can read them.
func WaitForIdentity(ctx context.Context, client dynamic.Interface) error {
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, time.Minute, true, func(ctx context.Context) (bool, error) {
		cached, err := client.Resource(cachedResourcesGVR).Get(ctx, Name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		identity, _, _ := unstructured.NestedString(cached.Object, "status", "identityHash")
		return identity != "", nil
	})
	if err != nil {
		return fmt.Errorf("waiting for kcp to cache the SharedSkills (ClusterCachedResource %s has no identity): %w", Name, err)
	}
	return nil
}

// Load reads the skills in files, one per directory (its SKILL.md and the
// files beside and below it), as the SharedSkills init seeds: named by their
// directory, on by default. A skill that would not load in a catalog, or
// that the kind's limits refuse, is an error: what ships must seed.
func Load(files fs.FS) ([]aiv1alpha1.SharedSkill, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, err
	}
	var out []aiv1alpha1.SharedSkill
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		name := entry.Name()
		document, err := fs.ReadFile(files, path.Join(name, "SKILL.md"))
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", name, err)
		}
		if _, err := aiskills.ParseSkill(document, aiskills.DefaultLimits()); err != nil {
			return nil, fmt.Errorf("skill %s: %w", name, err)
		}
		skill := aiv1alpha1.SharedSkill{
			TypeMeta:   metav1.TypeMeta{APIVersion: aiv1alpha1.SchemeGroupVersion.String(), Kind: "SharedSkill"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{SeededLabel: "true"}},
			Spec:       aiv1alpha1.SharedSkillSpec{Document: string(document), Default: aiv1alpha1.SkillDefaultEnabled},
		}
		size := len(document)
		err = fs.WalkDir(files, name, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel := strings.TrimPrefix(p, name+"/")
			if rel == "SKILL.md" {
				return nil
			}
			if _, err := aiskills.ValidateResourcePath(rel); err != nil {
				return err
			}
			content, err := fs.ReadFile(files, p)
			if err != nil {
				return err
			}
			if !utf8.Valid(content) {
				return fmt.Errorf("%s is not text", rel)
			}
			if len(content) > aiskills.DefaultMaxResourceBytes {
				return fmt.Errorf("%s exceeds %d bytes", rel, aiskills.DefaultMaxResourceBytes)
			}
			size += len(rel) + len(content)
			skill.Spec.Resources = append(skill.Spec.Resources, aiv1alpha1.SkillResource{Name: rel, Content: string(content)})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", name, err)
		}
		if size > aiskills.MaxSharedSkillBytes {
			return nil, fmt.Errorf("skill %s exceeds %d bytes", name, aiskills.MaxSharedSkillBytes)
		}
		sort.Slice(skill.Spec.Resources, func(i, j int) bool { return skill.Spec.Resources[i].Name < skill.Spec.Resources[j].Name })
		out = append(out, skill)
	}
	return out, nil
}

// Seed creates or updates a SharedSkill for every skill in files (Load),
// and deletes the ones init wrote before (SeededLabel) whose skill is no
// longer in files: a skill dropped from a release goes from every workspace
// with it. A SharedSkill that is already there keeps its spec.default, which
// is an operator's to change; its document and files are brought to the
// ones shipped. One init did not write (it has no SeededLabel) is an
// operator's and is left as it is, whatever its name.
func Seed(ctx context.Context, client dynamic.Interface, files fs.FS) (int, error) {
	skills, err := Load(files)
	if err != nil {
		return 0, err
	}
	count := 0
	shipped := make(map[string]struct{}, len(skills))
	for i := range skills {
		shipped[skills[i].Name] = struct{}{}
		// Two inits may run at once (a Job retried, two replicas' hooks),
		// and each write loses to the other's at most once per object.
		wrote := false
		err := retry.OnError(retry.DefaultRetry, func(err error) bool {
			return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
		}, func() (err error) {
			wrote, err = apply(ctx, client, &skills[i])
			return err
		})
		if err != nil {
			return count, fmt.Errorf("SharedSkill %s: %w", skills[i].Name, err)
		}
		if wrote {
			count++
		}
	}
	seeded, err := client.Resource(GVR).List(ctx, metav1.ListOptions{LabelSelector: SeededLabel + "=true"})
	if err != nil {
		return count, fmt.Errorf("listing the seeded SharedSkills: %w", err)
	}
	for _, item := range seeded.Items {
		if _, ok := shipped[item.GetName()]; ok {
			continue
		}
		if err := client.Resource(GVR).Delete(ctx, item.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return count, fmt.Errorf("deleting SharedSkill %s, which is no longer shipped: %w", item.GetName(), err)
		}
	}
	return count, nil
}

// apply writes one seeded SharedSkill, and says whether it did: one an
// operator owns is left alone.
func apply(ctx context.Context, client dynamic.Interface, skill *aiv1alpha1.SharedSkill) (bool, error) {
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(skill)
	if err != nil {
		return false, err
	}
	desired := &unstructured.Unstructured{Object: object}
	unstructured.RemoveNestedField(desired.Object, "metadata", "creationTimestamp")
	shared := client.Resource(GVR)
	current, err := shared.Get(ctx, skill.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = shared.Create(ctx, desired, metav1.CreateOptions{})
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	if current.GetLabels()[SeededLabel] != "true" {
		return false, nil
	}
	if kept, found, _ := unstructured.NestedString(current.Object, "spec", "default"); found && kept != "" {
		if err := unstructured.SetNestedField(desired.Object, kept, "spec", "default"); err != nil {
			return false, err
		}
	}
	current.Object["spec"] = desired.Object["spec"]
	_, err = shared.Update(ctx, current, metav1.UpdateOptions{})
	return err == nil, err
}
