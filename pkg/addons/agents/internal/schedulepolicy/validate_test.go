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
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

func validVerbTarget() *agentsv1alpha1.ScheduleAddonVerbTarget {
	return &agentsv1alpha1.ScheduleAddonVerbTarget{
		Group:    "crm.acme.io",
		Version:  "v1alpha1",
		Resource: "syncjobs",
		Name:     "nightly-sync",
		Verb:     "sync",
		Input:    &apiextensionsv1.JSON{Raw: []byte(`{"full":true}`)},
	}
}

func TestValidateSpec(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC))

	t.Run("valid agentRef cron", func(t *testing.T) {
		spec := &agentsv1alpha1.ScheduleSpec{
			AgentRef: "helper",
			Type:     agentsv1alpha1.ScheduleTypeCron,
			Schedule: "0 * * * *",
			Task:     "summarize",
		}
		if err := ValidateSpec(spec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("valid agentRef heartbeat", func(t *testing.T) {
		spec := &agentsv1alpha1.ScheduleSpec{
			AgentRef:  "helper",
			Type:      agentsv1alpha1.ScheduleTypeHeartbeat,
			Schedule:  "*/15 * * * *",
			Checklist: "- check alerts",
		}
		if err := ValidateSpec(spec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("valid addonVerb cron with default version and no task", func(t *testing.T) {
		target := validVerbTarget()
		target.Version = ""
		spec := &agentsv1alpha1.ScheduleSpec{
			AddonVerb: target,
			Type:      agentsv1alpha1.ScheduleTypeCron,
			Schedule:  "0 2 * * *",
		}
		if err := ValidateSpec(spec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := EffectiveAddonVerbVersion(target); got != DefaultAddonVerbVersion {
			t.Fatalf("EffectiveAddonVerbVersion = %q, want %q", got, DefaultAddonVerbVersion)
		}
	})

	t.Run("valid addonVerb wakeup with serviceAccountRef", func(t *testing.T) {
		target := validVerbTarget()
		target.ServiceAccountRef = "crm-worker"
		spec := &agentsv1alpha1.ScheduleSpec{
			AddonVerb: target,
			Type:      agentsv1alpha1.ScheduleTypeWakeup,
			RunAt:     &at,
		}
		if err := ValidateSpec(spec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	invalidCases := map[string]struct {
		spec *agentsv1alpha1.ScheduleSpec
		want string
	}{
		"nil spec": {
			spec: nil,
			want: "required",
		},
		"neither agentRef nor addonVerb": {
			spec: &agentsv1alpha1.ScheduleSpec{
				Type:     agentsv1alpha1.ScheduleTypeCron,
				Schedule: "* * * * *",
				Task:     "hello",
			},
			want: "either spec.agentRef or spec.addonVerb",
		},
		"blank whitespace agentRef": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AgentRef: "   ",
				Type:     agentsv1alpha1.ScheduleTypeCron,
				Schedule: "* * * * *",
				Task:     "hello",
			},
			want: "whitespace",
		},
		"both agentRef and addonVerb": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AgentRef:  "helper",
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeCron,
				Schedule:  "* * * * *",
				Task:      "hello",
			},
			want: "mutually exclusive",
		},
		"addonVerb with heartbeat disallowed": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeHeartbeat,
				Schedule:  "*/5 * * * *",
				Checklist: "- check",
			},
			want: "heartbeat",
		},
		"addonVerb cron missing schedule": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeCron,
			},
			want: "spec.schedule",
		},
		"addonVerb wakeup missing runAt": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeWakeup,
			},
			want: "spec.runAt",
		},
		"agentRef cron missing task": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AgentRef: "helper",
				Type:     agentsv1alpha1.ScheduleTypeCron,
				Schedule: "* * * * *",
			},
			want: "spec.task",
		},
		"agentRef heartbeat missing checklist": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AgentRef: "helper",
				Type:     agentsv1alpha1.ScheduleTypeHeartbeat,
				Schedule: "* * * * *",
			},
			want: "spec.checklist",
		},
		"unknown schedule type": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      "monthly",
				Schedule:  "* * * * *",
			},
			want: "must be cron, wakeup or heartbeat",
		},
		"addonVerb bad cron": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeCron,
				Schedule:  "every day",
			},
			want: "invalid cron",
		},
		"addonVerb bad timeZone": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AddonVerb: validVerbTarget(),
				Type:      agentsv1alpha1.ScheduleTypeCron,
				Schedule:  "0 * * * *",
				TimeZone:  "Mars/Olympus",
			},
			want: "invalid timeZone",
		},
		"agentRef bad timeZone": {
			spec: &agentsv1alpha1.ScheduleSpec{
				AgentRef: "helper",
				Type:     agentsv1alpha1.ScheduleTypeCron,
				Schedule: "0 * * * *",
				TimeZone: "Invalid/Zone",
				Task:     "hello",
			},
			want: "invalid timeZone",
		},
	}

	for name, tc := range invalidCases {
		t.Run(name, func(t *testing.T) {
			err := ValidateSpec(tc.spec)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestValidateAddonVerbTargetPathSafety(t *testing.T) {
	mutate := func(fn func(*agentsv1alpha1.ScheduleAddonVerbTarget)) *agentsv1alpha1.ScheduleAddonVerbTarget {
		tgt := validVerbTarget()
		fn(tgt)
		return tgt
	}

	bad := map[string]*agentsv1alpha1.ScheduleAddonVerbTarget{
		"nil target":                   nil,
		"empty group":                  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "" }),
		"group slash":                  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "crm.acme.io/v1" }),
		"group dotdot":                 mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "crm..acme.io" }),
		"group whitespace":             mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "crm.acme.io " }),
		"group query":                  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "crm.acme.io?x=1" }),
		"group uppercase":              mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Group = "CRM.acme.io" }),
		"version slash":                mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Version = "v1/../../etc" }),
		"version dotdot":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Version = ".." }),
		"version whitespace":           mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Version = " v1alpha1" }),
		"empty resource":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Resource = "" }),
		"resource slash":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Resource = "syncjobs/extra" }),
		"resource dotdot":              mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Resource = ".." }),
		"resource space":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Resource = "sync jobs" }),
		"empty name":                   mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "" }),
		"name traversal":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "../other" }),
		"name slash":                   mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "a/b" }),
		"name backslash":               mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = `a\b` }),
		"name dotdot":                  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "job..1" }),
		"name single dot":              mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "." }),
		"name newline":                 mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "job\n1" }),
		"name percent":                 mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Name = "job%2f1" }),
		"empty verb":                   mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Verb = "" }),
		"verb slash":                   mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Verb = "sync/now" }),
		"verb dotdot":                  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Verb = ".." }),
		"verb whitespace":              mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Verb = "sync\tnow" }),
		"serviceAccountRef slash":      mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.ServiceAccountRef = "default/worker" }),
		"serviceAccountRef traversal":  mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.ServiceAccountRef = "../admin" }),
		"serviceAccountRef whitespace": mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.ServiceAccountRef = "worker sa" }),
		"invalid json input":           mutate(func(v *agentsv1alpha1.ScheduleAddonVerbTarget) { v.Input = &apiextensionsv1.JSON{Raw: []byte(`{bad`)} }),
	}

	for name, target := range bad {
		t.Run(name, func(t *testing.T) {
			if err := ValidateAddonVerbTarget(target); err == nil {
				t.Fatalf("expected error for %s (%+v), got nil", name, target)
			}
		})
	}
}

func TestValidateClusterName(t *testing.T) {
	for _, ok := range []string{"2r5kw1x3mqb7qz8p", "root", "root:org:team-1"} {
		if err := ValidateClusterName(ok); err != nil {
			t.Errorf("ValidateClusterName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a..b", "a b", "a?x=1", "a#frag", "a%2fb"} {
		if err := ValidateClusterName(bad); err == nil {
			t.Errorf("ValidateClusterName(%q) = nil, want error", bad)
		}
	}
}
