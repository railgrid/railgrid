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

package toolconnection

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func TestEvaluateBasicAndHeaders(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gh", Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}},
			Data:       map[string][]byte{"token": []byte("ghp"), "header-x-key": []byte("secret-val"), "header-nl": []byte("secret-with-nl\n"), "header-bad": []byte("bad\r\nX-Inject: 1")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "empty", Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}},
			Data:       map[string][]byte{"token": []byte(" ")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "user-sec", Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner, aiv1alpha1.LabelOAuthScope: string(aiv1alpha1.ToolConnectionOAuthScopeUser)}},
			Data:       map[string][]byte{"token": []byte("alice-tok")},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default", Name: "mp-key",
				Labels:          map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
				OwnerReferences: []metav1.OwnerReference{{Kind: "ModelProvider", Name: "openai", UID: "mp-uid"}},
			},
			Data: map[string][]byte{"apiKey": []byte("sk-mp")},
		},
	).Build()
	ref := func(name string) *aiv1alpha1.LocalObjectReference {
		return &aiv1alpha1.LocalObjectReference{Name: name}
	}
	bearer := func(key string) aiv1alpha1.ToolConnectionAuthSpec {
		var b *aiv1alpha1.ToolConnectionBearerAuth
		if key != "" {
			b = &aiv1alpha1.ToolConnectionBearerAuth{SecretKey: key}
		}
		return aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthBearer, Bearer: b}
	}
	none := aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthNone}

	r := &Reconciler{}
	for name, tc := range map[string]struct {
		spec aiv1alpha1.ToolConnectionSpec
		want string
	}{
		"open mcp":        {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none}, ""},
		"mcp without url": {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionMCP, Auth: none}, aiv1alpha1.ReasonInvalidSpec},
		"github bearer":   {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionGitHub, Auth: bearer(""), SecretRef: ref("gh")}, ""},
		"github none":     {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionGitHub, Auth: none}, aiv1alpha1.ReasonInvalidSpec},
		"missing secret":  {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionWebSearch, Auth: bearer(""), SecretRef: ref("nope")}, aiv1alpha1.ReasonSecretUnresolved},
		"empty entry":     {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionWebSearch, Auth: bearer(""), SecretRef: ref("empty")}, aiv1alpha1.ReasonSecretIncomplete},
		"other entry":     {aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionHTTP, URL: "https://api.example", Auth: bearer("apiKey"), SecretRef: ref("gh")}, aiv1alpha1.ReasonSecretIncomplete},
		"forbidden header": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers: []aiv1alpha1.ToolConnectionHeader{{Name: "Cookie", Value: "a=b"}},
			},
			aiv1alpha1.ReasonInvalidSpec,
		},
		"header secret ok": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "X-API-Key", SecretKey: "header-x-key"}},
				SecretRef: ref("gh"),
			},
			"",
		},
		"header secret missing": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "X-API-Key", SecretKey: "missing"}},
				SecretRef: ref("gh"),
			},
			aiv1alpha1.ReasonHeaderSecretMissing,
		},
		"authorization header on bearer": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionHTTP, URL: "https://api.example", Auth: bearer(""),
				SecretRef: ref("gh"),
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "authorization", Value: "Basic foo"}},
			},
			aiv1alpha1.ReasonInvalidSpec,
		},
		"duplicate case-insensitive header": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers: []aiv1alpha1.ToolConnectionHeader{{Name: "X-Tenant", Value: "a"}, {Name: "x-tenant", Value: "b"}},
			},
			aiv1alpha1.ReasonInvalidSpec,
		},
		"header crlf injection": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "X-Key", SecretKey: "header-bad"}},
				SecretRef: ref("gh"),
			},
			aiv1alpha1.ReasonInvalidSpec,
		},
		"header secret trailing newline ok": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionMCP, URL: "https://mcp.example", Auth: none,
				Headers:   []aiv1alpha1.ToolConnectionHeader{{Name: "X-API-Key", SecretKey: "header-nl"}},
				SecretRef: ref("gh"),
			},
			"",
		},
		"reject user oauth secret ref": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionHTTP, URL: "https://api.example", Auth: bearer(""),
				SecretRef: ref("user-sec"),
			},
			aiv1alpha1.ReasonSecretUnresolved,
		},
		"reject modelprovider owned secret ref": {
			aiv1alpha1.ToolConnectionSpec{
				Type: aiv1alpha1.ToolConnectionHTTP, URL: "https://api.example", Auth: bearer("apiKey"),
				SecretRef: ref("mp-key"),
			},
			aiv1alpha1.ReasonSecretUnresolved,
		},
	} {
		out, err := r.evaluateAndRefresh(context.Background(), c, &aiv1alpha1.ToolConnection{Spec: tc.spec})
		if err != nil || out.reason != tc.want {
			t.Errorf("%s: evaluate = %q, %v, want %q", name, out.reason, err, tc.want)
		}
	}
}

func TestReconcileOAuthRefreshAndRequeue(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "linear-ws",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:        []byte("old-tok"),
			aiv1alpha1.SecretKeyRefreshToken: []byte("old-ref"),
			aiv1alpha1.SecretKeyExpiry:       []byte(now.Add(5 * time.Minute).Format(time.RFC3339)),
		},
	}
	tc := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "linear", Generation: 1},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  "https://mcp.linear.app/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeWorkspace,
					AuthorizationEndpoint: "https://auth.linear.app/authorize",
					TokenEndpoint:         "https://auth.linear.app/token",
					ClientID:              "cid-1",
				},
			},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: "linear-ws"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).
		WithStatusSubresource(&aiv1alpha1.ToolConnection{}).
		WithObjects(tc, sec).Build()

	r := &Reconciler{
		Now: func() time.Time { return now },
		Refresh: func(_ context.Context, req mcpconnect.RefreshRequest) (mcpconnect.TokenResponse, error) {
			if req.RefreshToken != "old-ref" || req.Resource != "https://mcp.linear.app/mcp" {
				return mcpconnect.TokenResponse{}, errors.New("unexpected refresh request")
			}
			return mcpconnect.TokenResponse{
				AccessToken:  "new-tok",
				RefreshToken: "new-ref",
				Expiry:       now.Add(1 * time.Hour),
			}, nil
		},
	}

	res, err := r.reconcileConnection(context.Background(), c, tc)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter != 50*time.Minute {
		t.Fatalf("expected RequeueAfter=50m, got %v", res.RequeueAfter)
	}
	cond := apimeta.FindStatusCondition(tc.Status.Conditions, aiv1alpha1.ConditionReady)
	if cond == nil || cond.Status != metav1.ConditionTrue || !tc.Status.OAuthAuthorized {
		t.Fatalf("expected Ready & OAuthAuthorized, got cond=%v status=%+v", cond, tc.Status)
	}
	var updated corev1.Secret
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "linear-ws"}, &updated)
	if string(updated.Data[aiv1alpha1.SecretKeyToken]) != "new-tok" || string(updated.Data[aiv1alpha1.SecretKeyRefreshToken]) != "new-ref" {
		t.Fatalf("secret not updated with rotated tokens: %+v", updated.Data)
	}
}

func TestReconcileUserScopedOAuthCountsAndPermanentFailure(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	bobSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      aiv1alpha1.UserOAuthSecretName("gcal", "bob"),
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: "gcal",
				aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
			},
			Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "bob"},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:  []byte("bob-tok"),
			aiv1alpha1.SecretKeyExpiry: []byte(now.Add(40 * time.Minute).Format(time.RFC3339)),
		},
	}
	aliceSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      aiv1alpha1.UserOAuthSecretName("gcal", "alice"),
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: "gcal",
				aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
			},
			Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "alice"},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:        []byte("alice-old"),
			aiv1alpha1.SecretKeyRefreshToken: []byte("alice-revoked"),
			aiv1alpha1.SecretKeyExpiry:       []byte(now.Add(2 * time.Minute).Format(time.RFC3339)),
		},
	}
	tc := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "gcal", Generation: 1},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  "https://gcal.example/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeUser,
					AuthorizationEndpoint: "https://accounts.example/auth",
					TokenEndpoint:         "https://accounts.example/token",
					ClientID:              "cid",
				},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).
		WithStatusSubresource(&aiv1alpha1.ToolConnection{}).
		WithObjects(tc, bobSec, aliceSec).Build()

	calls := 0
	r := &Reconciler{
		Now: func() time.Time { return now },
		Refresh: func(_ context.Context, _ mcpconnect.RefreshRequest) (mcpconnect.TokenResponse, error) {
			calls++
			return mcpconnect.TokenResponse{}, &mcpconnect.PermanentError{Code: "invalid_grant", Message: "revoked"}
		},
	}

	res, err := r.reconcileConnection(context.Background(), c, tc)
	if err != nil {
		t.Fatal(err)
	}
	if tc.Status.AuthorizedUsers != 1 || !tc.Status.OAuthAuthorized || res.RequeueAfter != 30*time.Minute {
		t.Fatalf("status=%+v requeue=%v", tc.Status, res.RequeueAfter)
	}
	if calls != 1 {
		t.Fatalf("expected 1 refresh call, got %d", calls)
	}
	if _, err := r.reconcileConnection(context.Background(), c, tc); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("permanent error should not hot-loop, got %d calls", calls)
	}
}

func TestShortLivedOAuthNoLoopAndNonRefreshableRequeue(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "short-ws",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:        []byte("tok-0"),
			aiv1alpha1.SecretKeyRefreshToken: []byte("ref-0"),
			aiv1alpha1.SecretKeyExpiry:       []byte(now.Add(5 * time.Minute).Format(time.RFC3339)),
		},
	}
	tc := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "short", Generation: 1},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  "https://mcp.example/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeWorkspace,
					AuthorizationEndpoint: "https://auth.example/authorize",
					TokenEndpoint:         "https://auth.example/token",
					ClientID:              "cid-1",
				},
			},
			SecretRef: &aiv1alpha1.LocalObjectReference{Name: "short-ws"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).
		WithStatusSubresource(&aiv1alpha1.ToolConnection{}).
		WithObjects(tc, sec).Build()

	refreshCount := 0
	r := &Reconciler{
		Now: func() time.Time { return now },
		Refresh: func(_ context.Context, _ mcpconnect.RefreshRequest) (mcpconnect.TokenResponse, error) {
			refreshCount++
			return mcpconnect.TokenResponse{
				AccessToken:  "tok-1",
				RefreshToken: "ref-1",
				Expiry:       now.Add(3 * time.Minute), // <= RefreshLead (10m)
			}, nil
		},
	}

	res, err := r.reconcileConnection(context.Background(), c, tc)
	if err != nil {
		t.Fatal(err)
	}
	if refreshCount != 1 || res.RequeueAfter != 2*time.Minute {
		t.Fatalf("first reconcile: refreshCount=%d requeue=%v (want 1, 2m)", refreshCount, res.RequeueAfter)
	}
	// Immediate watch-triggered re-reconcile at the same timestamp must NOT refresh again.
	res, err = r.reconcileConnection(context.Background(), c, tc)
	if err != nil {
		t.Fatal(err)
	}
	if refreshCount != 1 || res.RequeueAfter != 2*time.Minute {
		t.Fatalf("second reconcile must not loop: refreshCount=%d requeue=%v", refreshCount, res.RequeueAfter)
	}

	// Non-refreshable token inside RefreshLead must schedule requeue past expiry and mark TokenExpired afterwards.
	noRefSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      "noref-ws",
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:  []byte("tok-once"),
			aiv1alpha1.SecretKeyExpiry: []byte(now.Add(5 * time.Minute).Format(time.RFC3339)),
		},
	}
	noRefTC := tc.DeepCopy()
	noRefTC.Name = "noref"
	noRefTC.Spec.SecretRef.Name = "noref-ws"
	c2 := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).
		WithStatusSubresource(&aiv1alpha1.ToolConnection{}).
		WithObjects(noRefTC, noRefSec).Build()

	res, err = r.reconcileConnection(context.Background(), c2, noRefTC)
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter <= 5*time.Minute || !noRefTC.Status.OAuthAuthorized {
		t.Fatalf("expected RequeueAfter > 5m and OAuthAuthorized=true before expiry, got requeue=%v status=%+v", res.RequeueAfter, noRefTC.Status)
	}
	now = now.Add(6 * time.Minute)
	if _, err := r.reconcileConnection(context.Background(), c2, noRefTC); err != nil {
		t.Fatal(err)
	}
	cond := apimeta.FindStatusCondition(noRefTC.Status.Conditions, aiv1alpha1.ConditionReady)
	if cond == nil || cond.Reason != aiv1alpha1.ReasonTokenExpired || noRefTC.Status.OAuthAuthorized {
		t.Fatalf("expected TokenExpired after expiry, got cond=%v status=%+v", cond, noRefTC.Status)
	}
}

func TestReconcileLongNameUserOAuth(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	longName := "mcp-" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: aiv1alpha1.SecretNamespace,
			Name:      aiv1alpha1.UserOAuthSecretName(longName, "alice"),
			Labels: map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: aiv1alpha1.ToolConnectionLabelValue(longName),
				aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
			},
			Annotations: map[string]string{
				aiv1alpha1.AnnotationToolConnection: longName,
				aiv1alpha1.AnnotationOAuthActor:     "alice",
			},
		},
		Data: map[string][]byte{
			aiv1alpha1.SecretKeyToken:  []byte("long-tok"),
			aiv1alpha1.SecretKeyExpiry: []byte(now.Add(45 * time.Minute).Format(time.RFC3339)),
		},
	}
	tc := &aiv1alpha1.ToolConnection{
		ObjectMeta: metav1.ObjectMeta{Name: longName, Generation: 1},
		Spec: aiv1alpha1.ToolConnectionSpec{
			Type: aiv1alpha1.ToolConnectionMCP,
			URL:  "https://mcp.example/mcp",
			Auth: aiv1alpha1.ToolConnectionAuthSpec{
				Mode: aiv1alpha1.ToolConnectionAuthOAuth,
				OAuth: &aiv1alpha1.ToolConnectionOAuthAuth{
					Scope:                 aiv1alpha1.ToolConnectionOAuthScopeUser,
					AuthorizationEndpoint: "https://auth.example/authorize",
					TokenEndpoint:         "https://auth.example/token",
					ClientID:              "cid",
				},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).
		WithStatusSubresource(&aiv1alpha1.ToolConnection{}).
		WithObjects(tc, sec).Build()
	r := &Reconciler{Now: func() time.Time { return now }}
	res, err := r.reconcileConnection(context.Background(), c, tc)
	if err != nil {
		t.Fatal(err)
	}
	if tc.Status.AuthorizedUsers != 1 || !tc.Status.OAuthAuthorized || res.RequeueAfter != 35*time.Minute {
		t.Fatalf("long name reconcile failed: status=%+v requeue=%v", tc.Status, res.RequeueAfter)
	}
}
