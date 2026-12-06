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

package tenancy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/railgrid/railgrid/pkg/hub/metering"
)

type fakeBilling struct {
	err      error
	checkout []string
}

func (f *fakeBilling) Summary(_ context.Context, org string) (metering.OrgBilling, error) {
	return metering.OrgBilling{Installed: true, Plan: "free-" + org}, f.err
}

func (f *fakeBilling) CheckoutQuoted(_ context.Context, org, plan, priceID, successURL, cancelURL string) (string, error) {
	f.checkout = []string{org, plan, priceID, successURL, cancelURL}
	return "https://pay.example/checkout", f.err
}

func (f *fakeBilling) Portal(_ context.Context, _, returnURL string) (string, error) {
	return "https://pay.example/portal?return=" + returnURL, f.err
}

// responder records the error a connect handler answers with.
type responder struct{ err error }

func (*responder) Object(int, runtime.Object) {}
func (r *responder) Error(err error)          { r.err = err }

func TestOrganizationBilling(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	sub := func(name string) *organizationBilling { return &organizationBilling{mgr: e.mgr, subresource: name} }
	call := func(name, user, body string) (int, string, error) {
		t.Helper()
		r := &responder{}
		handler, err := sub(name).Connect(as(user), "o1", nil, r)
		if err != nil {
			return 0, "", err
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		return rec.Code, rec.Body.String(), r.err
	}

	// Without metering there is nothing to serve.
	_, _, err := call(BillingSubresource, "alice", "")
	wantCode(t, err, http.StatusServiceUnavailable)

	billing := &fakeBilling{}
	e.mgr.WithBilling(billing, "https://railgrid.example/services/portal/")

	// A member reads; only an admin changes the plan; a stranger does neither.
	_, _, err = call(BillingSubresource, "carol", "")
	wantCode(t, err, http.StatusForbidden)
	_, err = sub(BillingSubresource).Connect(as("alice", "o1"), "o1", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	code, body, err := call(BillingSubresource, "bob", "")
	var summary metering.OrgBilling
	if err != nil || code != http.StatusOK || json.Unmarshal([]byte(body), &summary) != nil || summary.Plan != "free-o1" {
		t.Fatalf("billing: %d %q %v", code, body, err)
	}
	for _, name := range []string{CheckoutSubresource, BillingPortalSubresource} {
		_, _, err = call(name, "bob", `{"plan":"team"}`)
		wantCode(t, err, http.StatusForbidden)
	}

	_, body, err = call(CheckoutSubresource, "alice", `{"plan":" team ","priceID":"price_1"}`)
	if err != nil || !strings.Contains(body, "https://pay.example/checkout") {
		t.Fatalf("checkout: %q %v", body, err)
	}
	want := []string{"o1", "team", "price_1",
		"https://railgrid.example/services/portal/o1/settings/organizations?panel=billing&billing=success&billingPlan=team",
		"https://railgrid.example/services/portal/o1/settings/organizations?panel=billing&billing=canceled&billingPlan=team"}
	equal(t, "checkout", billing.checkout, want)
	for _, bad := range []string{``, `{}`, `not json`} {
		_, _, err = call(CheckoutSubresource, "alice", bad)
		wantCode(t, err, http.StatusBadRequest)
	}
	_, body, err = call(BillingPortalSubresource, "alice", "")
	if err != nil || !strings.Contains(body, "billing=portal") {
		t.Fatalf("portal: %q %v", body, err)
	}

	// Metering's own refusal reaches the caller; anything else does not.
	billing.err = &metering.BillingError{Status: http.StatusConflict, Message: "the plan price changed"}
	_, _, err = call(CheckoutSubresource, "alice", `{"plan":"team"}`)
	wantCode(t, err, http.StatusConflict)
	if !strings.Contains(err.Error(), "price changed") {
		t.Errorf("got %v", err)
	}
	billing.err = errors.New("dial tcp 10.0.0.1:8104: refused")
	_, _, err = call(BillingSubresource, "bob", "")
	wantCode(t, err, http.StatusBadGateway)
	if strings.Contains(err.Error(), "10.0.0.1") || apierrors.ReasonForError(err) != "Billing" {
		t.Errorf("got %v", err)
	}
}
