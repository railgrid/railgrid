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

// Package metering shares platform-neutral constants and parsers for
// metering admission denials across the hub, operator, and add-ons.
package metering

import "regexp"

// WebhookName is kcp's validating admission webhook that enforces plan limits.
const WebhookName = "enforce.metering.railgrid.ai"

// planLimitDenial is how metering refuses a create that would take an
// organization past a limit of its plan. kcp wraps it in its own admission
// sentence and the hub in the step that failed.
var planLimitDenial = regexp.MustCompile(`metering: ([a-z][a-z0-9_]*) limit exceeded for account \S+ \(limit (\d+(?:\.\d+)?)\)`)

// abbreviatedQuotaDenial matches the core metering quota refusal phrase when
// the surrounding account/limit formatting is omitted.
var abbreviatedQuotaDenial = regexp.MustCompile(`metering: [a-z][a-z0-9_]* limit exceeded`)

// PlanLimitDenial reports whether message is metering refusing a create over a
// limit of the organization's plan, and which meter and limit.
func PlanLimitDenial(message string) (meter, limit string, ok bool) {
	match := planLimitDenial.FindStringSubmatch(message)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// IsQuotaDenial reports whether message represents a metering quota refusal.
func IsQuotaDenial(message string) bool {
	if _, _, ok := PlanLimitDenial(message); ok {
		return true
	}
	return abbreviatedQuotaDenial.MatchString(message)
}
