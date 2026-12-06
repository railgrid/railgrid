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

package addon

import (
	"context"
	"fmt"
	"net/url"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// externalHostname is the host of the Platform's public address.
func externalHostname(platform *operatorv1alpha1.Platform) string {
	u, err := url.Parse(platform.Spec.ExternalURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// reconcilePublicRoute publishes the add-on's public listener on the
// Platform's Gateway: an HTTPRoute that sends the listener's paths, on the
// Platform's host, to the listener's port of the add-on's Service. With no
// route to keep (nil), it removes the one an earlier pass made.
//
// The route attaches to the Platform's Gateway and is owned by the
// PlatformAddon: it is collected with the add-on, and a change to it
// reconciles the add-on.
func (r *Reconciler) reconcilePublicRoute(ctx context.Context, p *pass, route *publicRoute) error {
	name := resources.AddonRouteName(p.addon)
	if route == nil {
		// Whatever the add-on is now: an entry without a public listener
		// (spec.custom set on an add-on that had one) may have had one.
		return resources.DeleteRoute(ctx, r.client, p.addon, name)
	}
	if route.hostname == "" {
		return fmt.Errorf("spec.externalURL of Platform %s has no host to publish the %s add-on on", p.platform.Name, p.addon.Name)
	}
	rules := make([]resources.HTTPRouteRule, 0, len(route.listener.Paths))
	for _, prefix := range route.listener.Paths {
		rules = append(rules, resources.HTTPRouteRule{
			PathPrefix:  prefix,
			ServiceName: resources.AddonServiceName(p.addon),
			Port:        route.listener.Port,
		})
	}
	return resources.EnsureHTTPRoute(ctx, r.client, r.scheme, p.platform, p.addon, resources.HTTPRoute{
		Name:      name,
		Component: resources.AddonRouteComponent(p.addon),
		Labels:    resources.AddonLabels(p.addon),
		Hostnames: []string{route.hostname},
		Rules:     rules,
	})
}
