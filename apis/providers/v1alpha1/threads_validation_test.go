// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package v1alpha1

import "testing"

func TestValidateProviderExportThreads(t *testing.T) {
	valid := &ProviderExport{
		Name: "agents.providers.railgrid.ai",
		Resources: []ProviderExportResource{{
			Name:       "agents",
			APIVersion: "agents.railgrid.ai/v1alpha1",
			Kind:       "Agent",
			Verbs: []ProviderVerb{
				{Name: "threads", ReadOnly: true, Threads: &ProviderVerbThreads{Source: true, ResolveVerb: "inbox-resolve", ReadVerb: "session"}},
				{Name: "inbox-resolve", Stream: true},
				{Name: "session"},
			},
		}},
	}
	if err := ValidateProviderExport(valid); err != nil {
		t.Fatalf("expected valid export, got %v", err)
	}

	nonReadOnly := valid.DeepCopy()
	nonReadOnly.Resources[0].Verbs[0].ReadOnly = false
	if err := ValidateProviderExport(nonReadOnly); err == nil {
		t.Fatal("expected error when threads.source is not readOnly")
	}

	missingVerb := valid.DeepCopy()
	missingVerb.Resources[0].Verbs[0].Threads.ResolveVerb = "missing"
	if err := ValidateProviderExport(missingVerb); err == nil {
		t.Fatal("expected error when resolveVerb is not declared on same resource")
	}

	twoSources := valid.DeepCopy()
	twoSources.Resources[0].Verbs = append(twoSources.Resources[0].Verbs, ProviderVerb{
		Name: "threads-two", ReadOnly: true, Threads: &ProviderVerbThreads{Source: true},
	})
	if err := ValidateProviderExport(twoSources); err == nil {
		t.Fatal("expected error when two threads.source verbs exist on one resource")
	}
}
