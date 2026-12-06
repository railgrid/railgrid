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
	"io"
	"net/http"
	neturl "net/url"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// The organizations subresources that serve billing. They answer in JSON, not
// with a Kubernetes object: what they show is the metering platform
// service's, and nothing of it is stored here.
//
//	GET  .../organizations/<name>/billing        a member: plan, limits, usage,
//	                                             subscription, the plans on offer
//	POST .../organizations/<name>/checkout       an admin: {plan, priceID} → {url}
//	POST .../organizations/<name>/billingportal  an admin: {} → {url}
//
// The two POSTs answer with the address of a page the payment provider
// hosts; the browser goes there and comes back to the organization's
// settings.
const (
	BillingSubresource       = "billing"
	CheckoutSubresource      = "checkout"
	BillingPortalSubresource = "billingportal"
)

// Billing is the metering platform service as these subresources use it;
// metering.Billing implements it.
type Billing interface {
	Summary(ctx context.Context, org string) (metering.OrgBilling, error)
	CheckoutQuoted(ctx context.Context, org, plan, priceID, successURL, cancelURL string) (string, error)
	Portal(ctx context.Context, org, returnURL string) (string, error)
}

// CheckoutRequest is the body of a checkout.
type CheckoutRequest struct {
	// Plan is the plan to subscribe the organization to.
	Plan string `json:"plan"`
	// PriceID is the price the caller was shown for it. When set, the
	// checkout is refused if the plan's price has changed since.
	PriceID string `json:"priceID,omitempty"`
}

// BillingSession carries the address of the payment provider's page.
type BillingSession struct {
	URL string `json:"url"`
}

// WithBilling installs the billing subresources' backend. portalURL is the
// web console's address, where the payment provider sends the browser back.
func (m *Manager) WithBilling(billing Billing, portalURL string) *Manager {
	m.billing, m.portalURL = billing, strings.TrimRight(portalURL, "/")
	return m
}

// billingReturnURL is the organization's settings page, which reads the
// billing query parameter into a notice.
func (m *Manager) billingReturnURL(org, outcome, plan string) string {
	u := m.portalURL + "/" + org + "/settings/organizations?panel=billing&billing=" + outcome
	if plan != "" {
		u += "&billingPlan=" + neturl.QueryEscape(plan)
	}
	return u
}

// maxBillingRequest bounds a checkout body.
const maxBillingRequest = 4 << 10

type organizationBilling struct {
	mgr         *Manager
	subresource string
}

var _ rest.Connecter = &organizationBilling{}

func (*organizationBilling) New() runtime.Object { return &tenancyv1alpha1.Organization{} }
func (*organizationBilling) Destroy()            {}

func (b *organizationBilling) ConnectMethods() []string {
	if b.subresource == BillingSubresource {
		return []string{http.MethodGet}
	}
	return []string{http.MethodPost}
}

func (*organizationBilling) NewConnectOptions() (runtime.Object, bool, string) {
	return nil, false, ""
}

func (b *organizationBilling) Connect(ctx context.Context, name string, _ runtime.Object, responder rest.Responder) (http.Handler, error) {
	req, err := b.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := req.RequireNoScope(organizationsResource); err != nil {
		return nil, err
	}
	if !req.InOrg(name) {
		return nil, resource.Forbidden(organizationsResource, name, "you are not a member of this organization")
	}
	if b.subresource != BillingSubresource && req.OrgRole(name) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(organizationsResource, name, "only an organization admin may change its plan")
	}
	if b.mgr.billing == nil {
		return nil, billingStatusError(http.StatusServiceUnavailable, "billing is not available on this platform")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := b.serve(r, name)
		if err != nil {
			var be *metering.BillingError
			if !errors.As(err, &be) {
				// A kcp or HTTP client error, whose text (server addresses,
				// cluster paths) stays in the log: every member of the
				// organization can reach these routes.
				klog.FromContext(r.Context()).Error(err, "Organization billing request failed", "organization", name, "subresource", b.subresource)
				be = &metering.BillingError{Status: http.StatusBadGateway, Message: "billing is temporarily unavailable"}
			}
			responder.Error(billingStatusError(be.Status, be.Message))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(out)
	}), nil
}

func (b *organizationBilling) serve(r *http.Request, org string) (any, error) {
	ctx := r.Context()
	switch b.subresource {
	case BillingSubresource:
		return b.mgr.billing.Summary(ctx, org)
	case BillingPortalSubresource:
		url, err := b.mgr.billing.Portal(ctx, org, b.mgr.billingReturnURL(org, "portal", ""))
		return BillingSession{URL: url}, err
	default:
		var in CheckoutRequest
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBillingRequest+1))
		if err != nil || len(body) > maxBillingRequest || json.Unmarshal(body, &in) != nil {
			return nil, &metering.BillingError{Status: http.StatusBadRequest, Message: "the request body must be JSON naming a plan"}
		}
		if in.Plan = strings.TrimSpace(in.Plan); in.Plan == "" {
			return nil, &metering.BillingError{Status: http.StatusBadRequest, Message: "plan is required"}
		}
		url, err := b.mgr.billing.CheckoutQuoted(ctx, org, in.Plan, in.PriceID,
			b.mgr.billingReturnURL(org, "success", in.Plan), b.mgr.billingReturnURL(org, "canceled", in.Plan))
		return BillingSession{URL: url}, err
	}
}

func billingStatusError(code int, message string) *apierrors.StatusError {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status: metav1.StatusFailure, Code: int32(code), Reason: "Billing", Message: message,
	}}
}
