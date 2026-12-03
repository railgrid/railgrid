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

// Package quota implements the organizations-per-user cap: how many
// Organizations one User may create. It is library-only: the REST createOrg
// handler resolves the cap (the hub flag, overridden per user by
// User.spec.quota), supplies a Counter, and this package compares the two.
//
// Counting ignores personal Organizations (spec.personal=true): those are
// auto-provisioned per User and must not burn the cap.
package quota

import (
	"context"
	"fmt"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// DefaultOrgsPerUser is the hub-wide cap on the Organizations one User may
// create when neither the --default-orgs-per-user flag nor User.spec.quota
// says otherwise.
const DefaultOrgsPerUser int32 = 10

// OrgsForUser returns the cap that applies to user: User.spec.quota when set
// (0 included), otherwise hubDefault.
func OrgsForUser(hubDefault int32, user *tenancyv1alpha1.User) int32 {
	if user != nil && user.Spec.Quota != nil && user.Spec.Quota.Organizations != nil {
		return *user.Spec.Quota.Organizations
	}
	return hubDefault
}

// Counter returns current usage for a quota check.
type Counter interface {
	Count(ctx context.Context) (int32, error)
}

// CounterFunc adapts a function to the Counter interface.
type CounterFunc func(ctx context.Context) (int32, error)

// Count implements Counter.
func (f CounterFunc) Count(ctx context.Context) (int32, error) { return f(ctx) }

// QuotaExceededError is returned when usage is at or above the cap. It
// carries structured fields so the REST handler can answer 409 with a
// machine-readable hint.
type QuotaExceededError struct {
	Owner string
	Count int32
	Cap   int32
}

// Error implements the error interface.
func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("quota exceeded: organizations for %q at %d/%d", e.Owner, e.Count, e.Cap)
}

// CheckOrgQuota verifies the User named owner has created fewer than cap
// Organizations, counter supplying the count of their live, non-personal
// ones. It returns a *QuotaExceededError when usage >= cap, and the Counter's
// error on count failure. A cap of 0 denies: an admin may legitimately forbid
// a user from creating organizations.
func CheckOrgQuota(ctx context.Context, owner string, cap int32, counter Counter) error {
	if counter == nil {
		return fmt.Errorf("quota: counter is required")
	}
	count, err := counter.Count(ctx)
	if err != nil {
		return fmt.Errorf("quota: counting organizations: %w", err)
	}
	if count >= cap {
		return &QuotaExceededError{Owner: owner, Count: count, Cap: cap}
	}
	return nil
}
