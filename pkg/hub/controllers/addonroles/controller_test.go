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
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	ctrl "sigs.k8s.io/controller-runtime"
)

// fakeRoles counts syncs and can hold one until released.
type fakeRoles struct {
	syncs atomic.Int32
	hold  chan struct{}
	fail  error
}

func (f *fakeRoles) SyncAllWorkspaceRoles(context.Context) error {
	f.syncs.Add(1)
	if f.hold != nil {
		<-f.hold
	}
	return f.fail
}

// An export change syncs every workspace; a failure is reported for retry.
func TestReconcileSyncs(t *testing.T) {
	roles := &fakeRoles{}
	r := &reconciler{syncer: &syncer{roles: roles}, addon: "edges"}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	if roles.syncs.Load() != 1 {
		t.Fatalf("synced %d times, want 1", roles.syncs.Load())
	}
	roles.fail = errors.New("kcp is away")
	if _, err := r.Reconcile(context.Background(), ctrl.Request{}); err == nil {
		t.Fatal("a failed sync was not reported for retry")
	}
}

// Requests during a sync collapse into one more sync after it.
func TestSyncsDoNotPileUp(t *testing.T) {
	roles := &fakeRoles{hold: make(chan struct{})}
	s := &syncer{roles: roles}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = s.sync(context.Background())
	}()
	for roles.syncs.Load() == 0 {
	}
	for range 5 {
		if err := s.sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// Releasing the running sync releases every later one too: a closed
	// channel never blocks.
	close(roles.hold)
	wg.Wait()
	if roles.syncs.Load() != 2 {
		t.Fatalf("synced %d times, want the running one and one more", roles.syncs.Load())
	}
}
