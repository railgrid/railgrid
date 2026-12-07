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

package virtualworkspace

import (
	"context"
	"strings"

	"k8s.io/apiserver/pkg/authorization/authorizer"
)

// RefuseImpersonation is a server's authorizer with impersonation taken out.
//
// The framework's chain honours Impersonate-* headers and asks the server's
// authorizer whether the caller may impersonate. That authorizer is the
// virtual workspaces' own, written for the requests they serve, and several
// admit any signed-in caller or anybody at all; kcp passes the headers
// through. Asked about impersonation, they would let anyone act as anyone.
// Nothing served from a virtual workspace takes a request on someone else's
// behalf, so every impersonation verb is refused here, around the whole
// server's authorizer, before any virtual workspace is asked: one added later
// cannot let it back in. The legacy verb is "impersonate"; constrained
// impersonation asks "impersonate:<mode>" and "impersonate-on:<mode>:<verb>".
//
// Impersonation an add-on sends to kcp (CallerConfig) is kcp's to decide and
// is not affected.
func RefuseImpersonation(a authorizer.Authorizer) authorizer.Authorizer {
	return authorizer.AuthorizerFunc(func(ctx context.Context, attrs authorizer.Attributes) (authorizer.Decision, string, error) {
		if strings.HasPrefix(attrs.GetVerb(), "impersonate") {
			return authorizer.DecisionDeny, "impersonation is not served here", nil
		}
		return a.Authorize(ctx, attrs)
	})
}
