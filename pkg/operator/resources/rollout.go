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
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
)

// DeploymentWaiting says what a Deployment's rollout is waiting for; empty
// when every replica runs the current template and is available.
func DeploymentWaiting(d *appsv1.Deployment) string {
	name := d.Namespace + "/" + d.Name
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	switch {
	case d.Status.ObservedGeneration < d.Generation:
		return fmt.Sprintf("Deployment %s has not been observed at its current generation yet", name)
	case d.Status.UpdatedReplicas < want:
		return fmt.Sprintf("Deployment %s is rolling out: %d of %d replicas run the current template", name, d.Status.UpdatedReplicas, want)
	case d.Status.Replicas > d.Status.UpdatedReplicas:
		return fmt.Sprintf("Deployment %s is rolling out: %d replicas of an earlier template are still there", name, d.Status.Replicas-d.Status.UpdatedReplicas)
	case d.Status.AvailableReplicas < want:
		return fmt.Sprintf("Deployment %s has %d of %d replicas available", name, d.Status.AvailableReplicas, want)
	}
	return ""
}
