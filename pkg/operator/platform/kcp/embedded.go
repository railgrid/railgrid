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

package kcp

import (
	"context"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// reconcileEmbedded resolves the names of the kcp the hub will run. It
// creates no workload: the hub sub-reconciler, which runs last, does.
func (r *reconciler) reconcileEmbedded(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	hubService := resources.HubServiceName(p)
	host := resources.ServiceHost(p, hubService)

	// The Secret is there before the hub is, so that what fills it finds
	// it and only has to write the key. A nil kubeconfig leaves a filled
	// one alone.
	if err := r.applyAdminSecret(ctx, p, modeEmbedded, nil); err != nil {
		return platform.Result{}, err
	}
	// The hub's pod mounts what has its kcp call metering. It is there
	// before the hub is, which runs later in the same pass.
	config, err := r.meteringConfig(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	if _, err := r.applyMeteringShardConfig(ctx, p, config); err != nil {
		return platform.Result{}, err
	}
	// The hub sub-reconciler serves kcp at this address, issues kcp's
	// certificate for it and has the hub publish the admin kubeconfig with
	// it as its server: all three call the same function.
	setStatus(p, resources.EmbeddedKCPURL(p),
		&operatorv1alpha1.ServiceReference{Name: hubService, Port: resources.EmbeddedKCPPort})

	// kcp serves resources.KCPServingCertSecretName, which the hub
	// sub-reconciler issues from the internal authority for the Service's
	// names: the admin kubeconfig's server is one of them.
	if blocked, err := r.ensurePublicRoute(ctx, p, publicRoute{service: hubService, port: resources.EmbeddedKCPPort, hostname: host, sectionName: resources.EmbeddedKCPPortName}); err != nil {
		return platform.Result{}, err
	} else if blocked != nil {
		return *blocked, nil
	}
	return platform.Ready(), nil
}
