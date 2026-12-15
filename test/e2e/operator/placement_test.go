//go:build e2e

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

package operator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/addon"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// The edges add-on moves into the hub and back while a tenant keeps loading
// its pages through kcp. Each placement serves the pages, the old one goes
// only after the new one serves, and the hub carries the add-on exactly
// while it is placed there.
//
// The suite's Platform embeds kcp in the hub, so the hub's rollout for the
// move restarts kcp: the tenant's loads fail for as long as that takes, and
// the step reports how long instead of asserting none do. With a kcp of its
// own and more than one hub replica there is no such window.
func testPlacement(t *testing.T) {
	page := env.apiURL + "/clusters/" + shared.cluster + edgesPage
	edges := addonRef(edgesAddon)
	hubName := resources.HubWorkloadName(platformRef())
	hostedMap := resources.HostedAddonConfigMapName(edges)

	loads := watchPage(t, page)

	// Into the hub.
	setPlacement(t, operatorv1alpha1.PlacementHub)
	waitAvailable(t, addon.ReasonServedByHub, "/services/"+edgesAddon)
	if err := c.Get(t.Context(), key(resources.AddonDeploymentName(edges)), &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the add-on's own Deployment with the hub serving it: %v, want NotFound", err)
	}
	if err := c.Get(t.Context(), key(hostedMap), &corev1.ConfigMap{}); err != nil {
		t.Fatalf("the HostedAddon ConfigMap with the hub serving the add-on: %v", err)
	}
	if hosted := hubHosts(t, hubName); hosted[edgesAddon] == "" {
		t.Fatalf("the hub's template hosts %v, want %s among them", hosted, edgesAddon)
	}
	waitPage(t, page, "from the hub")

	// And out again.
	setPlacement(t, operatorv1alpha1.PlacementDedicated)
	waitAvailable(t, addon.ReasonAvailable, ":8088")
	deploymentReady(t, resources.AddonDeploymentName(edges))
	wait(t, "the HostedAddon ConfigMap going", eventually, func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, key(hostedMap), &corev1.ConfigMap{})
		return apierrors.IsNotFound(err), nil
	})
	wait(t, "the hub rolling out without the add-on", eventually, func(ctx context.Context) (bool, error) {
		hosted := hubHosts(t, hubName)
		_, still := hosted[edgesAddon]
		return !still, fmt.Errorf("the hub's template hosts %v", hosted)
	})
	waitReady(t, platformRef(), eventually)
	waitPage(t, page, "from the add-on's server")

	failed, total, longest := loads()
	t.Logf("the tenant loaded the add-on's pages %d times during the move; %d failed, the longest run of failures %s (embedded kcp restarts with the hub)", total, failed, longest)
	if total-failed == 0 {
		t.Fatal("no load of the add-on's pages succeeded during the move")
	}

	// The steps after this one expect the add-on as the Addon step left it.
	edges = addonRef(edgesAddon)
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(edges), edges); err != nil {
		t.Fatal(err)
	}
	shared.initHash = edges.Status.InitHash
}

func setPlacement(t *testing.T, placement operatorv1alpha1.Placement) {
	t.Helper()
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		edges := addonRef(edgesAddon)
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(edges), edges); err != nil {
			return err
		}
		edges.Spec.Placement = placement
		return c.Update(t.Context(), edges)
	}); err != nil {
		t.Fatalf("setting spec.placement of %s to %s: %v", edgesAddon, placement, err)
	}
	t.Logf("spec.placement of %s set to %s", edgesAddon, placement)
}

// waitAvailable waits for the edges add-on to be Ready for its spec, with
// Available for reason and status.url ending in urlSuffix.
func waitAvailable(t *testing.T, reason, urlSuffix string) {
	t.Helper()
	edges := addonRef(edgesAddon)
	wait(t, fmt.Sprintf("PlatformAddon %s Ready, Available for %s, at *%s", edgesAddon, reason, urlSuffix), addonTimeout, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(edges), edges); err != nil {
			return false, err
		}
		available := meta.FindStatusCondition(edges.Status.Conditions, operatorv1alpha1.PlatformAddonConditionAvailable)
		done := ready(edges.Generation, edges.Status.ObservedGeneration, edges.Status.Conditions) &&
			available != nil && available.Reason == reason && strings.HasSuffix(edges.Status.URL, urlSuffix)
		return done, fmt.Errorf("status.url %q, conditions:\n%s", edges.Status.URL, conditions(edges.Status.Conditions))
	})
}

// hubHosts is the add-ons the hub's template runs, by hash.
func hubHosts(t *testing.T, name string) map[string]string {
	t.Helper()
	var hub appsv1.StatefulSet
	if err := c.Get(t.Context(), key(name), &hub); err != nil {
		t.Fatalf("the hub's StatefulSet %s: %v", name, err)
	}
	value, ok := hub.Spec.Template.Annotations[resources.AnnotationHostedAddons]
	if !ok {
		return map[string]string{}
	}
	return resources.ParseHostedAddons(value)
}

func waitPage(t *testing.T, page, from string) {
	t.Helper()
	wait(t, "kcp serving the edges add-on's pages "+from, eventually, func(ctx context.Context) (bool, error) {
		code, _, err := get(ctx, page, shared.admin.token)
		if err != nil {
			return false, err
		}
		return code == 200, fmt.Errorf("GET %s: %d", page, code)
	})
}

// watchPage loads page as the tenant twice a second until the returned
// function is called, which reports how many loads there were, how many
// failed, and the longest run of failures.
func watchPage(t *testing.T, page string) func() (failed, total int, longest time.Duration) {
	ctx, cancel := context.WithCancel(t.Context())
	var (
		mu              sync.Mutex
		failedN, totalN int
		longestRun      time.Duration
		failingSince    time.Time
		done            = make(chan struct{})
	)
	go func() {
		defer close(done)
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			load, cancelLoad := context.WithTimeout(ctx, 5*time.Second)
			code, _, err := get(load, page, shared.admin.token)
			cancelLoad()
			if ctx.Err() != nil {
				return
			}
			now := time.Now()
			mu.Lock()
			totalN++
			if err != nil || code != 200 {
				failedN++
				if failingSince.IsZero() {
					failingSince = now
				}
				longestRun = max(longestRun, now.Sub(failingSince))
			} else {
				failingSince = time.Time{}
			}
			mu.Unlock()
		}
	}()
	return func() (int, int, time.Duration) {
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return failedN, totalN, longestRun
	}
}
