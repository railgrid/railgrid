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

package platform

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// SubReconciler reconciles one part of a Platform. The package documentation
// says what it may read and write.
type SubReconciler interface {
	// Setup is called once, while the Platform controller is built. It adds
	// the watches the sub-reconciler needs beyond the controller's own, on
	// kinds whose changes should reconcile the Platform; most need none
	// and return nil. A watch on a kind the cluster does not serve fails
	// the manager, so one on an optional CRD is added only when
	// mgr.GetRESTMapper() knows the kind.
	Setup(mgr ctrl.Manager, b *builder.Builder) error

	// Reconcile brings the sub-reconciler's part of the cluster to what
	// platform.Spec asks for and writes its part of platform.Status in
	// memory. It returns whether the sub-reconcilers after it can run.
	//
	// An error is for what should be retried with backoff: a failed API
	// call. Waiting for something (a rollout, a Secret that is not there
	// yet) is NotReady with a nil error; the change that ends the wait
	// reconciles the Platform again.
	Reconcile(ctx context.Context, platform *operatorv1alpha1.Platform) (Result, error)
}

// Dependencies is what every sub-reconciler is constructed with.
type Dependencies struct {
	// Client reads from the manager's cache and writes to the API server.
	Client client.Client

	// APIReader reads from the API server directly. It is for the read
	// that must not be stale; everything else uses Client.
	APIReader client.Reader

	// Scheme knows the kinds of the hosting cluster the operator works
	// with. Owner references are set with it.
	Scheme *runtime.Scheme
}

// Result is what a sub-reconciler reports for one pass. The controller turns
// it into the sub-reconciler's condition.
type Result struct {
	// Ready is whether the sub-reconcilers after this one can run.
	Ready bool

	// Reason is the condition's reason, in CamelCase. Empty, it is "Ready"
	// or "NotReady".
	Reason string

	// Message is the condition's message: what is being waited for, for a
	// person to read.
	Message string

	// RequeueAfter asks for another pass after that long. It is for
	// polling what cannot be watched, never for waiting on an object of
	// the cluster.
	RequeueAfter time.Duration
}

// Ready is the Result of a sub-reconciler whose part is in place.
func Ready() Result {
	return Result{Ready: true}
}

// NotReady is the Result of a sub-reconciler that is waiting.
func NotReady(reason, message string) Result {
	return Result{Reason: reason, Message: message}
}

// After returns the Result with a pass asked for after d.
func (r Result) After(d time.Duration) Result {
	r.RequeueAfter = d
	return r
}

// SubReconcilers are the five parts of a Platform. The controller runs them
// in the order of the fields.
type SubReconcilers struct {
	Identity SubReconciler
	KCP      SubReconciler
	Database SubReconciler
	Hub      SubReconciler
	Metering SubReconciler
}
