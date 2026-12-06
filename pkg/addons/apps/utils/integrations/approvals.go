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

package integrations

// Approving and revoking the actions of an integration. A request is the
// integration's whole declaration, App Studio's allowedActions: what it
// lists is what the binding has afterwards. An action the binding had and
// the request leaves out is gone, record and all; one it marks revoked keeps
// its record and leaves the role.

import (
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// NormalizeActions checks a requested declaration: actions by name and
// version, each once, each one that is not a revocation carrying the
// digest of the contract the person reviewed. The record fields
// (grantedBy, grantedAt, revokedBy, revokedAt) are the server's, never the
// request's, and are dropped here.
func NormalizeActions(actions []appsv1alpha1.ProjectProviderActionSpec) ([]appsv1alpha1.ProjectProviderActionSpec, error) {
	out := make([]appsv1alpha1.ProjectProviderActionSpec, 0, len(actions))
	seen := map[string]bool{}
	for _, action := range actions {
		name, version, err := ParseAction(action.Name, action.Version)
		if err != nil {
			return nil, err
		}
		key := ActionKey(name, version)
		if seen[key] {
			return nil, invalid("duplicate allowed action %s/%s", name, version)
		}
		seen[key] = true
		digest := strings.TrimSpace(action.SchemaDigest)
		// A revocation is keyed by name and version, and goes through with a
		// stale digest: closing an action must work whatever the catalog
		// says now.
		if !action.Revoked && !SchemaDigestRE.MatchString(digest) {
			return nil, invalid("allowed action %s/%s must include schemaDigest sha256:<64 lowercase hex digits>", name, version)
		}
		out = append(out, appsv1alpha1.ProjectProviderActionSpec{Name: name, Version: version, SchemaDigest: digest, Revoked: action.Revoked})
	}
	return out, nil
}

// Approve is what an approval of an action is checked against before it is
// recorded: that it is in the catalog with that digest, that the person
// approving it accepted the review, and that kcp lets them call it
// themselves on the object. A nil error is an approval.
type Approve func(action appsv1alpha1.ProjectProviderActionSpec) error

// Merge is the binding's actions after the requested declaration, by
// caller at now:
//
//   - an action in force, requested again with the same digest, keeps its
//     record and is not checked again: it widens nothing;
//   - a new action, a revoked one requested in force, or one whose digest
//     changed is an approval, checked by approve, and recorded as the
//     caller's, now;
//   - a revocation of an action in force records who revoked it and when;
//     of one already revoked, changes nothing; of one the binding does not
//     have, is refused.
//
// approve is called only for approvals, so a declaration that only revokes
// or removes goes through when the catalog cannot be read and when the
// caller could no longer call the action themselves.
func Merge(existing, requested []appsv1alpha1.ProjectProviderActionSpec, caller string, now time.Time, approve Approve) ([]appsv1alpha1.ProjectProviderActionSpec, error) {
	caller = strings.TrimSpace(caller)
	if caller == "" {
		return nil, invalid("an authenticated caller is required to change an integration's actions")
	}
	byKey := make(map[string]appsv1alpha1.ProjectProviderActionSpec, len(existing))
	for _, prior := range existing {
		if key := ActionKey(prior.Name, prior.Version); key != "" {
			byKey[key] = prior
		}
	}
	stamp := metav1.NewTime(now.UTC().Truncate(time.Second))
	merged := make([]appsv1alpha1.ProjectProviderActionSpec, 0, len(requested))
	for _, next := range requested {
		prior, had := byKey[ActionKey(next.Name, next.Version)]
		switch {
		case next.Revoked && !had:
			return nil, invalid("cannot revoke unknown action %s/%s", next.Name, next.Version)
		case next.Revoked && prior.Revoked:
			merged = append(merged, *prior.DeepCopy())
		case next.Revoked:
			revoked := *prior.DeepCopy()
			revoked.Revoked, revoked.RevokedBy, revoked.RevokedAt = true, caller, stamp.DeepCopy()
			merged = append(merged, revoked)
		case had && Active(prior) && strings.TrimSpace(prior.SchemaDigest) == next.SchemaDigest:
			merged = append(merged, *prior.DeepCopy())
		default:
			if approve == nil {
				return nil, invalid("action %s/%s cannot be approved here", next.Name, next.Version)
			}
			if err := approve(next); err != nil {
				return nil, err
			}
			merged = append(merged, appsv1alpha1.ProjectProviderActionSpec{
				Name: next.Name, Version: next.Version, SchemaDigest: next.SchemaDigest,
				GrantedBy: caller, GrantedAt: stamp.DeepCopy(),
			})
		}
	}
	return merged, nil
}

// Widens is the actions of merged that are in force and were not, as they
// are, before: what a change adds to the project's role.
func Widens(existing, merged []appsv1alpha1.ProjectProviderActionSpec) []appsv1alpha1.ProjectProviderActionSpec {
	prior := map[string]appsv1alpha1.ProjectProviderActionSpec{}
	for _, a := range existing {
		prior[ActionKey(a.Name, a.Version)] = a
	}
	var out []appsv1alpha1.ProjectProviderActionSpec
	for _, a := range merged {
		if a.Revoked {
			continue
		}
		p, ok := prior[ActionKey(a.Name, a.Version)]
		if !ok || p.Revoked || p.SchemaDigest != a.SchemaDigest {
			out = append(out, a)
		}
	}
	return out
}
