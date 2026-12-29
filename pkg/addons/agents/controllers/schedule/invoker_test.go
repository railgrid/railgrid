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

package schedule

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

type testClusters struct {
	ws cluster.Cluster
}

func (t testClusters) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return t.ws, nil
}

type testCluster struct {
	cluster.Cluster
	cfg *rest.Config
	hc  *http.Client
}

func (c testCluster) GetConfig() *rest.Config     { return c.cfg }
func (c testCluster) GetHTTPClient() *http.Client { return c.hc }

func TestKCPVerbInvokerMintsScopedTokenAndCallsWorkspaceVerb(t *testing.T) {
	var tokenReqSeen atomic.Bool
	var gotVerbPath, gotAuth, gotIdempotency, gotContentType string
	var gotBody map[string]any

	// Fake kcp front door + export virtual workspace serving TokenRequest and verb POST.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/export/api/v1/namespaces/default/serviceaccounts/schedule-sync-abc/token":
			tokenReqSeen.Store(true)
			if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Errorf("TokenRequest Content-Type = %q, want JSON", ct)
			}
			var tr authenticationv1.TokenRequest
			if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
				t.Errorf("decoding TokenRequest: %v", err)
			}
			if tr.Spec.ExpirationSeconds == nil || *tr.Spec.ExpirationSeconds != int64(workloadidentity.TokenTTL/time.Second) {
				t.Errorf("ExpirationSeconds = %v, want %d", tr.Spec.ExpirationSeconds, int64(workloadidentity.TokenTTL/time.Second))
			}
			tr.Status = authenticationv1.TokenRequestStatus{
				Token:               "scoped-sa-jwt-token",
				ExpirationTimestamp: metav1.NewTime(time.Now().Add(workloadidentity.TokenTTL)),
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(&tr)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/clusters/"):
			gotVerbPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotIdempotency = r.Header.Get("Idempotency-Key")
			gotContentType = r.Header.Get("Content-Type")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"result":{"synced":42}}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// The add-on's kubeconfig carries a privileged credential AND points at its own
	// workspace (/clusters/addon-ws). NewKCPVerbInvoker must strip the credential
	// via rest.AnonymousClientConfig and strip /clusters/... from the base URL.
	kcpCfg := &rest.Config{
		Host:        srv.URL + "/clusters/addon-ws",
		BearerToken: "never-leak-admin-or-addon-token",
	}
	wsCfg := &rest.Config{
		Host:        srv.URL + "/export",
		BearerToken: "addon-export-token",
	}
	inv, err := NewKCPVerbInvoker(testClusters{ws: testCluster{cfg: wsCfg, hc: srv.Client()}}, kcpCfg)
	if err != nil {
		t.Fatalf("NewKCPVerbInvoker: %v", err)
	}

	res, err := inv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "ws-team-1",
		FireID:         "crm-sync-1796461290",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "schedule-sync-abc"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group:    "crm.acme.io",
			Resource: "syncjobs",
			Name:     "nightly",
			Verb:     "sync",
			Input:    &apiextensionsv1.JSON{Raw: []byte(`{"dryRun":false,"limit":50}`)},
		},
	})
	if err != nil {
		t.Fatalf("Invoke failed: %v (res=%+v)", err, res)
	}
	if !tokenReqSeen.Load() {
		t.Fatal("expected TokenRequest to be sent for scoped ServiceAccount")
	}
	if res.StatusCode != http.StatusOK || res.Retryable {
		t.Errorf("res = %+v, want 200 non-retryable", res)
	}
	wantPath := "/clusters/ws-team-1/apis/crm.acme.io/v1alpha1/syncjobs/nightly/sync"
	if gotVerbPath != wantPath {
		t.Errorf("verb path = %q, want %q", gotVerbPath, wantPath)
	}
	if gotAuth != "Bearer scoped-sa-jwt-token" {
		t.Errorf("Authorization = %q, want Bearer scoped-sa-jwt-token (must never send kubeconfig credential)", gotAuth)
	}
	if gotIdempotency != "crm-sync-1796461290" {
		t.Errorf("Idempotency-Key = %q, want crm-sync-1796461290", gotIdempotency)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	inputMap, ok := gotBody["input"].(map[string]any)
	if !ok || inputMap["dryRun"] != false || inputMap["limit"] != float64(50) {
		t.Errorf("body = %+v, want {\"input\":{\"dryRun\":false,\"limit\":50}}", gotBody)
	}
}

func TestKCPVerbInvokerDefaultEmptyInputAndErrorClassification(t *testing.T) {
	cases := map[string]struct {
		status        int
		body          string
		wantRetryable bool
		wantErrorCode string
		wantErr       bool
	}{
		"200 empty body": {
			status:  http.StatusOK,
			body:    "",
			wantErr: false,
		},
		"403 kcp RBAC Status": {
			status:        http.StatusForbidden,
			body:          `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"syncjobs/sync is forbidden","reason":"Forbidden","code":403}`,
			wantRetryable: false,
			wantErrorCode: "Forbidden",
			wantErr:       true,
		},
		"403 verb envelope with retryable true still non-retryable": {
			status:        http.StatusForbidden,
			body:          `{"error":{"code":"forbidden","message":"denied","retryable":true}}`,
			wantRetryable: false,
			wantErrorCode: "forbidden",
			wantErr:       true,
		},
		"400 verb envelope permanent": {
			status:        http.StatusBadRequest,
			body:          `{"error":{"code":"invalid_input","message":"bad cursor","retryable":false}}`,
			wantRetryable: false,
			wantErrorCode: "invalid_input",
			wantErr:       true,
		},
		"409 verb envelope retryable true": {
			status:        http.StatusConflict,
			body:          `{"error":{"code":"busy","message":"already running","retryable":true}}`,
			wantRetryable: true,
			wantErrorCode: "busy",
			wantErr:       true,
		},
		"409 verb envelope non-retryable": {
			status:        http.StatusConflict,
			body:          `{"error":{"code":"conflict","message":"immutable","retryable":false}}`,
			wantRetryable: false,
			wantErrorCode: "conflict",
			wantErr:       true,
		},
		"503 server error retryable": {
			status:        http.StatusServiceUnavailable,
			body:          `{"error":{"code":"unavailable","message":"try again"}}`,
			wantRetryable: true,
			wantErrorCode: "unavailable",
			wantErr:       true,
		},
		"429 rate limited retryable": {
			status:        http.StatusTooManyRequests,
			body:          `{"kind":"Status","status":"Failure","reason":"TooManyRequests","message":"slow down"}`,
			wantRetryable: true,
			wantErrorCode: "TooManyRequests",
			wantErr:       true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var gotBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				gotBody = string(b)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			inv, err := NewKCPVerbInvoker(nil, &rest.Config{Host: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			inv.MintToken = func(context.Context, string, string, string) (string, error) {
				return "sa-token", nil
			}

			res, err := inv.Invoke(context.Background(), VerbInvokeRequest{
				Cluster:        "ws-1",
				FireID:         "fire-1",
				ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "worker"},
				Target: agentsv1alpha1.ScheduleAddonVerbTarget{
					Group: "crm.acme.io", Version: "v1beta1", Resource: "syncjobs", Name: "nightly", Verb: "sync",
				},
			})
			if gotBody != `{"input":{}}` {
				t.Errorf("default body = %q, want {\"input\":{}}", gotBody)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v (res=%+v)", err, tc.wantErr, res)
			}
			if res.StatusCode != tc.status {
				t.Errorf("StatusCode = %d, want %d", res.StatusCode, tc.status)
			}
			if res.Retryable != tc.wantRetryable {
				t.Errorf("Retryable = %v, want %v", res.Retryable, tc.wantRetryable)
			}
			if tc.wantErrorCode != "" && res.ErrorCode != tc.wantErrorCode {
				t.Errorf("ErrorCode = %q, want %q", res.ErrorCode, tc.wantErrorCode)
			}
		})
	}
}

func TestKCPVerbInvokerTimeoutIsRetryableAndPathTraversalBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	inv, err := NewKCPVerbInvoker(nil, &rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	inv.Timeout = 30 * time.Millisecond
	inv.MintToken = func(context.Context, string, string, string) (string, error) {
		return "sa-token", nil
	}

	res, err := inv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "ws-1",
		FireID:         "fire-timeout",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "worker"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
		},
	})
	if err == nil || !res.Retryable {
		t.Fatalf("timeout should fail retryably: res=%+v err=%v", res, err)
	}

	// Defense-in-depth: path traversal rejected before any HTTP call.
	res, err = inv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "../other-ws",
		FireID:         "fire-bad",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "worker"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
		},
	})
	if err == nil || res.Retryable || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("path traversal cluster should fail non-retryably with 400: res=%+v err=%v", res, err)
	}
}

func TestKCPVerbInvokerMissingServiceAccountTokenRequestIsPermanent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(&metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure,
			Reason:   metav1.StatusReasonNotFound,
			Code:     http.StatusNotFound,
			Message:  `serviceaccounts "ghost" not found`,
		})
	}))
	defer srv.Close()

	kcpCfg := &rest.Config{Host: srv.URL}
	wsCfg := &rest.Config{Host: srv.URL}
	inv, err := NewKCPVerbInvoker(testClusters{ws: testCluster{cfg: wsCfg, hc: srv.Client()}}, kcpCfg)
	if err != nil {
		t.Fatal(err)
	}

	res, err := inv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "ws-1",
		FireID:         "fire-missing-sa",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "ghost"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
		},
	})
	if err == nil || res.Retryable || res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing SA TokenRequest should fail non-retryably with 404: res=%+v err=%v", res, err)
	}
}

func TestKCPVerbInvokerStripsServicesPathAndRedactsTransportURL(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Kubeconfig pointing at a kcp /services/... virtual workspace URL must be
	// stripped down to the front-door origin before appending /clusters/<ws>/apis/...
	inv, err := NewKCPVerbInvoker(nil, &rest.Config{
		Host: srv.URL + "/services/apiexport/root:addons/agents/clusters/addon-ws",
	})
	if err != nil {
		t.Fatalf("NewKCPVerbInvoker: %v", err)
	}
	inv.MintToken = func(context.Context, string, string, string) (string, error) {
		return "sa-token", nil
	}

	res, err := inv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "ws-team",
		FireID:         "fire-services",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "worker"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
		},
	})
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("Invoke failed: res=%+v err=%v", res, err)
	}
	wantPath := "/clusters/ws-team/apis/crm.acme.io/v1alpha1/syncjobs/nightly/sync"
	if gotPath != wantPath {
		t.Errorf("verb path = %q, want %q", gotPath, wantPath)
	}

	// Transport errors must redact full URLs and internal kcp host from res.Message.
	release := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(release)
		slowSrv.Close()
	}()
	slowInv, err := NewKCPVerbInvoker(nil, &rest.Config{Host: slowSrv.URL + "/clusters/internal"})
	if err != nil {
		t.Fatal(err)
	}
	slowInv.Timeout = 20 * time.Millisecond
	slowInv.MintToken = func(context.Context, string, string, string) (string, error) {
		return "sa-token", nil
	}
	res, err = slowInv.Invoke(context.Background(), VerbInvokeRequest{
		Cluster:        "ws-team",
		FireID:         "fire-redact",
		ServiceAccount: agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "worker"},
		Target: agentsv1alpha1.ScheduleAddonVerbTarget{
			Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
		},
	})
	if err == nil || !res.Retryable {
		t.Fatalf("timeout should be retryable error: res=%+v err=%v", res, err)
	}
	if strings.Contains(res.Message, slowSrv.URL) || strings.Contains(res.Message, "/clusters/") {
		t.Errorf("res.Message leaked internal kcp URL: %q", res.Message)
	}
	if strings.Contains(err.Error(), "/clusters/") {
		t.Errorf("returned error leaked full URL path: %q", err.Error())
	}
}
