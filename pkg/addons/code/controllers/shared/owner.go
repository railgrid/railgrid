/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package shared

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// RepositoryOwnerReference is the reference a Repository-bound object (a
// DeployKey, a Collaborator, a request against the Repository) carries to its
// Repository. It is not a controller reference: whoever created the object
// may have its own, and the Repository does not manage it. It does make the
// object go with the Repository.
func RepositoryOwnerReference(repo *codev1alpha1.Repository) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: codev1alpha1.SchemeGroupVersion.String(),
		Kind:       "Repository",
		Name:       repo.Name,
		UID:        repo.UID,
	}
}

// EnsureRepositoryOwner adds RepositoryOwnerReference to obj when it is not
// there and persists it. It reports whether it wrote. An object referencing a
// Repository of the same name but another UID keeps the old reference too:
// the garbage collector drops a dangling one.
func EnsureRepositoryOwner(ctx context.Context, c client.Client, obj client.Object, repo *codev1alpha1.Repository) (bool, error) {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == repo.UID {
			return false, nil
		}
	}
	obj.SetOwnerReferences(append(obj.GetOwnerReferences(), RepositoryOwnerReference(repo)))
	if err := c.Update(ctx, obj); err != nil {
		return false, fmt.Errorf("recording Repository %s as the owner of %s: %w", repo.Name, obj.GetName(), err)
	}
	return true, nil
}
