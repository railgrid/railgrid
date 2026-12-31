/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package kro

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	runtimekro "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// TestSeedTemplatesMountActionsCredential pins, for both templates the Apps add-on
// builds projects on, where the application's actions token comes from: the
// Secret the actions-credential verb writes, by the name it writes, mounted
// whole (no subPath, so a refresh reaches the running app) at the path
// RAILGRID_ACTIONS_TOKEN_FILE names, in the development sandbox only.
// Production runs without one, as it did in v1.
func TestSeedTemplatesMountActionsCredential(t *testing.T) {
	podSpec := []string{"spec", "template", "spec"}
	for _, tc := range []struct {
		file, component, container string
	}{
		{"application.yaml", "api", "api"},
		{"application.yaml", "web", "web"},
		{"simple-webapp.yaml", "app", "app"},
	} {
		t.Run(tc.file+"/"+tc.component, func(t *testing.T) {
			rgd := buildSeedRGD(t, tc.file)

			app := connectionsContainer(t, rgd, tc.component+"DevDeployment", podSpec, tc.container)
			if got, _ := testEnvValue(app, "RAILGRID_ACTIONS_TOKEN_FILE"); got != devActionsTokenFile {
				t.Fatalf("RAILGRID_ACTIONS_TOKEN_FILE = %q, want %q", got, devActionsTokenFile)
			}
			mount := testMount(t, app, devActionsDir)
			if mount["readOnly"] != true || mount["subPath"] != nil || mount["subPathExpr"] != nil {
				t.Fatalf("token mount = %v, want the whole volume, read-only", mount)
			}
			volume := podVolume(t, findResource(t, rgd, tc.component+"DevDeployment"), mount["name"])
			secret, _ := volume["secret"].(map[string]any)
			if secret["secretName"] != "${schema.metadata.name}"+runtimekro.ActionsCredentialSuffix || secret["optional"] != true {
				t.Fatalf("token volume = %v, want the optional actions-credential Secret", volume)
			}
			for _, name := range []string{"railgrid-platform-coordinator", "railgrid-exec-runner"} {
				if _, ok := findMount(connectionsContainer(t, rgd, tc.component+"DevDeployment", podSpec, name), devActionsDir); ok {
					t.Errorf("%s mounts the actions token", name)
				}
			}

			prod := connectionsContainer(t, rgd, tc.component+"Deployment", podSpec, tc.container)
			if _, ok := findMount(prod, devActionsDir); ok {
				t.Error("the production workload mounts the actions token")
			}
			if _, ok := testEnvValue(prod, "RAILGRID_ACTIONS_TOKEN_FILE"); ok {
				t.Error("the production workload is told of an actions token")
			}
		})
	}
}

// podVolume is the named volume of a workload resource's pod.
func podVolume(t *testing.T, resource map[string]any, name any) map[string]any {
	t.Helper()
	volumes, _, _ := unstructured.NestedSlice(resource, "template", "spec", "template", "spec", "volumes")
	for _, raw := range volumes {
		if volume, _ := raw.(map[string]any); volume["name"] == name {
			return volume
		}
	}
	t.Fatalf("pod has no volume %v", name)
	return nil
}
