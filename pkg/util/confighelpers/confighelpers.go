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

// Package confighelpers provides bootstrap helpers inspired by
// github.com/kcp-dev/kcp/config/helpers. We maintain a local copy to avoid
// pulling in the full kcp server module which has dependency conflicts with
// our k8s versions.
package confighelpers

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	kubeyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// annotationCreateOnly marks a manifest Bootstrap creates once and never
// updates, so an operator's later edits to the object survive a restart. It
// is railgrid's own key, read only by this helper: kcp's bootstrap.kcp.io/
// keys are reserved for kcp's system identities by its reserved-metadata
// admission, so a platform applying manifests as a kcp admin (every external
// kcp) cannot set them.
const annotationCreateOnly = "bootstrap.railgrid.ai/create-only"

// annotationCreateOnlyKCP is the key the manifests carried before the rename,
// which is also what kcp's own bootstrap helper uses. Objects created under
// it keep it for good: it is system-reserved, so no kcp admin can remove it,
// and an update that dropped it (or the internal.tenancy.kcp.io/* keys kcp
// stamps on a Workspace) would be refused outright. Those objects were
// created once by bootstrap, which is exactly what the key says, so they are
// skipped the same way.
const annotationCreateOnlyKCP = "bootstrap.kcp.io/create-only"

// annotationMaintainedFields, on a create-only manifest, lists fields (dotted
// paths, comma separated, e.g. "spec.defaultAPIBindings") Bootstrap keeps at
// the manifest's value anyway: what the platform depends on, as opposed to
// what an operator tunes. Every other field stays create-only. It is read
// from the manifest, not from the existing object, so an object created
// before a field was maintained is brought to it.
const annotationMaintainedFields = "bootstrap.railgrid.ai/maintained-fields"

// Bootstrap reads all YAML files from an embed.FS and applies them to the
// cluster using a discovery-based REST mapper. It retries continuously until
// all resources are successfully applied or the context is cancelled.
// Files are applied in dependency order: APIResourceSchemas before APIExports.
func Bootstrap(ctx context.Context, discoveryClient discovery.DiscoveryInterface, dynamicClient dynamic.Interface, embedFS embed.FS) error {
	cache := memory.NewMemCacheClient(discoveryClient)
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(cache)

	return wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		if err := createResourcesFromFS(ctx, dynamicClient, mapper, embedFS); err != nil {
			klog.FromContext(ctx).V(2).Info("Failed to bootstrap resources, retrying", "err", err)
			cache.Invalidate()
			return false, nil
		}
		return true, nil
	})
}

// bootstrapFileOrder returns a sort-key that ensures APIResourceSchemas are
// applied before APIExports (which reference them), and both before any other
// resources.  Within each tier files are ordered alphabetically.
func bootstrapFileOrder(name string) int {
	switch {
	case strings.HasPrefix(name, "apiresourceschema-"):
		return 0
	case strings.HasPrefix(name, "apiexport-"):
		return 1
	default:
		return 2
	}
}

// createResourcesFromFS reads all YAML files from an embed.FS and applies them.
// Files are applied in dependency order: APIResourceSchemas first, then
// APIExports (which reference schemas), then all other resources.
func createResourcesFromFS(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, embedFS embed.FS) error {
	entries, err := embedFS.ReadDir(".")
	if err != nil {
		return err
	}

	files := make([]fs.DirEntry, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		files = append(files, e)
	}
	sort.Slice(files, func(i, j int) bool {
		oi, oj := bootstrapFileOrder(files[i].Name()), bootstrapFileOrder(files[j].Name())
		if oi != oj {
			return oi < oj
		}
		return files[i].Name() < files[j].Name()
	})

	var errs []error
	for _, f := range files {
		if err := createResourceFromFS(ctx, client, mapper, f.Name(), embedFS); err != nil {
			errs = append(errs, err)
		}
	}
	return utilerrors.NewAggregate(errs)
}

// createResourceFromFS reads a single YAML file (possibly multi-document)
// and upserts each resource.
func createResourceFromFS(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, filename string, embedFS embed.FS) error {
	raw, err := embedFS.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", filename, err)
	}
	if len(raw) == 0 {
		return nil
	}

	d := kubeyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(raw)))
	var errs []error
	for i := 1; ; i++ {
		doc, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}

		if err := upsertResource(ctx, client, mapper, doc); err != nil {
			errs = append(errs, fmt.Errorf("failed to create resource %s doc %d: %w", filename, i, err))
		}
	}
	return utilerrors.NewAggregate(errs)
}

// upsertResource deserializes a single YAML document and creates or updates the resource.
func upsertResource(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, raw []byte) error {
	logger := klog.FromContext(ctx)

	// Convert YAML to JSON, then to unstructured.
	jsonData, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return fmt.Errorf("converting YAML to JSON: %w", err)
	}

	u := &unstructured.Unstructured{}
	if err := json.Unmarshal(jsonData, &u.Object); err != nil {
		return fmt.Errorf("unmarshaling JSON: %w", err)
	}

	gvk := u.GroupVersionKind()
	m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return fmt.Errorf("could not get REST mapping for %s: %w", gvk, err)
	}

	_, err = client.Resource(m.Resource).Namespace(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{})
	if err == nil {
		logger.V(2).Info("Created resource", "kind", gvk.Kind, "name", u.GetName())
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return err
	}

	// Already exists — check if we should skip update.
	existing, err := client.Resource(m.Resource).Namespace(u.GetNamespace()).Get(ctx, u.GetName(), metav1.GetOptions{})
	if err != nil {
		return err
	}

	if createOnly(existing) {
		next, changed := maintainFields(existing, u)
		if !changed {
			logger.V(4).Info("Skipping update of create-only resource", "kind", gvk.Kind, "name", u.GetName())
			return nil
		}
		if _, err := client.Resource(m.Resource).Namespace(u.GetNamespace()).Update(ctx, next, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("could not update the maintained fields of %s %s: %w", gvk.Kind, u.GetName(), err)
		}
		logger.V(2).Info("Updated the maintained fields of a create-only resource", "kind", gvk.Kind, "name", u.GetName())
		return nil
	}

	u.SetResourceVersion(existing.GetResourceVersion())
	if _, err = client.Resource(m.Resource).Namespace(u.GetNamespace()).Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("could not update %s %s: %w", gvk.Kind, u.GetName(), err)
	}
	logger.V(2).Info("Updated resource", "kind", gvk.Kind, "name", u.GetName())
	return nil
}

// maintainFields returns existing with the fields desired's
// annotationMaintainedFields names set to desired's values (or removed where
// desired has none), and whether that changed anything.
func maintainFields(existing, desired *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	list := desired.GetAnnotations()[annotationMaintainedFields]
	if strings.TrimSpace(list) == "" {
		return existing, false
	}
	next := existing.DeepCopy()
	changed := false
	for _, path := range strings.Split(list, ",") {
		fields := strings.Split(strings.TrimSpace(path), ".")
		if len(fields) == 0 || fields[0] == "" || fields[0] == "metadata" {
			continue
		}
		want, wantFound, _ := unstructured.NestedFieldCopy(desired.Object, fields...)
		have, haveFound, _ := unstructured.NestedFieldCopy(next.Object, fields...)
		if wantFound == haveFound && equality.Semantic.DeepEqual(want, have) {
			continue
		}
		changed = true
		if !wantFound {
			unstructured.RemoveNestedField(next.Object, fields...)
			continue
		}
		_ = unstructured.SetNestedField(next.Object, want, fields...)
	}
	return next, changed
}

// createOnly reports whether an existing object was created by a bootstrap
// that never updates it, under either key (see annotationCreateOnlyKCP).
func createOnly(existing *unstructured.Unstructured) bool {
	annotations := existing.GetAnnotations()
	_, railgrid := annotations[annotationCreateOnly]
	_, kcp := annotations[annotationCreateOnlyKCP]
	return railgrid || kcp
}
