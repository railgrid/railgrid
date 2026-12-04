// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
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

func TestDocumentsPageAccessProofBindsNativeGrantAndOptionalDiscovery(t *testing.T) {
	bindingGVR := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	page := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "documents.railgrid.ai/v1alpha1", "kind": "Document",
		"metadata": map[string]any{"name": "document-restricted-123", "uid": "document-uid"}}}
	ordinaryPage := page.DeepCopy()
	ordinaryPage.SetName("ordinary-page")
	ordinaryPage.SetUID("ordinary-uid")
	library := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "documents.railgrid.ai/v1alpha1", "kind": "DocumentLibrary",
		"metadata": map[string]any{"name": "documents", "uid": "library-uid"}}}
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{bindingGVR: "APIBindingList"},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "core.kcp.io/v1alpha1", "kind": "LogicalCluster",
			"metadata": map[string]any{"name": "cluster", "annotations": map[string]any{"kcp.io/path": "root:railgrid:tenants:org:ws"}}}},
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIBinding", "metadata": map[string]any{"name": "documents"},
			"spec":   map[string]any{"reference": map[string]any{"export": map[string]any{"name": "documents.providers.railgrid.ai", "path": "root:railgrid:providers:documents"}}},
			"status": map[string]any{"phase": "Bound", "apiExportClusterName": "platform-documents"}}}, page, ordinaryPage, library,
	)
	dyn.PrependReactor("create", "subjectaccessreviews", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"allowed": true}}}, nil
	})
	registry := providers.NewRegistry()
	registry.Upsert(providers.Provider{
		Name: "documents", WorkspaceCluster: "platform-documents",
		APIExportName: "documents.providers.railgrid.ai", APIExportPath: "root:railgrid:providers:documents",
		HubAccess: []providersapi.ProviderHubAccess{{Capability: providersapi.HubCapabilityMembershipsRead, Scope: providersapi.HubAccessScopeWorkspace}},
		Export: &providersapi.ProviderExport{Name: "documents.providers.railgrid.ai", Resources: []providersapi.ProviderExportResource{
			{Name: "documents", Kind: "Document", APIVersion: "documents.railgrid.ai/v1alpha1", Verbs: []providersapi.ProviderVerb{
				{Name: "page-owner-recovery"}, {Name: "recover-page-owner"},
				{Name: "collaboration-stream", Stream: true, ReadOnly: true},
			}, Actions: []providersapi.ProviderAction{
				{Name: "page-grants"}, {Name: "set-page-grant"}, {Name: "read"},
				{Name: "collaboration-open"}, {Name: "collaboration-append"}, {Name: "collaboration-resume"}, {Name: "collaboration-checkpoint"},
				{Name: "collaboration-awareness"}, {Name: "resolve-synced-blocks", ReadOnly: true}, {Name: "edit-synced-block-source"},
			}},
			{Name: "documentlibraries", Kind: "DocumentLibrary", APIVersion: "documents.railgrid.ai/v1alpha1", Actions: []providersapi.ProviderAction{
				{Name: "create-restricted-page"}, {Name: "list-documents"}, {Name: "search"}, {Name: "personal-documents"},
			}},
		}},
	})
	users := map[string]*tenancyapi.User{
		"user-alice": {ObjectMeta: metav1.ObjectMeta{Name: "user-alice", UID: types.UID("alice-uid")}, Spec: tenancyapi.UserSpec{RBACIdentity: "railgrid:alice@example.test"}},
		"user-bob":   {ObjectMeta: metav1.ObjectMeta{Name: "user-bob", UID: types.UID("bob-uid")}},
	}
	memberships := tenant.MembershipLookupFunc(func(_ context.Context, name string) (*tenancyapi.UserMembershipIndex, error) {
		uid, generation := "", ""
		switch name {
		case "user-alice":
			uid, generation = "alice-index", "alice-generation"
		case "user-bob":
			uid, generation = "bob-index", "bob-generation"
		default:
			return nil, errors.New("unknown membership account")
		}
		return &tenancyapi.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(uid)},
			Spec: tenancyapi.UserMembershipIndexSpec{Entries: []tenancyapi.MembershipIndexEntry{{
				OrgUUID: "org", WorkspaceUUID: "ws", Role: tenancyapi.MembershipRoleMember, AccessGeneration: generation,
			}}}}, nil
	})
	const providerToken = "bound-provider"
	bridge := &providerActionProofBridge{
		keys: serviceaccounts.StaticProofKeySource(strings.Repeat("p", 32)), registry: registry,
		identify: func(*http.Request) (browsersession.Identity, error) {
			return browsersession.Identity{UserID: "user-alice", RBACIdentity: "railgrid:alice@example.test"}, nil
		},
		mentionUser: func(_ context.Context, name string) (*tenancyapi.User, error) { return users[name], nil },
		memberships: memberships,
		clients: func(cluster string) (dynamic.Interface, error) {
			if cluster != "tenant1" {
				return nil, errors.New("wrong tenant")
			}
			return dyn, nil
		},
		caller: func(context.Context, *http.Request, string) (authnv1.UserInfo, error) {
			return authnv1.UserInfo{Username: "railgrid:alice@example.test"}, nil
		},
		authenticate: func(_ context.Context, r *http.Request, claims actionproof.Claims) error {
			if r.Header.Get("Authorization") != "Bearer "+providerToken || claims.Provider != "documents" {
				return errors.New("wrong provider")
			}
			return nil
		},
	}
	forwardWithMethod := func(method, path, body string, pageAccessHint bool) (int, string, string, string) {
		t.Helper()
		var proof, forwardedBody, forwardedHint string
		h := bridge.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proof = r.Header.Get(actionproof.Header)
			forwardedHint = r.Header.Get(actionproof.DocumentsPageAccessRequestHeader)
			actual, err := io.ReadAll(r.Body)
			if err != nil || string(actual) != body || r.Header.Get("Authorization") != "Bearer human" {
				t.Fatalf("native action changed: %v", err)
			}
			forwardedBody = string(actual)
			w.WriteHeader(http.StatusNoContent)
		}))
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer human")
		r.Header.Set(actionproof.Header, "untrusted-proof")
		if pageAccessHint {
			r.Header.Set(actionproof.DocumentsPageAccessRequestHeader, "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, proof, forwardedBody, forwardedHint
	}
	forward := func(path, body string, pageAccessHint bool) (int, string, string, string) {
		return forwardWithMethod(http.MethodPost, path, body, pageAccessHint)
	}

	grantBody := `{"input":{"documentUID":"document-uid","account":{"account":"user-bob","uid":"bob-uid","membershipGeneration":"bob-generation"},"operation":"grant","requestID":"grant-request-1","expectedVersion":4}}`
	status, proof, forwarded, hint := forward("/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/set-page-grant", grantBody, false)
	if status != http.StatusNoContent || proof == "" || forwarded != grantBody || hint != "" {
		t.Fatalf("page grant forward status=%d proof=%t bodyPreserved=%v hint=%q", status, proof != "", forwarded == grantBody, hint)
	}
	redeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
	redeem.Header.Set("Authorization", "Bearer "+providerToken)
	redeem.Header.Set(actionproof.Header, proof)
	claims, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), redeem)
	if err != nil || claims.ParentUID != "document-uid" || claims.ParentName != "document-restricted-123" ||
		claims.ProviderWorkspaceCluster != "platform-documents" || claims.PageAccessActorUID != "alice-uid" ||
		claims.ActorMembershipGeneration != "alice-generation" || claims.Grant == nil ||
		claims.Grant.Account != (actionproof.MembershipAccount{Account: "user-bob", UID: "bob-uid", MembershipGeneration: "bob-generation"}) ||
		claims.Grant.Operation != "grant" || claims.Grant.RequestID != "grant-request-1" || claims.Grant.ExpectedVersion != 4 {
		t.Fatalf("incorrect page access proof: %+v, %v", claims, err)
	}
	replacement, ok := registry.Get("documents")
	if !ok {
		t.Fatal("registered Documents provider disappeared")
	}
	replacement.WorkspaceCluster = "replacement-documents"
	registry.Upsert(replacement)
	binding, err := dyn.Resource(bindingGVR).Get(t.Context(), "documents", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(binding.Object, "replacement-documents", "status", "apiExportClusterName"); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(bindingGVR).Update(t.Context(), binding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), redeem); err == nil {
		t.Fatal("page proof survived replacement of the bound Documents provider workspace")
	}
	// Restore the bound provider so the owner-recovery proofs below exercise the
	// live capability rather than the deliberate replacement above.
	replacement.WorkspaceCluster = "platform-documents"
	registry.Upsert(replacement)
	if err := unstructured.SetNestedField(binding.Object, "platform-documents", "status", "apiExportClusterName"); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(bindingGVR).Update(t.Context(), binding, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	streamPath := "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/collaboration-stream"
	streamBody := `{"documentUID":"document-uid","generation":"live-generation"}`
	status, streamProof, forwarded, _ := forward(streamPath, streamBody, false)
	if status != http.StatusNoContent || streamProof == "" || forwarded != streamBody {
		t.Fatalf("stream proof forward status=%d proof=%t bodyPreserved=%v", status, streamProof != "", forwarded == streamBody)
	}
	streamRedeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
	streamRedeem.Header.Set("Authorization", "Bearer "+providerToken)
	streamRedeem.Header.Set(actionproof.Header, streamProof)
	for range 2 {
		streamClaims, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), streamRedeem)
		if err != nil || streamClaims.Verb != "collaboration-stream" || streamClaims.Method != http.MethodPost ||
			streamClaims.ParentUID != "document-uid" || streamClaims.ActorMembershipGeneration != "alice-generation" || streamClaims.Grant != nil {
			t.Fatalf("incorrect stream page-access proof: %+v, %v", streamClaims, err)
		}
	}

	awarenessPath := "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/collaboration-awareness"
	awarenessBody := `{"input":{"documentUID":"document-uid","generation":"live-generation","sessionID":"8ca5e0c2-9b27-4221-9e74-2107195cb149","operation":"read"}}`
	status, awarenessProof, forwarded, _ := forward(awarenessPath, awarenessBody, false)
	if status != http.StatusNoContent || awarenessProof == "" || forwarded != awarenessBody {
		t.Fatalf("awareness proof forward status=%d proof=%t bodyPreserved=%v", status, awarenessProof != "", forwarded == awarenessBody)
	}
	awarenessRedeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
	awarenessRedeem.Header.Set("Authorization", "Bearer "+providerToken)
	awarenessRedeem.Header.Set(actionproof.Header, awarenessProof)
	awarenessClaims, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), awarenessRedeem)
	if err != nil || awarenessClaims.Verb != "collaboration-awareness" || awarenessClaims.Method != http.MethodPost ||
		awarenessClaims.ParentUID != "document-uid" || awarenessClaims.ActorMembershipGeneration != "alice-generation" || awarenessClaims.Grant != nil {
		t.Fatalf("incorrect awareness page-access proof: %+v, %v", awarenessClaims, err)
	}

	const resolveVerb = "resolve-synced-blocks"
	const editSourceVerb = "edit-synced-block-source"
	const documentsBase = "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/"
	var restrictedSyncedBlockProofs []*http.Request
	for _, tc := range []struct {
		name, uid, verb, suffix string
		hint, wantProof         bool
	}{
		{name: "document-restricted-123", uid: "document-uid", verb: resolveVerb, wantProof: true},
		{name: "ordinary-page", uid: "ordinary-uid", verb: resolveVerb, hint: true, wantProof: true},
		{name: "ordinary-page", uid: "ordinary-uid", verb: resolveVerb},
		{name: "ordinary-page", uid: "ordinary-uid", verb: resolveVerb, hint: true, suffix: "/unrecognized"},
		{name: "ordinary-page", uid: "ordinary-uid", verb: resolveVerb, hint: true, suffix: "?component=unrecognized"},
		{name: "document-restricted-123", uid: "document-uid", verb: editSourceVerb, wantProof: true},
		{name: "ordinary-page", uid: "ordinary-uid", verb: editSourceVerb, hint: true, wantProof: true},
		{name: "ordinary-page", uid: "ordinary-uid", verb: editSourceVerb},
	} {
		body := fmt.Sprintf(`{"input":{"documentUID":%q,"revision":"saved-revision"}}`, tc.uid)
		status, proof, forwarded, hint := forward(documentsBase+tc.name+"/"+tc.verb+tc.suffix, body, tc.hint)
		if status != http.StatusNoContent || (proof != "") != tc.wantProof || forwarded != body || hint != "" {
			t.Fatalf("%s %s%s (hint=%t): status=%d proof=%t bodyPreserved=%t forwardedHint=%q", tc.verb, tc.name, tc.suffix, tc.hint, status, proof != "", forwarded == body, hint)
		}
		if !tc.wantProof {
			continue
		}
		redeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
		redeem.Header.Set("Authorization", "Bearer "+providerToken)
		redeem.Header.Set(actionproof.Header, proof)
		claims, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), redeem)
		if err != nil || claims.Verb != tc.verb || claims.Method != http.MethodPost ||
			claims.ParentName != tc.name || claims.ParentUID != tc.uid || claims.PageAccessActorUID != "alice-uid" ||
			claims.ActorMembershipGeneration != "alice-generation" || claims.Grant != nil {
			t.Fatalf("incorrect %s proof for %s: %+v, %v", tc.verb, tc.name, claims, err)
		}
		if tc.name == "document-restricted-123" {
			restrictedSyncedBlockProofs = append(restrictedSyncedBlockProofs, redeem)
		}
	}

	recoveryBody := `{"input":{}}`
	var latestOwnerProof string
	for _, verb := range []string{"page-owner-recovery", "recover-page-owner"} {
		path := "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/" + verb
		status, ownerProof, forwarded, hint := forward(path, recoveryBody, false)
		if status != http.StatusNoContent || ownerProof == "" || forwarded != recoveryBody || hint != "" {
			t.Fatalf("%s proof forward status=%d proof=%t bodyPreserved=%v hint=%q", verb, status, ownerProof != "", forwarded == recoveryBody, hint)
		}
		latestOwnerProof = ownerProof
		ownerRedeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
		ownerRedeem.Header.Set("Authorization", "Bearer "+providerToken)
		ownerRedeem.Header.Set(actionproof.Header, ownerProof)
		ownerClaims, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), ownerRedeem)
		if err != nil || ownerClaims.Verb != verb || ownerClaims.Method != http.MethodPost ||
			ownerClaims.ParentName != "document-restricted-123" || ownerClaims.ParentUID != "document-uid" ||
			ownerClaims.ProviderWorkspaceCluster != "platform-documents" || ownerClaims.ClusterID != "tenant1" ||
			ownerClaims.OrgUUID != "org" || ownerClaims.WorkspaceUUID != "ws" || ownerClaims.PageAccessActorUID != "alice-uid" ||
			ownerClaims.ActorMembershipGeneration != "alice-generation" || ownerClaims.Grant != nil {
			t.Fatalf("incorrect %s owner-recovery proof: %+v, %v", verb, ownerClaims, err)
		}
	}
	verifyLatestOwnerProof := func() error {
		t.Helper()
		ownerRedeem := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
		ownerRedeem.Header.Set("Authorization", "Bearer "+providerToken)
		ownerRedeem.Header.Set(actionproof.Header, latestOwnerProof)
		_, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), ownerRedeem)
		return err
	}
	pageGVR := schema.GroupVersionResource{Group: "documents.railgrid.ai", Version: "v1alpha1", Resource: "documents"}
	pageObject, err := dyn.Resource(pageGVR).Get(t.Context(), "document-restricted-123", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pageObject.SetUID(types.UID("replacement-document-uid"))
	if _, err := dyn.Resource(pageGVR).Update(t.Context(), pageObject, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), streamRedeem); err == nil {
		t.Fatal("stream page-access proof survived replacement of the addressed Document")
	}
	if _, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), awarenessRedeem); err == nil {
		t.Fatal("awareness page-access proof survived replacement of the addressed Document")
	}
	for _, redeem := range restrictedSyncedBlockProofs {
		if _, err := bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), redeem); err == nil {
			t.Fatal("synced-block proof survived replacement of the addressed Document")
		}
	}
	if err := verifyLatestOwnerProof(); err == nil {
		t.Fatal("owner-recovery proof survived replacement of its parent UID")
	}
	pageObject.SetUID(types.UID("document-uid"))
	if _, err := dyn.Resource(pageGVR).Update(t.Context(), pageObject, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	logicalClusterGVR := schema.GroupVersionResource{Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters"}
	logicalCluster, err := dyn.Resource(logicalClusterGVR).Get(t.Context(), "cluster", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(logicalCluster.Object, "root:railgrid:tenants:org:replacement", "metadata", "annotations", "kcp.io/path"); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(logicalClusterGVR).Update(t.Context(), logicalCluster, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := verifyLatestOwnerProof(); err == nil {
		t.Fatal("owner-recovery proof survived a change to its tenant workspace")
	}
	if err := unstructured.SetNestedField(logicalCluster.Object, "root:railgrid:tenants:org:ws", "metadata", "annotations", "kcp.io/path"); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(logicalClusterGVR).Update(t.Context(), logicalCluster, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/ordinary-page/page-owner-recovery"},
		{http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted/recover-page-owner"},
		{http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documentlibraries/document-restricted-123/recover-page-owner"},
		{http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/page-owner-recovery/extra"},
		{http.MethodPost, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/page-owner-recovery?component=preview"},
		{http.MethodGet, "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/recover-page-owner"},
	} {
		status, ownerProof, _, _ := forwardWithMethod(tc.method, tc.path, recoveryBody, false)
		if status != http.StatusNoContent || ownerProof != "" {
			t.Errorf("unexpected owner-recovery proof for %s %s: status=%d proof=%t", tc.method, tc.path, status, ownerProof != "")
		}
	}

	for _, verb := range []string{"page-owner-recovery", "recover-page-owner"} {
		current, ok := registry.Get("documents")
		if !ok {
			t.Fatal("registered Documents provider disappeared")
		}
		modifiedExport := *current.Export
		modifiedExport.Resources = append([]providersapi.ProviderExportResource(nil), current.Export.Resources...)
		for index := range modifiedExport.Resources {
			if modifiedExport.Resources[index].Name != "documents" {
				continue
			}
			verbs := append([]providersapi.ProviderVerb(nil), modifiedExport.Resources[index].Verbs...)
			modifiedExport.Resources[index].Verbs = verbs[:0]
			for _, declared := range verbs {
				if declared.Name != verb {
					modifiedExport.Resources[index].Verbs = append(modifiedExport.Resources[index].Verbs, declared)
				}
			}
		}
		current.Export = &modifiedExport
		registry.Upsert(current)
		path := "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documents/document-restricted-123/" + verb
		status, ownerProof, _, _ := forward(path, recoveryBody, false)
		if status != http.StatusNoContent || ownerProof != "" {
			t.Errorf("proof issued for undeclared Documents action %s: status=%d proof=%t", verb, status, ownerProof != "")
		}
		registry.Upsert(replacement)
	}

	searchBody := `{"input":{"query":"restricted"}}`
	path := "/clusters/tenant1/apis/documents.railgrid.ai/v1alpha1/documentlibraries/documents/search"
	status, proof, forwarded, hint = forward(path, searchBody, false)
	if status != http.StatusNoContent || proof != "" || forwarded != searchBody || hint != "" {
		t.Fatalf("unrequested discovery should preserve ordinary flow: status=%d proof=%q body=%q hint=%q", status, proof, forwarded, hint)
	}
	status, proof, forwarded, hint = forward(path, searchBody, true)
	if status != http.StatusNoContent || proof == "" || forwarded != searchBody || hint != "" {
		t.Fatalf("opted-in discovery proof failed: status=%d proof=%t bodyPreserved=%v hint=%q", status, proof != "", forwarded == searchBody, hint)
	}
	discovery := httptest.NewRequest(http.MethodGet, "/api/providers/documents/page-access-context", nil)
	discovery.Header.Set("Authorization", "Bearer "+providerToken)
	discovery.Header.Set(actionproof.Header, proof)
	claims, err = bridge.verifier().VerifyDocumentsPageAccessContext(t.Context(), discovery)
	if err != nil || claims.Resource != "documentlibraries" || claims.Verb != "search" || claims.ParentName != "documents" || claims.ParentUID != "library-uid" || claims.Grant != nil {
		t.Fatalf("incorrect discovery action proof: %+v, %v", claims, err)
	}
}
