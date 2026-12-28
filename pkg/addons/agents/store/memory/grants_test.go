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

package memory

import (
	"context"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

// A delegation grant lasts DelegationGrantTTL from its last Put, which
// refreshes it; an expired one is gone to HasDelegationGrant and swept by the
// next Put in its cluster.
func TestDelegationGrantsExpireAndRefresh(t *testing.T) {
	ctx := context.Background()
	s := New()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	has := func(want bool, what string) {
		t.Helper()
		ok, err := s.HasDelegationGrant(ctx, "c1", "sa", "coord", "s-1", "alice")
		if err != nil || ok != want {
			t.Fatalf("%s: HasDelegationGrant = %v, %v; want %v", what, ok, err, want)
		}
	}

	if err := s.PutDelegationGrant(ctx, "c1", "sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	has(true, "fresh")

	now = now.Add(store.DelegationGrantTTL - time.Minute)
	has(true, "a minute before expiry")

	// A refresh a minute before expiry buys another full TTL.
	if err := s.PutDelegationGrant(ctx, "c1", "sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(store.DelegationGrantTTL - time.Minute)
	has(true, "refreshed")

	now = now.Add(time.Minute)
	has(false, "at expiry")

	// The next Put in the cluster sweeps it; another cluster's Put does not.
	if err := s.PutDelegationGrant(ctx, "c2", "sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, present := s.grants[grantKey{cluster: "c1", grantee: "sa", parentAgent: "coord", parentSessionID: "s-1", owner: "alice"}]; !present {
		t.Fatal("another cluster's Put swept c1's expired grant")
	}
	if err := s.PutDelegationGrant(ctx, "c1", "other-sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, present := s.grants[grantKey{cluster: "c1", grantee: "sa", parentAgent: "coord", parentSessionID: "s-1", owner: "alice"}]; present {
		t.Fatal("expired grant survived a Put in its cluster")
	}
}
