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

package addonroles

import (
	"slices"
	"testing"

	"github.com/kcp-dev/logicalcluster/v3"
	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

func bindingIn(cluster, name, addon, exportCluster string) apisv1alpha1.APIBinding {
	b := apisv1alpha1.APIBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Annotations: map[string]string{logicalcluster.AnnotationKey: cluster},
		},
		Status: apisv1alpha1.APIBindingStatus{APIExportClusterName: exportCluster},
	}
	if addon != "" {
		b.Labels = map[string]string{extensionsv1alpha1.AddonLabel: addon}
	}
	return b
}

// An export's event reaches the workspaces whose add-on binding references
// an export of its cluster, whatever the export's name, once each; not the
// bindings of other add-ons, nor a binding that is no add-on's, nor one kcp
// has not bound yet.
func TestBindersOf(t *testing.T) {
	bindings := []apisv1alpha1.APIBinding{
		bindingIn("team-1", "addon-a", "addon-a", "addon-a-cluster"),
		bindingIn("team-2", "addon-a", "addon-a", "addon-a-cluster"),
		bindingIn("team-2", "seed", "", "addon-a-cluster"),
		bindingIn("team-3", "addon-b", "addon-b", "addon-b-cluster"),
		bindingIn("team-4", "addon-a", "addon-a", ""),
		bindingIn("team-1", "addon-a-again", "addon-a-again", "addon-a-cluster"),
	}
	got := bindersOf(bindings, "addon-a-cluster")
	slices.Sort(got)
	if want := []multicluster.ClusterName{"team-1", "team-2"}; !slices.Equal(got, want) {
		t.Fatalf("bindersOf = %v, want %v", got, want)
	}
	if got := bindersOf(bindings, "elsewhere"); len(got) != 0 {
		t.Fatalf("an export no workspace binds reconciled %v", got)
	}
	reqs := workspaceRequests([]multicluster.ClusterName{"team-1"})
	if len(reqs) != 1 || reqs[0].ClusterName != "team-1" || reqs[0].Name != workspaceKey {
		t.Fatalf("requests = %v", reqs)
	}
}
