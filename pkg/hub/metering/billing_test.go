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

package metering

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/klog/v2"
)

// deployment stands in for the metering controller's /billing/ routes.
type deployment struct {
	t        *testing.T
	token    string
	enabled  bool
	emptyURL bool // answer the hosted-page routes with {"url":""}
	requests []map[string]string
	webhooks []string
}

func (d *deployment) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/billing/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+d.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !d.enabled {
			http.Error(w, "billing API disabled", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"enabled": true, "provider": "stripe", "livemode": false, "defaultPlan": "free"})
	})
	mux.HandleFunc("/billing/checkout", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+d.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.requests = append(d.requests, body)
		if body["plan"] == "free" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": `plan "free" is not sold`})
			return
		}
		if body["plan"] == "boom" {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "pq: connection to /var/run/postgresql refused"})
			return
		}
		if body["plan"] == "proxied" {
			// Something in front of metering answered, not the deployment.
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<html><body><h1>403 Forbidden</h1><p>internal-ingress-7f: policy secret-policy-name denied</p></body></html>"))
			return
		}
		if body["plan"] == "redirected" {
			// A 3xx the client does not follow (no Location) comes back as is.
			w.WriteHeader(http.StatusMultipleChoices)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "choose a region"})
			return
		}
		if body["plan"] == "verbose" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "plan is not sold: " + strings.Repeat("x", 2000)})
			return
		}
		if d.emptyURL {
			_ = json.NewEncoder(w).Encode(map[string]string{"url": ""})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "https://checkout.stripe.com/c/pay/cs_1"})
	})
	mux.HandleFunc("/billing/portal", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+d.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.requests = append(d.requests, body)
		if d.emptyURL {
			_ = json.NewEncoder(w).Encode(map[string]string{"url": ""})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "https://billing.stripe.com/p/session/ps_1"})
	})
	mux.HandleFunc("/billing/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.webhooks = append(d.webhooks, r.Header.Get("Stripe-Signature")+" "+string(body))
		_ = json.NewEncoder(w).Encode(map[string]any{"received": true, "account": "org-1"})
	})
	return mux
}

// discovered is an Installed with a token, which installed(true) lacks.
type discovered Endpoints

func (d discovered) Current(context.Context) (Endpoints, bool) { return Endpoints(d), true }

// installed is an Installed without a token.
type installed bool

func (i installed) Current(context.Context) (Endpoints, bool) {
	return Endpoints{PortalURL: "http://metering"}, bool(i)
}

func newBillingFixture(t *testing.T, enabled bool, objects ...runtime.Object) (*Billing, *deployment) {
	t.Helper()
	dep := &deployment{t: t, token: "tok", enabled: enabled}
	srv := httptest.NewServer(dep.handler())
	t.Cleanup(srv.Close)
	store := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrPlans: "PlanList", gvrEntitlements: "EntitlementList",
	}, objects...)
	return NewBilling(discovered{PortalURL: srv.URL, token: "tok"}, store, klog.Background()), dep
}

func planObj(name, display, price string, limits ...map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	u.SetKind("Plan")
	u.SetName(name)
	spec := map[string]any{"displayName": display}
	if price != "" {
		spec["subscription"] = map[string]any{"priceID": price}
	}
	rows := make([]any, 0, len(limits))
	for _, l := range limits {
		rows = append(rows, l)
	}
	spec["limits"] = rows
	_ = unstructured.SetNestedMap(u.Object, spec, "spec")
	return u
}

func TestSummaryComposesTheOrganizationsBilling(t *testing.T) {
	ent := &unstructured.Unstructured{}
	ent.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	ent.SetKind("Entitlement")
	ent.SetName("org-1")
	_ = unstructured.SetNestedMap(ent.Object, map[string]any{"account": "org-1", "plan": "team"}, "spec")
	_ = unstructured.SetNestedField(ent.Object, map[string]any{
		"effectiveLimits": []any{map[string]any{"meter": "workspaces", "shape": "Level", "enforce": "Hard", "max": "25"}},
		"usage":           map[string]any{"workspaces": "3"},
		"window":          map[string]any{"start": "2026-11-01T00:00:00Z", "end": "2026-11-01T00:01:00Z"},
		"billing":         map[string]any{"entitledPlan": "team", "status": "active", "currentPeriodEnd": "2026-12-01T00:00:00Z", "cancelAtPeriodEnd": true},
		"conditions":      []any{map[string]any{"type": "OverHardLimit", "status": "False"}, map[string]any{"type": "OverSoftLimit", "status": "True"}},
	}, "status")
	b, _ := newBillingFixture(t, true,
		planObj("free", "Free", "", map[string]any{"meter": "workspaces", "enforce": "Hard", "max": "1"}),
		planObj("team", "Team", "price_team", map[string]any{"meter": "workspaces", "enforce": "Hard", "max": "25"}),
		ent,
	)
	got, err := b.Summary(context.Background(), "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Installed || !got.Enabled || got.Livemode || got.DefaultPlan != "free" {
		t.Fatalf("status: %+v", got)
	}
	if got.Plan != "team" || got.PlanDisplayName != "Team" {
		t.Fatalf("plan: %+v", got)
	}
	if len(got.Limits) != 1 || got.Limits[0].Meter != "workspaces" || got.Limits[0].Max != "25" || got.Usage["workspaces"] != "3" || got.Window == nil || got.Window.End == "" {
		t.Fatalf("limits/usage: %+v", got)
	}
	if !got.OverSoftLimit || got.OverHardLimit {
		t.Fatalf("conditions: %+v", got)
	}
	if got.Subscription == nil || got.Subscription.Status != "active" || !got.Subscription.CancelAtPeriodEnd || got.Subscription.CurrentPeriodEnd == "" {
		t.Fatalf("subscription: %+v", got.Subscription)
	}
	if len(got.Plans) != 2 || got.Plans[0].Name != "free" || got.Plans[0].Sellable || got.Plans[1].Name != "team" || !got.Plans[1].Sellable || !got.Plans[1].Current || got.Plans[0].Current {
		t.Fatalf("plans: %+v", got.Plans)
	}

	// No entitlement yet: the default plan, nothing used.
	got, err = b.Summary(context.Background(), "org-new")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "free" || !got.Plans[0].Current || len(got.Limits) != 0 || got.Subscription != nil {
		t.Fatalf("new organization: %+v", got)
	}
}

func TestSummaryWithoutBillingOrMetering(t *testing.T) {
	b, _ := newBillingFixture(t, false, planObj("free", "Free", ""))
	got, err := b.Summary(context.Background(), "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Installed || got.Enabled || len(got.Plans) != 1 {
		t.Fatalf("billing off: %+v", got)
	}

	b.discovery = installed(false)
	got, err = b.Summary(context.Background(), "org-1")
	if err != nil || got.Installed || got.Enabled || got.Plans == nil || got.Limits == nil || got.Usage == nil {
		t.Fatalf("not installed: %+v %v", got, err)
	}
}

func TestSummaryRetainsOnlyCurrentArchivedPlanAsUnavailable(t *testing.T) {
	current := planObj("legacy-current", "Legacy current", "price_legacy")
	current.SetAnnotations(map[string]string{PlanArchivedAnnotation: "true"})
	old := planObj("legacy-old", "Legacy old", "price_old")
	old.SetAnnotations(map[string]string{PlanArchivedAnnotation: "true"})
	b, _ := newBillingFixture(t, true, planObj("free", "Free", ""), current, old, entitlement("org-1", "legacy-current"))

	got, err := b.Summary(context.Background(), "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "legacy-current" || got.PlanDisplayName != "Legacy current" {
		t.Fatalf("archived current assignment was lost: %+v", got)
	}
	if len(got.Plans) != 2 || got.Plans[0].Name != "free" || got.Plans[1].Name != "legacy-current" || !got.Plans[1].Current || got.Plans[1].Sellable {
		t.Fatalf("billing offers = %+v; want active free and current archived non-sellable plan", got.Plans)
	}
}

func TestSummaryPreservesDeclaredOverridesEvenWhenEqualToPlan(t *testing.T) {
	limit := map[string]any{"meter": "workspaces", "shape": "Level", "enforce": "Hard", "max": "1"}
	ent := &unstructured.Unstructured{}
	ent.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	ent.SetKind("Entitlement")
	ent.SetName("org-1")
	if err := unstructured.SetNestedMap(ent.Object, map[string]any{
		"account": "org-1", "plan": "free", "overrides": []any{limit},
	}, "spec"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedSlice(ent.Object, []any{limit}, "status", "effectiveLimits"); err != nil {
		t.Fatal(err)
	}
	b, _ := newBillingFixture(t, true, planObj("free", "Free", "", limit), ent)
	got, err := b.Summary(context.Background(), "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Overrides) != 1 || got.Overrides[0].Meter != "workspaces" || got.Overrides[0].Max != "1" || got.Overrides[0].Shape != "Level" || got.Overrides[0].Enforce != "Hard" {
		t.Fatalf("declared override was lost despite matching catalog limit: %+v", got)
	}
	// The wire payload must distinguish a persistent override from an
	// effective allowance, even though all three limits happen to match.
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	var overrides []Limit
	if err := json.Unmarshal(payload["overrides"], &overrides); err != nil || len(overrides) != 1 || overrides[0].Max != "1" {
		t.Fatalf("overrides payload = %s, error = %v", payload["overrides"], err)
	}

	// A new organization has known-empty overrides, rather than an omitted
	// field or null that an older-hub client must treat as unknown.
	got, err = b.Summary(context.Background(), "org-new")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	if string(payload["overrides"]) != "[]" {
		t.Fatalf("new organization overrides payload = %s; want []", payload["overrides"])
	}
}

func TestCheckoutForwardsAndMapsErrors(t *testing.T) {
	b, dep := newBillingFixture(t, true)
	u, err := b.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel")
	if err != nil || u != "https://checkout.stripe.com/c/pay/cs_1" {
		t.Fatalf("checkout: %q %v", u, err)
	}
	if req := dep.requests[0]; req["account"] != "org-1" || req["plan"] != "team" || req["successURL"] != "https://hub/ok" || req["cancelURL"] != "https://hub/cancel" {
		t.Fatalf("forwarded body = %v", req)
	}

	// The deployment's 4xx reaches the caller with its message.
	var be *BillingError
	_, err = b.Checkout(context.Background(), "org-1", "free", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadRequest || !strings.Contains(be.Message, "not sold") {
		t.Fatalf("unsold plan: %v", err)
	}

	// A wrong token is the hub's problem, reported as a gateway error.
	dep.token = "other"
	_, err = b.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadGateway {
		t.Fatalf("bad token: %v", err)
	}

	b.discovery = installed(false)
	_, err = b.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusServiceUnavailable {
		t.Fatalf("not installed: %v", err)
	}
}

func TestCheckoutRejectsArchivedPlanBeforeRelay(t *testing.T) {
	archived := planObj("legacy", "Legacy", "price_legacy")
	archived.SetAnnotations(map[string]string{PlanArchivedAnnotation: "true"})
	b, dep := newBillingFixture(t, true, archived)
	_, err := b.Checkout(context.Background(), "org-1", "legacy", "https://hub/ok", "https://hub/cancel")
	var be *BillingError
	if !errors.As(err, &be) || be.Status != http.StatusConflict || !strings.Contains(be.Message, "archived") {
		t.Fatalf("archived checkout: %v", err)
	}
	if len(dep.requests) != 0 {
		t.Fatalf("archived checkout reached the billing deployment: %v", dep.requests)
	}
}

func TestForwardWebhookRelaysBodyAndSignature(t *testing.T) {
	b, dep := newBillingFixture(t, true)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(`{"id":"evt_1"}`))
	req.Header.Set("Stripe-Signature", "t=1,v1=abc")
	b.ForwardWebhook(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"received":true`) {
		t.Fatalf("relay: %d %s", rec.Code, rec.Body.String())
	}
	if len(dep.webhooks) != 1 || dep.webhooks[0] != `t=1,v1=abc {"id":"evt_1"}` {
		t.Fatalf("deployment saw %v", dep.webhooks)
	}

	b.discovery = installed(false)
	rec = httptest.NewRecorder()
	b.ForwardWebhook(rec, httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader("{}")))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("not installed: %d", rec.Code)
	}
}

// A 2xx without a URL is a bad gateway, not a redirect to "".
func TestCheckoutAndPortalRefuseAnEmptyURL(t *testing.T) {
	b, dep := newBillingFixture(t, true)
	dep.emptyURL = true
	var be *BillingError
	if _, err := b.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel"); !errors.As(err, &be) || be.Status != http.StatusBadGateway {
		t.Fatalf("checkout with an empty url: %v", err)
	}
	if _, err := b.Portal(context.Background(), "org-1", "https://hub/back"); !errors.As(err, &be) || be.Status != http.StatusBadGateway {
		t.Fatalf("portal with an empty url: %v", err)
	}
	dep.emptyURL = false
	if u, err := b.Portal(context.Background(), "org-1", "https://hub/back"); err != nil || u != "https://billing.stripe.com/p/session/ps_1" {
		t.Fatalf("portal: %q %v", u, err)
	}
}

// Only a POST to the webhook path is relayed; the rest of the prefix is not
// served, and everything else is somebody else's.
func TestWithWebhookServesOnlyTheWebhookPath(t *testing.T) {
	b, dep := newBillingFixture(t, true)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := WithWebhook(b, next)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, WebhookPath, http.StatusOK},
		{http.MethodGet, WebhookPath, http.StatusMethodNotAllowed},
		{http.MethodPost, WebhookPathPrefix + "/status", http.StatusNotFound},
		{http.MethodPost, WebhookPath + "/../webhook", http.StatusNotFound},
		{http.MethodPost, "/services/tenancy/apis", http.StatusTeapot},
		{http.MethodPost, WebhookPathPrefix + "-other", http.StatusTeapot},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(`{"id":"evt_1"}`)))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
	if len(dep.webhooks) != 1 {
		t.Errorf("deliveries relayed: %v", dep.webhooks)
	}
}

// What the hub cannot answer for itself stays out of the message a member
// sees: a transport failure comes back as a plain error naming the
// deployment's address, for the route to log, and the deployment's own 5xx
// text is logged here and replaced by a fixed sentence.
func TestTransportAndServerFailuresKeepDetailOutOfTheMessage(t *testing.T) {
	store := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrPlans: "PlanList", gvrEntitlements: "EntitlementList",
	})
	unreachable := NewBilling(discovered{PortalURL: "http://127.0.0.1:1", token: "tok"}, store, klog.Background())
	_, err := unreachable.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel")
	var be *BillingError
	if err == nil || errors.As(err, &be) {
		t.Fatalf("a transport failure must be a plain error for the route to log, got %v", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("the plain error should keep the address for the log: %v", err)
	}

	b, _ := newBillingFixture(t, true)
	_, err = b.Checkout(context.Background(), "org-1", "boom", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadGateway || strings.Contains(be.Message, "postgresql") {
		t.Fatalf("a 5xx from the deployment: %v", err)
	}

	// The deployment's own 4xx answer is meant for the caller and passes.
	_, err = b.Checkout(context.Background(), "org-1", "free", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadRequest || !strings.Contains(be.Message, "not sold") {
		t.Fatalf("a 4xx from the deployment: %v", err)
	}
}

// Only a JSON error from the deployment reaches the caller, capped; a
// non-JSON 4xx (a proxy or an HTML error page in front of metering) is a
// 502 with a fixed message, and its excerpt is bounded for the log.
func TestOnlyTheDeploymentsOwnErrorReachesTheCaller(t *testing.T) {
	b, _ := newBillingFixture(t, true)
	var be *BillingError

	_, err := b.Checkout(context.Background(), "org-1", "proxied", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadGateway || strings.Contains(be.Message, "secret-policy") || strings.Contains(be.Message, "<") {
		t.Fatalf("an HTML 403 from a proxy: %v", err)
	}

	_, err = b.Checkout(context.Background(), "org-1", "verbose", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadRequest || !strings.HasPrefix(be.Message, "plan is not sold") {
		t.Fatalf("a long JSON error: %v", err)
	}
	if n := len([]rune(be.Message)); n > maxAnswerExcerpt+1 {
		t.Fatalf("the deployment's message was not capped: %d characters", n)
	}

	if got := excerpt("  " + strings.Repeat("é", 300) + "  "); len([]rune(got)) != maxAnswerExcerpt+1 || !strings.HasSuffix(got, "…") {
		t.Fatalf("excerpt = %d characters", len([]rune(got)))
	}
	if got := excerpt(" short "); got != "short" {
		t.Fatalf("excerpt(short) = %q", got)
	}

	// A 3xx is never a status the route may answer with, JSON error or not.
	_, err = b.Checkout(context.Background(), "org-1", "redirected", "https://hub/ok", "https://hub/cancel")
	if !errors.As(err, &be) || be.Status != http.StatusBadGateway || strings.Contains(be.Message, "region") {
		t.Fatalf("a 3xx with a JSON error: %v", err)
	}
}

func entitlement(name, planName string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
	u.SetKind("Entitlement")
	u.SetName(name)
	_ = unstructured.SetNestedField(u.Object, name, "spec", "account")
	_ = unstructured.SetNestedField(u.Object, planName, "spec", "plan")
	return u
}

// Discovery reads what metering published, and says "not installed" only on
// a definite answer.
func TestDiscovery(t *testing.T) {
	object := func(kind, name string, data map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("v1")
		u.SetKind(kind)
		u.SetNamespace("default")
		u.SetName(name)
		_ = unstructured.SetNestedMap(u.Object, data, "data")
		return u
	}
	kinds := map[schema.GroupVersionResource]string{gvrConfigMaps: "ConfigMapList", gvrSecrets: "SecretList"}

	d := NewDiscovery(dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds))
	if _, ok := d.Current(context.Background()); ok {
		t.Fatal("metering found in an empty workspace")
	}

	d = NewDiscovery(dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds,
		object("ConfigMap", endpointsConfigMap, map[string]any{"portalURL": "http://metering:8080/"}),
		object("Secret", adminTokenSecret, map[string]any{"token": "dG9rCg=="})))
	e, ok := d.Current(context.Background())
	if !ok || e.PortalURL != "http://metering:8080" || e.token != "tok" {
		t.Fatalf("discovered %+v %v", e, ok)
	}
}

// A deployment started without billing does not have the routes at all: a
// checkout says so, and a provider's delivery is not taken for received.
func TestDeploymentWithoutBillingRoutes(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	store := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrPlans: "PlanList", gvrEntitlements: "EntitlementList",
	})
	b := NewBilling(discovered{PortalURL: srv.URL, token: "tok"}, store, klog.Background())

	_, err := b.Checkout(context.Background(), "org-1", "team", "https://hub/ok", "https://hub/cancel")
	var be *BillingError
	if !errors.As(err, &be) || be.Status != http.StatusServiceUnavailable || !strings.Contains(be.Message, "does not sell plans") {
		t.Fatalf("checkout: %v", err)
	}
	rec := httptest.NewRecorder()
	b.ForwardWebhook(rec, httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader(`{"id":"evt_1"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("webhook: %d", rec.Code)
	}
}

func TestSubscriptionStatus(t *testing.T) {
	entWithStatus := func(name, status string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("metering.contrib.kcp.io/v1alpha1")
		u.SetKind("Entitlement")
		u.SetName(name)
		if status != "" {
			_ = unstructured.SetNestedField(u.Object, status, "status", "billing", "status")
		}
		return u
	}

	httpHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits++
		http.Error(w, "unexpected HTTP call: "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	store := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrPlans: "PlanList", gvrEntitlements: "EntitlementList",
	},
		entWithStatus("org-active", "active"),
		entWithStatus("org-canceled", "canceled"),
		entWithStatus("org-free", ""),
	)
	// Plan listing must never be invoked by SubscriptionStatus.
	store.PrependReactor("list", "plans", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("unexpected plans list")
	})

	b := NewBilling(discovered{PortalURL: srv.URL, token: "tok"}, store, klog.Background())
	ctx := context.Background()

	for _, tc := range []struct {
		org  string
		want string
	}{
		{org: "", want: ""},
		{org: "org-missing", want: ""},
		{org: "org-free", want: ""},
		{org: "org-active", want: "active"},
		{org: "org-canceled", want: "canceled"},
	} {
		got, err := b.SubscriptionStatus(ctx, tc.org)
		if err != nil {
			t.Fatalf("SubscriptionStatus(%q) error = %v", tc.org, err)
		}
		if got != tc.want {
			t.Fatalf("SubscriptionStatus(%q) = %q, want %q", tc.org, got, tc.want)
		}
	}
	if httpHits != 0 {
		t.Fatalf("expected 0 HTTP requests to billing endpoints, got %d", httpHits)
	}

	// Metering not installed returns "", nil without touching the store.
	notInstalled := NewBilling(installed(false), store, klog.Background())
	if got, err := notInstalled.SubscriptionStatus(ctx, "org-active"); err != nil || got != "" {
		t.Fatalf("not installed: got (%q, %v), want (\"\", nil)", got, err)
	}

	// Entitlement lookup error fails closed.
	store.PrependReactor("get", "entitlements", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	if _, err := b.SubscriptionStatus(ctx, "org-active"); err == nil || !strings.Contains(err.Error(), "reading entitlement") {
		t.Fatalf("expected fail-closed entitlement error, got %v", err)
	}
}
