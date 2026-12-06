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

package resources

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// SetOwner makes owner the controller of obj, so that obj is deleted with it
// and a change to obj reconciles it. Both are in the same namespace: every
// object the operator creates lives in the namespace of its Platform.
func SetOwner(owner, obj client.Object, scheme *runtime.Scheme) error {
	if owner.GetNamespace() != obj.GetNamespace() {
		return fmt.Errorf("%T %s/%s cannot own %T %s/%s: an owner is in its object's namespace",
			owner, owner.GetNamespace(), owner.GetName(), obj, obj.GetNamespace(), obj.GetName())
	}
	return controllerutil.SetControllerReference(owner, obj, scheme)
}

// Apply creates obj, or updates it when mutate changes it, and makes owner
// its controller. obj carries only its name and namespace when Apply is
// called; mutate sets everything else, on the object as the cluster has it
// when it exists, and so must set fields rather than replace the object.
//
//	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
//		Namespace: platform.Namespace, Name: resources.DexDeploymentName(platform),
//	}}
//	_, err := resources.Apply(ctx, c, scheme, platform, deployment, func() error {
//		deployment.Labels = resources.MergeLabels(deployment.Labels, labels)
//		deployment.Spec.Replicas = ptr.To[int32](1)
//		return nil
//	})
//
// A mutate that fills a field the API server defaults differently updates on
// every pass; set such fields in full.
func Apply(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner, obj client.Object, mutate func() error) (controllerutil.OperationResult, error) {
	return controllerutil.CreateOrUpdate(ctx, c, obj, func() error {
		if mutate != nil {
			if err := mutate(); err != nil {
				return err
			}
		}
		return SetOwner(owner, obj, scheme)
	})
}
