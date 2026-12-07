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

package project

// What a project owns, and only that.
//
// An object is the project's when it carries the project's label and an
// owner reference to this incarnation of it (its UID). A name alone proves
// nothing: a binding's resourceRef.name is the person's to set, and an
// object of that name may be someone else's. The reconciler adopts, changes
// and deletes only what is the project's; it lists what it owns by the label
// and deletes what no binding asks for any more.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
)

// ownedBy reports whether obj carries an owner reference to this
// incarnation of p.
func ownedBy(obj client.Object, p *appsv1alpha1.Project) bool {
	if obj == nil || p == nil || p.UID == "" {
		return false
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "Project" && ref.UID == p.UID {
			return true
		}
	}
	return false
}

// foreignError is a binding whose object's name is taken by an object that
// is not the project's: only a spec change, or that object going, helps.
type foreignError struct{ kind, name string }

func (e *foreignError) Error() string {
	return fmt.Sprintf("%s %q exists and does not belong to this project; choose another name", e.kind, e.name)
}

func isForeign(err error) bool {
	var foreign *foreignError
	return errors.As(err, &foreign)
}

// errReplacing is a development Instance of another Template, deleted so the
// next pass creates it from the project's current one.
var errReplacing = errors.New("the development Instance runs another template; replacing it")

// ownedInstances lists the Instances labelled for p that this incarnation
// of it owns.
func ownedInstances(ctx context.Context, c client.Client, p *appsv1alpha1.Project) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(InstanceGVK.GroupVersion().WithKind(InstanceGVK.Kind + "List"))
	if err := c.List(ctx, list, client.MatchingLabels{bindings.ProjectLabel: p.Name}); err != nil {
		return nil, err
	}
	out := make([]unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		if ownedBy(&list.Items[i], p) {
			out = append(out, list.Items[i])
		}
	}
	return out, nil
}

// bindingObjectNames are the names of the objects p's bindings ask for. ok
// is false when a binding's name cannot be read (its values do not decode):
// then nothing is known to be unwanted.
func bindingObjectNames(p *appsv1alpha1.Project) (names map[string]bool, ok bool) {
	names = map[string]bool{}
	for _, env := range providerBindings(p) {
		for _, binding := range env.bindings {
			values, err := bindings.Values(binding)
			if err != nil {
				return nil, false
			}
			if name := bindings.ResourceName(p, binding, values); name != "" {
				names[name] = true
			}
		}
	}
	return names, true
}

// deleteObject deletes obj, pinned to the incarnation read; one already gone
// is fine.
func deleteObject(ctx context.Context, c client.Client, obj client.Object) error {
	uid := obj.GetUID()
	err := c.Delete(ctx, obj, client.Preconditions{UID: &uid})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		// Gone, or replaced by another incarnation that is not this one.
		return nil
	}
	return err
}

// pruneInstances deletes the Instances p owns that no binding of it asks
// for any more: a binding removed or renamed, or a resourceRef.name
// changed. keep nil keeps none (the project's teardown).
func pruneInstances(ctx context.Context, c client.Client, p *appsv1alpha1.Project, keep map[string]bool) error {
	owned, err := ownedInstances(ctx, c, p)
	if err != nil {
		return fmt.Errorf("listing the project's Instances: %w", err)
	}
	for i := range owned {
		obj := &owned[i]
		if keep[obj.GetName()] || obj.GetDeletionTimestamp() != nil {
			continue
		}
		if err := deleteObject(ctx, c, obj); err != nil {
			return fmt.Errorf("deleting Instance %q: %w", obj.GetName(), err)
		}
	}
	return nil
}

// prunePullCredentials deletes the pull-credential Secrets p owns that no
// binding names any more (its imagePullSecretRef was dropped, or the
// production binding went).
func prunePullCredentials(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	referenced := map[string]bool{}
	for _, env := range p.Spec.Environments {
		for _, binding := range env.Bindings {
			if ref := binding.ImagePullSecretRef; ref != nil && strings.TrimSpace(ref.Name) != "" {
				referenced[strings.TrimSpace(ref.Name)] = true
			}
		}
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(secretGVK.GroupVersion().WithKind("SecretList"))
	if err := c.List(ctx, list, client.InNamespace(pullcredential.Namespace), client.MatchingLabels{appsv1alpha1.OwnerLabel: appsv1alpha1.Owner}); err != nil {
		return fmt.Errorf("listing the project's pull credentials: %w", err)
	}
	for i := range list.Items {
		secret := &list.Items[i]
		if !ownedBy(secret, p) || !pullcredential.IsSourceSecretName(secret.GetName()) || referenced[secret.GetName()] || secret.GetDeletionTimestamp() != nil {
			continue
		}
		if err := deleteObject(ctx, c, secret); err != nil {
			return fmt.Errorf("deleting pull credential %q: %w", secret.GetName(), err)
		}
	}
	return nil
}
