// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package hub

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/railgrid/provider-sdk/dataplane"
	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"

	providersapi "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	tenancyapi "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/browsersession"
	"github.com/railgrid/railgrid/pkg/hub/actionproof"
	"github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/serviceaccounts"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
)

func TestDocumentsActionProofPinsTheNativeActionAndSelectedAccounts(t *testing.T) {
	bindingGVR := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	documentsGVR := schema.GroupVersionResource{Group: "documents.railgrid.ai", Version: "v1alpha1", Resource: "documents"}
	page := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "documents.railgrid.ai/v1alpha1", "kind": "Document",
		"metadata": map[string]any{"name": "demo", "uid": "saved-page-uid"}}}
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{bindingGVR: "APIBindingList"},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "core.kcp.io/v1alpha1", "kind": "LogicalCluster",
			"metadata": map[string]any{"name": "cluster", "annotations": map[string]any{"kcp.io/path": "root:railgrid:tenants:org:ws"}}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIBinding", "metadata": map[string]any{"name": "documents"},
			"spec":   map[string]any{"reference": map[string]any{"export": map[string]any{"name": "documents.providers.railgrid.ai", "path": "root:railgrid:providers:documents"}}},
			"status": map[string]any{"phase": "Bound", "apiExportClusterName": "platform-documents"}}}, page,
	)
	dyn.PrependReactor("create", "subjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
		obj := a.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
		user, _, _ := unstructured.NestedString(obj.Object, "spec", "user")
		if user != "railgrid:author@example.test" {
			t.Fatalf("review used an unverified caller %q", user)
		}
		return true, &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"allowed": true}}}, nil
	})
	registry := providers.NewRegistry()
	registry.Upsert(providers.Provider{
		Name: "documents", WorkspaceCluster: "platform-documents",
		APIExportName: "documents.providers.railgrid.ai", APIExportPath: "root:railgrid:providers:documents",
		HubAccess: []providersapi.ProviderHubAccess{{Capability: providersapi.HubCapabilityMembershipsRead, Scope: providersapi.HubAccessScopeWorkspace}},
		Export: &providersapi.ProviderExport{Name: "documents.providers.railgrid.ai", Resources: []providersapi.ProviderExportResource{{
			Name: "documents", Kind: "Document", APIVersion: "documents.railgrid.ai/v1alpha1",
			Actions: []providersapi.ProviderAction{{Name: "comment", Version: "v1"}},
		}}},
	})
	lookups := 0
	bridge := &providerActionProofBridge{
		keys: serviceaccounts.StaticProofKeySource(strings.Repeat("d", 32)), registry: registry,
		identify: func(*http.Request) (browsersession.Identity, error) {
			return browsersession.Identity{UserID: "user-author", RBACIdentity: "railgrid:author@example.test"}, nil
		},
		mentionUser: func(_ context.Context, name string) (*tenancyapi.User, error) {
			lookups++
			if name != "user-author" {
				t.Fatalf("unexpected account lookup %q", name)
			}
			return &tenancyapi.User{ObjectMeta: metav1.ObjectMeta{Name: name, UID: "author-instance"}, Spec: tenancyapi.UserSpec{RBACIdentity: "railgrid:author@example.test"}}, nil
		},
		memberships: tenant.MembershipLookupFunc(func(context.Context, string) (*tenancyapi.UserMembershipIndex, error) {
			return &tenancyapi.UserMembershipIndex{Spec: tenancyapi.UserMembershipIndexSpec{Entries: []tenancyapi.MembershipIndexEntry{{OrgUUID: "org", WorkspaceUUID: "ws", Role: "member"}}}}, nil
		}),
		clients: func(cluster string) (dynamic.Interface, error) {
			if cluster != "tenant1" {
				return nil, errors.New("wrong tenant")
			}
			return dyn, nil
		},
		caller: func(context.Context, *http.Request, string) (authnv1.UserInfo, error) {
			return authnv1.UserInfo{Username: "railgrid:author@example.test"}, nil
		},
		authenticate: func(_ context.Context, r *http.Request, claims actionproof.Claims) error {
			if r.Header.Get("Authorization") != "Bearer bound-provider" || claims.Provider != "documents" {
				return errors.New("wrong provider")
			}
			return nil
		},
	}
	forward := func(body string) string {
		t.Helper()
		var proof string
		h := bridge.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proof = r.Header.Get(actionproof.Header)
			actual, err := io.ReadAll(r.Body)
			if err != nil || string(actual) != body || r.Header.Get("Authorization") != "Bearer human" {
				t.Fatalf("changed the native request: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		r := httptest.NewRequest(http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/demo/comment", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer human")
		r.Header.Set(actionproof.Header, "untrusted")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("forward failed: %d %s", w.Code, w.Body.String())
		}
		return proof
	}
	if proof := forward(`{"input":{"body":"ordinary message"}}`); proof != "" || lookups != 0 {
		t.Fatal("ordinary comments acquired an identity proof")
	}
	if proof := forward(strings.Repeat(" ", (32<<10)+1) + `{"input":{"mentions":[]}}`); proof != "" || lookups != 0 {
		t.Fatal("oversized envelopes acquired an identity proof")
	}
	proof := forward(`{"input":{"body":"Please look","mentions":[{"account":"user-z","uid":"z-account"},{"account":"user-a","uid":"a-account"},{"account":"user-a","uid":"a-account"}]}}`)
	if proof == "" || proof == "untrusted" {
		t.Fatal("no Hub-issued proof")
	}
	redeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/mention-context", nil)
	redeem.Header.Set("Authorization", "Bearer bound-provider")
	redeem.Header.Set(actionproof.Header, proof)
	claims, err := bridge.verifier().VerifyDocumentsMentionContext(t.Context(), redeem)
	want := []actionproof.MentionAccount{{Account: "user-a", UID: "a-account"}, {Account: "user-z", UID: "z-account"}}
	if err != nil || claims.MentionActorUID != "author-instance" || claims.MentionParentUID != "saved-page-uid" ||
		claims.ParentName != "demo" || !reflect.DeepEqual(claims.MentionAccounts, want) {
		t.Fatalf("incorrect pinned context: %+v, %v", claims, err)
	}
	withHeaders := redeem.Clone(t.Context())
	withHeaders.Header.Set("X-Railgrid-Org", "org")
	withHeaders.Header.Set("X-Railgrid-Workspace", "ws")
	withHeaders.Header.Set(dataplane.HeaderTenant, "tenant1")
	withHeaders.Header.Set(dataplane.HeaderCluster, "tenant1")
	if _, err := bridge.verifier().Verify(t.Context(), withHeaders); err == nil {
		t.Fatal("mention proof redeemed as an ordinary platform action proof")
	}
	page.SetUID("replacement-page")
	if _, err := dyn.Resource(documentsGVR).Update(t.Context(), page, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.verifier().VerifyDocumentsMentionContext(t.Context(), redeem); err == nil {
		t.Fatal("mention proof survived replacement of its parent")
	}
}
