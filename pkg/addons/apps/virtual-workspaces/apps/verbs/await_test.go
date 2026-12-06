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

package verbs

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
)

// Await returns once the object's own events show what it waits for, and
// says when the object goes.
func TestAwait(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).
		WithObjects(&appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"}}).Build()
	ws := Workspace{Client: c}
	go func() {
		time.Sleep(50 * time.Millisecond)
		p := &appsv1alpha1.Project{}
		_ = c.Get(context.Background(), client.ObjectKey{Name: "shop"}, p)
		p.Status.Phase = "Ready"
		_ = c.Update(context.Background(), p)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"}}
	if err := Await(ctx, ws, p, func() bool { return p.Status.Phase == "Ready" }); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = c.Delete(context.Background(), &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop"}})
	}()
	if err := Await(ctx, ws, p, func() bool { return false }); !errors.Is(err, ErrGone) {
		t.Fatalf("a deleted object: %v", err)
	}
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	_ = c.Create(context.Background(), &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "other"}})
	other := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "other"}}
	if err := Await(short, ws, other, func() bool { return false }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a wait that never ends: %v", err)
	}
}
