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

package webhooks

import (
	"context"

	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

// Notices is a controller source fed by the store's delivery announcements
// (store.WatchWebhookDeliveries), on every replica that writes them: each
// notice is enqueued as what requests maps it to, and a Resync notice (the
// store missed some) as everything resync lists. A nil resync enqueues
// nothing for one; the informers' own resync then covers it.
func Notices(s store.Store, requests func(ctx context.Context, n store.WebhookDeliveryNotice) []mcreconcile.Request,
	resync func(ctx context.Context) []mcreconcile.Request) source.TypedSource[mcreconcile.Request] {
	return source.TypedFunc[mcreconcile.Request](func(ctx context.Context, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
		notices, cancel, err := s.WatchWebhookDeliveries(ctx)
		if err != nil {
			return err
		}
		go func() {
			defer cancel()
			for {
				select {
				case <-ctx.Done():
					return
				case n, ok := <-notices:
					if !ok {
						klog.FromContext(ctx).Info("The webhook delivery notices closed")
						return
					}
					var reqs []mcreconcile.Request
					switch {
					case n.Resync && resync != nil:
						reqs = resync(ctx)
					case !n.Resync:
						reqs = requests(ctx, n)
					}
					for _, req := range reqs {
						q.Add(req)
					}
				}
			}
		}()
		return nil
	})
}
