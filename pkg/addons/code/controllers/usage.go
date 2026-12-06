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

package controllers

import (
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/usage"
)

// usageMeters are the resource counters this add-on reports to metering
// (pkg/addons/sdk/usage): the number of Repositories in a workspace. One UsageRecord per
// workspace and window is written into the add-on workspace once the hub has
// bound the metering-provider export there; nothing is emitted while it is
// not.
func usageMeters() []usage.Meter {
	return []usage.Meter{
		{Name: "repositories", Kinds: []client.Object{&codev1alpha1.Repository{}}},
	}
}

// setupUsage registers the emitters on the leader's manager. workspace is the
// add-on's own, where the records are written.
func setupUsage(mgr mcmanager.Manager, workspace *rest.Config) error {
	return usage.Setup(mgr, usage.Options{Meters: usageMeters(), Workspace: workspace, Logger: ctrl.Log.WithName("usage")})
}
