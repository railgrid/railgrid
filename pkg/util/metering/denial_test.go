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

import "testing"

func TestPlanLimitDenialAndIsQuotaDenial(t *testing.T) {
	cases := []struct {
		name      string
		msg       string
		wantMeter string
		wantLimit string
		wantPlan  bool
		wantQuota bool
	}{
		{
			name:      "full admission webhook denial",
			msg:       `admission webhook "enforce.metering.railgrid.ai" denied the request: metering: instances limit exceeded for account o1 (limit 2)`,
			wantMeter: "instances",
			wantLimit: "2",
			wantPlan:  true,
			wantQuota: true,
		},
		{
			name:      "decimal limit",
			msg:       `metering: storage_gb limit exceeded for account acme (limit 12.5)`,
			wantMeter: "storage_gb",
			wantLimit: "12.5",
			wantPlan:  true,
			wantQuota: true,
		},
		{
			name:      "abbreviated refusal",
			msg:       `metering: repositories limit exceeded`,
			wantQuota: true,
		},
		{
			name: "non-quota webhook error",
			msg:  `admission webhook "enforce.metering.railgrid.ai" denied the request: temporary failure`,
		},
		{
			name: "rbac forbidden",
			msg:  `cannot create resource "instances" in API group "infrastructure.railgrid.ai"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meter, limit, ok := PlanLimitDenial(tc.msg)
			if ok != tc.wantPlan || meter != tc.wantMeter || limit != tc.wantLimit {
				t.Errorf("PlanLimitDenial(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.msg, meter, limit, ok, tc.wantMeter, tc.wantLimit, tc.wantPlan)
			}
			if got := IsQuotaDenial(tc.msg); got != tc.wantQuota {
				t.Errorf("IsQuotaDenial(%q) = %v, want %v", tc.msg, got, tc.wantQuota)
			}
		})
	}
}
