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

package addon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type recordedReview struct {
	cluster string
	spec    authorizationv1.SubjectAccessReviewSpec
}

type resourceReviews struct {
	mu      sync.Mutex
	allow   func(cluster string, spec authorizationv1.SubjectAccessReviewSpec) (bool, error)
	records []recordedReview
}

func (r *resourceReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return errors.New("not used")
}

func (r *resourceReviews) SubjectAccessReview(_ context.Context, cluster string, review *authorizationv1.SubjectAccessReview) error {
	r.mu.Lock()
	r.records = append(r.records, recordedReview{cluster: cluster, spec: review.Spec})
	allow := r.allow
	r.mu.Unlock()
	if allow == nil {
		return nil
	}
	ok, err := allow(cluster, review.Spec)
	if err != nil {
		return err
	}
	review.Status.Allowed = ok
	return nil
}

func (r *resourceReviews) last() (recordedReview, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.records) == 0 {
		return recordedReview{}, false
	}
	return r.records[len(r.records)-1], true
}

func (r *resourceReviews) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.records)
}

func TestCallAllowedResourceAndRequireAllowed(t *testing.T) {
	worksuiteGVR := schema.GroupVersionResource{
		Group:    "worksuite.railgrid.ai",
		Version:  "v1alpha1",
		Resource: "documentlibraries",
	}
	edgesGVR := schema.GroupVersionResource{
		Group:    "edges.railgrid.ai",
		Version:  "v1alpha1",
		Resource: "kubernetesclusters",
	}
	secretsGVR := schema.GroupVersionResource{
		Group:    "",
		Version:  "v1",
		Resource: "secrets",
	}
	alice := &user.DefaultInfo{Name: "alice", Groups: []string{"members"}}
	bob := &user.DefaultInfo{Name: "bob", Groups: []string{"viewers"}}

	t.Run("forwards full external GVR attributes and allows authorized caller", func(t *testing.T) {
		rv := &resourceReviews{
			allow: func(cluster string, spec authorizationv1.SubjectAccessReviewSpec) (bool, error) {
				attrs := spec.ResourceAttributes
				return cluster == "team1" &&
					spec.User == "alice" &&
					attrs.Group == "worksuite.railgrid.ai" &&
					attrs.Version == "v1alpha1" &&
					attrs.Resource == "documentlibraries" &&
					attrs.Subresource == "create-document" &&
					attrs.Name == "default" &&
					attrs.Verb == "create", nil
			},
		}
		call := Call{
			Request:  virtualworkspace.Request{Cluster: "team1"},
			Caller:   alice,
			reviewer: virtualworkspace.NewReviewer(rv),
		}

		allowed, err := call.AllowedResource(t.Context(), worksuiteGVR, "default", "create-document", "create")
		if err != nil || !allowed {
			t.Fatalf("AllowedResource = (%v, %v), want (true, nil)", allowed, err)
		}
		if err := call.RequireAllowed(t.Context(), worksuiteGVR, "default", "create-document", "create"); err != nil {
			t.Fatalf("RequireAllowed = %v, want nil", err)
		}
		rec, ok := rv.last()
		if !ok {
			t.Fatal("expected SubjectAccessReview to be called")
		}
		if rec.cluster != "team1" || rec.spec.User != "alice" || rec.spec.ResourceAttributes.Subresource != "create-document" {
			t.Fatalf("unexpected review record: %+v", rec)
		}
	})

	t.Run("denies unauthorized caller with ErrForbidden and descriptive message", func(t *testing.T) {
		rv := &resourceReviews{
			allow: func(string, authorizationv1.SubjectAccessReviewSpec) (bool, error) {
				return false, nil
			},
		}
		call := Call{
			Request:  virtualworkspace.Request{Cluster: "team1"},
			Caller:   bob,
			reviewer: virtualworkspace.NewReviewer(rv),
		}

		allowed, err := call.AllowedResource(t.Context(), worksuiteGVR, "default", "create-document", "create")
		if err != nil || allowed {
			t.Fatalf("AllowedResource = (%v, %v), want (false, nil)", allowed, err)
		}

		err = call.RequireAllowed(t.Context(), worksuiteGVR, "default", "create-document", "create")
		if !errors.Is(err, ErrForbidden) {
			t.Fatalf("RequireAllowed err = %v, want errors.Is(_, ErrForbidden)", err)
		}
		want := `forbidden: you may not create documentlibraries/create-document of worksuite.railgrid.ai "default" in this workspace`
		if err.Error() != want {
			t.Errorf("err = %q, want %q", err.Error(), want)
		}

		// Collection check (empty name and subresource).
		err = call.RequireAllowed(t.Context(), edgesGVR, "", "", "list")
		if !errors.Is(err, ErrForbidden) {
			t.Fatalf("collection RequireAllowed err = %v, want ErrForbidden", err)
		}
		wantCollection := "forbidden: you may not list kubernetesclusters of edges.railgrid.ai in this workspace"
		if err.Error() != wantCollection {
			t.Errorf("err = %q, want %q", err.Error(), wantCollection)
		}

		// Core group check (empty group).
		err = call.RequireAllowed(t.Context(), secretsGVR, "token", "", "get")
		if !errors.Is(err, ErrForbidden) {
			t.Fatalf("core RequireAllowed err = %v, want ErrForbidden", err)
		}
		wantCore := `forbidden: you may not get secrets "token" in this workspace`
		if err.Error() != wantCore {
			t.Errorf("err = %q, want %q", err.Error(), wantCore)
		}
	})

	t.Run("propagates review errors distinctly from ErrForbidden", func(t *testing.T) {
		kcpErr := errors.New("kcp unavailable")
		rv := &resourceReviews{
			allow: func(string, authorizationv1.SubjectAccessReviewSpec) (bool, error) {
				return false, kcpErr
			},
		}
		call := Call{
			Request:  virtualworkspace.Request{Cluster: "team1"},
			Caller:   alice,
			reviewer: virtualworkspace.NewReviewer(rv),
		}
		err := call.RequireAllowed(t.Context(), worksuiteGVR, "default", "create-document", "create")
		if !errors.Is(err, kcpErr) {
			t.Fatalf("got %v, want error wrapping kcpErr", err)
		}
		if errors.Is(err, ErrForbidden) {
			t.Fatalf("transient review failure must not wrap ErrForbidden: %v", err)
		}
	})

	t.Run("fails closed when reviewer or caller is missing", func(t *testing.T) {
		noReviewer := Call{Caller: alice}
		if _, err := noReviewer.AllowedResource(t.Context(), worksuiteGVR, "default", "", "get"); !errors.Is(err, ErrNoReviewer) {
			t.Fatalf("AllowedResource without reviewer = %v, want ErrNoReviewer", err)
		}
		if err := noReviewer.RequireAllowed(t.Context(), worksuiteGVR, "default", "", "get"); !errors.Is(err, ErrNoReviewer) || errors.Is(err, ErrForbidden) {
			t.Fatalf("RequireAllowed without reviewer = %v, want ErrNoReviewer (not ErrForbidden)", err)
		}

		rv := &resourceReviews{allow: func(string, authorizationv1.SubjectAccessReviewSpec) (bool, error) { return true, nil }}
		noCaller := Call{Request: virtualworkspace.Request{Cluster: "team1"}, reviewer: virtualworkspace.NewReviewer(rv)}
		if allowed, err := noCaller.AllowedResource(t.Context(), worksuiteGVR, "default", "", "get"); err != nil || allowed {
			t.Fatalf("AllowedResource without caller = (%v, %v), want (false, nil)", allowed, err)
		}
		if err := noCaller.RequireAllowed(t.Context(), worksuiteGVR, "default", "", "get"); !errors.Is(err, ErrForbidden) {
			t.Fatalf("RequireAllowed without caller = %v, want ErrForbidden", err)
		}
		if rv.count() != 0 {
			t.Fatalf("expected no SAR call when caller is nil, got %d", rv.count())
		}
	})

	t.Run("rejects empty resource or verb without calling reviewer", func(t *testing.T) {
		rv := &resourceReviews{allow: func(string, authorizationv1.SubjectAccessReviewSpec) (bool, error) { return true, nil }}
		call := Call{Request: virtualworkspace.Request{Cluster: "team1"}, Caller: alice, reviewer: virtualworkspace.NewReviewer(rv)}

		for name, tc := range map[string]struct {
			gvr  schema.GroupVersionResource
			verb string
		}{
			"empty resource": {gvr: schema.GroupVersionResource{Group: "worksuite.railgrid.ai", Version: "v1alpha1"}, verb: "get"},
			"empty verb":     {gvr: worksuiteGVR, verb: ""},
		} {
			allowed, err := call.AllowedResource(t.Context(), tc.gvr, "default", "", tc.verb)
			if allowed || err == nil || !strings.Contains(err.Error(), "non-empty resource and verb") {
				t.Errorf("%s: AllowedResource = (%v, %v), want validation error", name, allowed, err)
			}
			err = call.RequireAllowed(t.Context(), tc.gvr, "default", "", tc.verb)
			if err == nil || errors.Is(err, ErrForbidden) {
				t.Errorf("%s: RequireAllowed = %v, want non-ErrForbidden validation error", name, err)
			}
		}
		if rv.count() != 0 {
			t.Fatalf("expected no SAR calls for invalid inputs, got %d", rv.count())
		}
	})
}

func TestEndpointEnforcesCallerRBACForExternalGVR(t *testing.T) {
	externalGVR := schema.GroupVersionResource{
		Group:    "worksuite.railgrid.ai",
		Version:  "v1alpha1",
		Resource: "documentlibraries",
	}
	a := endpointAddon(func(w http.ResponseWriter, r *http.Request, call Call) {
		if err := call.RequireAllowed(r.Context(), externalGVR, "default", "create-document", "create"); err != nil {
			if errors.Is(err, ErrForbidden) {
				Fail(w, http.StatusForbidden, "Forbidden", err.Error())
				return
			}
			Fail(w, http.StatusServiceUnavailable, "ServiceUnavailable", "access review failed")
			return
		}
		Result(w, map[string]any{"caller": call.Caller.GetName()})
	})

	req := virtualworkspace.Request{
		Cluster:  "team1",
		Group:    "example.dev",
		Version:  "v1",
		Resource: "widget-stats",
		KubeVerb: "create",
	}
	rv := &reviews{allowed: map[string]bool{"alice create documentlibraries": true}}

	aliceServer := serve(a, rv, req, &user.DefaultInfo{Name: "alice"})
	defer aliceServer.Close()
	resp, err := http.Post(aliceServer.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authorized caller got status %d, want 200", resp.StatusCode)
	}

	bobServer := serve(a, rv, req, &user.DefaultInfo{Name: "bob"})
	defer bobServer.Close()
	resp, err = http.Post(bobServer.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized caller got status %d, want 403", resp.StatusCode)
	}
}
