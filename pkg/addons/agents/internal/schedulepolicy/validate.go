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

package schedulepolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/util/validation"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// DefaultAddonVerbVersion is the API version assumed when
// spec.addonVerb.version is empty.
const DefaultAddonVerbVersion = "v1alpha1"

// EffectiveAddonVerbVersion returns the API version for target, defaulting to
// DefaultAddonVerbVersion when empty.
func EffectiveAddonVerbVersion(target *agentsv1alpha1.ScheduleAddonVerbTarget) string {
	if target == nil || target.Version == "" {
		return DefaultAddonVerbVersion
	}
	return target.Version
}

// ValidateSpec validates the pure, cluster-independent invariants of a
// ScheduleSpec: target mutual exclusivity (agentRef XOR addonVerb), schedule
// type requirements, and path safety of addonVerb coordinates.
func ValidateSpec(spec *agentsv1alpha1.ScheduleSpec) error {
	if spec == nil {
		return errors.New("schedule spec is required")
	}

	hasAgent := strings.TrimSpace(spec.AgentRef) != ""
	hasVerb := spec.AddonVerb != nil
	if spec.AgentRef != "" && !hasAgent {
		return errors.New("spec.agentRef must not be blank whitespace")
	}
	if hasAgent && hasVerb {
		return errors.New("spec.agentRef and spec.addonVerb are mutually exclusive; set exactly one")
	}
	if !hasAgent && !hasVerb {
		return errors.New("either spec.agentRef or spec.addonVerb is required")
	}

	switch spec.Type {
	case agentsv1alpha1.ScheduleTypeCron:
		if err := validateCronAndTimeZone(spec.Schedule, spec.TimeZone, "cron"); err != nil {
			return err
		}
	case agentsv1alpha1.ScheduleTypeWakeup:
		if spec.RunAt == nil {
			return errors.New("spec.runAt is required for wakeup schedules")
		}
	case agentsv1alpha1.ScheduleTypeHeartbeat:
		if hasVerb {
			return errors.New(`spec.type "heartbeat" is not supported for addonVerb schedules; use cron or wakeup`)
		}
		if err := validateCronAndTimeZone(spec.Schedule, spec.TimeZone, "heartbeat"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("spec.type %q must be cron, wakeup or heartbeat", spec.Type)
	}

	if hasVerb {
		return ValidateAddonVerbTarget(spec.AddonVerb)
	}

	// AgentRef schedule payload requirements.
	if spec.Type == agentsv1alpha1.ScheduleTypeHeartbeat {
		if strings.TrimSpace(spec.Checklist) == "" {
			return errors.New("spec.checklist is required for heartbeat schedules")
		}
	} else if strings.TrimSpace(spec.Task) == "" {
		return errors.New("spec.task is required for " + spec.Type + " schedules")
	}
	return nil
}

// ValidateAddonVerbTarget validates every path segment, optional
// serviceAccountRef, and optional JSON input of an addonVerb target.
func ValidateAddonVerbTarget(target *agentsv1alpha1.ScheduleAddonVerbTarget) error {
	if target == nil {
		return errors.New("spec.addonVerb is required")
	}
	if err := validatePathSegment("spec.addonVerb.group", target.Group, true); err != nil {
		return err
	}
	if target.Version != "" {
		if err := validatePathSegment("spec.addonVerb.version", target.Version, false); err != nil {
			return err
		}
	}
	if err := validatePathSegment("spec.addonVerb.resource", target.Resource, false); err != nil {
		return err
	}
	if err := validatePathSegment("spec.addonVerb.name", target.Name, true); err != nil {
		return err
	}
	if err := validatePathSegment("spec.addonVerb.verb", target.Verb, false); err != nil {
		return err
	}
	if target.ServiceAccountRef != "" {
		if err := validatePathSegment("spec.addonVerb.serviceAccountRef", target.ServiceAccountRef, true); err != nil {
			return err
		}
	}
	if target.Input != nil {
		trimmed := bytes.TrimSpace(target.Input.Raw)
		if len(trimmed) > 0 && !json.Valid(trimmed) {
			return errors.New("spec.addonVerb.input must be valid JSON")
		}
	}
	return nil
}

// ValidateServiceAccount checks that a ServiceAccount namespace and name are
// path-safe Kubernetes identifiers.
func ValidateServiceAccount(namespace, name string) error {
	if err := validatePathSegment("serviceAccount.namespace", namespace, false); err != nil {
		return err
	}
	return validatePathSegment("serviceAccount.name", name, true)
}

// ValidateClusterName ensures a kcp cluster identifier is safe to place in a
// URL path segment (/clusters/<cluster>/...).
func ValidateClusterName(cluster string) error {
	if cluster == "" {
		return errors.New("cluster name is required")
	}
	if strings.Contains(cluster, "/") || strings.Contains(cluster, "\\") || strings.Contains(cluster, "..") || cluster == "." {
		return fmt.Errorf("cluster name %q must not contain path separators or traversal segments", cluster)
	}
	for _, r := range cluster {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '?' || r == '#' || r == '%' {
			return fmt.Errorf("cluster name %q contains disallowed characters", cluster)
		}
	}
	return nil
}

func validateCronAndTimeZone(scheduleExpr, tz, scheduleType string) error {
	if strings.TrimSpace(scheduleExpr) == "" {
		return fmt.Errorf("spec.schedule (a cron expression) is required for %s schedules", scheduleType)
	}
	if tz = strings.TrimSpace(tz); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("invalid timeZone %q: %v", tz, err)
		}
	}
	if _, err := cron.ParseStandard(scheduleExpr); err != nil {
		return fmt.Errorf("invalid cron %q: %v", scheduleExpr, err)
	}
	return nil
}

func validatePathSegment(field, value string, allowDots bool) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if strings.Contains(value, "/") || strings.Contains(value, "\\") || strings.Contains(value, "..") || value == "." {
		return fmt.Errorf("%s %q must not contain path separators or traversal segments", field, value)
	}
	for _, r := range value {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s %q must not contain whitespace or control characters", field, value)
		}
	}
	var errs []string
	if allowDots {
		errs = validation.IsDNS1123Subdomain(value)
	} else {
		errs = validation.IsDNS1123Label(value)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s %q is invalid: %s", field, value, strings.Join(errs, "; "))
	}
	return nil
}
