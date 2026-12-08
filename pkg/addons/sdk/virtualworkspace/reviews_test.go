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
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
)

// recordingReviews keeps the last access review it was asked.
type recordingReviews struct {
	last *authorizationv1.SubjectAccessReview
}

func (r *recordingReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (r *recordingReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	r.last = review
	return nil
}

// A caller is reviewed as itself: the warrant kcp attaches to a call an
// export's virtual workspace forwards is not handed on, and the rest of who
// the caller is, is.
func TestAllowedReviewsTheCallerWithoutItsWarrant(t *testing.T) {
	reviews := &recordingReviews{}
	who := &user.DefaultInfo{Name: "system:serviceaccount:default:railgrid-addon-server", Groups: []string{"system:authenticated"}, Extra: map[string][]string{
		"authorization.kcp.io/warrant":              {`{"user":"system:serviceaccount:default:rest","groups":["system:kcp:admin"]}`},
		"authentication.kubernetes.io/cluster-name": {"addoncluster"},
	}}
	if _, err := NewReviewer(reviews).Allowed(context.Background(), "team", who, authorizationv1.ResourceAttributes{Verb: "get", Resource: "things"}); err != nil {
		t.Fatal(err)
	}
	extra := reviews.last.Spec.Extra
	if _, ok := extra[WarrantExtra]; ok || len(extra["authentication.kubernetes.io/cluster-name"]) != 1 || reviews.last.Spec.User != who.Name {
		t.Fatalf("the review is of %s with %v", reviews.last.Spec.User, extra)
	}
}
