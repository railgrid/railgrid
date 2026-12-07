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

package runs

import (
	"context"
	"time"

	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
)

// Changes wakes a wait on Runs: its channel signals (coalesced, carrying
// nothing) whenever a Run of the workspace changes, so the waiter reads its
// Runs again instead of polling them. cancel releases it.
type Changes func(ctx context.Context) (wake <-chan struct{}, cancel func(), err error)

// InformerChanges is Changes from the add-on's watch-backed cache of the
// workspace: every add, update or delete of a Run its informer sees.
func InformerChanges(informers cache.Informers) Changes {
	return func(ctx context.Context) (<-chan struct{}, func(), error) {
		informer, err := informers.GetInformer(ctx, &agentsv1alpha1.Run{})
		if err != nil {
			return nil, nil, err
		}
		wake := make(chan struct{}, 1)
		signal := func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		reg, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { signal() },
			UpdateFunc: func(any, any) { signal() },
			DeleteFunc: func(any) { signal() },
		})
		if err != nil {
			return nil, nil, err
		}
		return wake, func() { _ = informer.RemoveEventHandler(reg) }, nil
	}
}

// Wait calls check until it reports done, or timeout is up, or ctx ends;
// between calls it waits for changes to signal. Nil changes checks once now
// and once at the timeout. It reports whether check said done.
func Wait(ctx context.Context, changes Changes, timeout time.Duration, check func(ctx context.Context) (bool, error)) (bool, error) {
	var wake <-chan struct{}
	if changes != nil {
		ch, cancel, err := changes(ctx)
		if err != nil {
			return false, err
		}
		defer cancel()
		wake = ch
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		// Subscribed before the read: a change between the read and the wait
		// is a signal already queued.
		done, err := check(ctx)
		if err != nil || done {
			return done, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return check(ctx)
		case <-wake:
		}
	}
}

// RequestCancel writes the intent to stop run (RunCancelAnnotation; who
// says who asked and why), signed with key (RunCancelSignatureAnnotation),
// unless it is there already: the one write of everything that cancels a
// run. The Run reconciler stops its turn and ends it.
func RequestCancel(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, who string, key []byte) error {
	if _, ok := run.Annotations[agentsv1alpha1.RunCancelAnnotation]; ok {
		return nil
	}
	patch := client.MergeFrom(run.DeepCopy())
	if run.Annotations == nil {
		run.Annotations = map[string]string{}
	}
	run.Annotations[agentsv1alpha1.RunCancelAnnotation] = who
	if len(key) > 0 {
		run.Annotations[agentsv1alpha1.RunCancelSignatureAnnotation] = inboundtoken.Token(key, inboundtoken.RunCancel, string(run.UID), who)
	}
	return c.Patch(ctx, run, patch)
}

// CancelledBy is what a Run asked to stop says about who asked: the
// annotation's text when the add-on signed it, else that the cancel is
// unattributed (somebody patched the annotation on).
func CancelledBy(run *agentsv1alpha1.Run, key []byte) string {
	who := run.Annotations[agentsv1alpha1.RunCancelAnnotation]
	if len(key) > 0 && who != "" && inboundtoken.Valid(key, inboundtoken.RunCancel, string(run.UID), who, run.Annotations[agentsv1alpha1.RunCancelSignatureAnnotation]) {
		return "cancelled " + who
	}
	return "cancelled (unattributed: the run's cancel annotation was not written by the add-on)"
}
