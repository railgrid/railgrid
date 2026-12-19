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

package runtimecluster

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestKroBundleIsTheRelease holds the embedded manifest to the file kro
// released: a bump replaces the file, KroVersion and the checksum together.
func TestKroBundleIsTheRelease(t *testing.T) {
	sum := sha256.Sum256(kroBundle)
	if got := hex.EncodeToString(sum[:]); got != kroBundleSHA256 {
		t.Fatalf("the embedded kro manifest has checksum %s, want %s: it is the released file, not to be edited", got, kroBundleSHA256)
	}
}

// TestKroBundleContents checks what the controller relies on in the bundle:
// the kinds it waits for, where they are, and that all of it is KroVersion.
func TestKroBundleContents(t *testing.T) {
	objects, err := parseKroBundle()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]*unstructured.Unstructured{}
	for _, object := range objects {
		found[object.GetKind()+"/"+object.GetNamespace()+"/"+object.GetName()] = object
		if object.GetKind() == "Namespace" {
			t.Errorf("the bundle now creates namespace %s; kroNamespaceObject is no longer needed", object.GetName())
		}
		if _, hasStatus := object.Object["status"]; hasStatus {
			t.Errorf("%s %s carries a status, which an apply must not", object.GetKind(), object.GetName())
		}
		if namespace := object.GetNamespace(); namespace != "" && namespace != kroNamespace {
			t.Errorf("%s %s is in namespace %s, not %s", object.GetKind(), object.GetName(), namespace, kroNamespace)
		}
	}
	for _, key := range []string{
		"CustomResourceDefinition//" + kroRGDCRDName,
		"Deployment/" + kroNamespace + "/" + kroDeploymentName,
		"ClusterRole//kro:controller",
	} {
		if found[key] == nil {
			t.Fatalf("the bundle has no %s; it has %d objects", key, len(objects))
		}
	}

	// The CRD serves the version the infrastructure add-on writes.
	crd := found["CustomResourceDefinition//"+kroRGDCRDName]
	if problem := crdProblem(crd); problem != "is not established yet" {
		t.Errorf("the bundle's CRD %s", problem)
	}

	// kro's role only aggregates, which is why kroWorkloadsRole exists.
	rule, _, _ := unstructured.NestedMap(found["ClusterRole//kro:controller"].Object, "aggregationRule")
	if !strings.Contains(strings.Join(nestedStrings(rule), " "), "rbac.kro.run/aggregate-to-controller") {
		t.Errorf("kro:controller does not aggregate rbac.kro.run/aggregate-to-controller roles: %v", rule)
	}
	if got := kroWorkloadsRole().GetLabels()["rbac.kro.run/aggregate-to-controller"]; got != "true" {
		t.Errorf("the workloads role's aggregation label is %q", got)
	}

	// The image is the pinned release.
	containers, _, _ := unstructured.NestedSlice(found["Deployment/"+kroNamespace+"/"+kroDeploymentName].Object, "spec", "template", "spec", "containers")
	if len(containers) != 1 {
		t.Fatalf("kro's Deployment has %d containers", len(containers))
	}
	image, _, _ := unstructured.NestedString(containers[0].(map[string]any), "image")
	if imageTag(image) != KroVersion {
		t.Errorf("the bundle runs %s, KroVersion is %s", image, KroVersion)
	}
}

// nestedStrings is every string in a decoded JSON value, keys included.
func nestedStrings(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case map[string]any:
		var out []string
		for key, item := range v {
			out = append(append(out, key), nestedStrings(item)...)
		}
		return out
	case []any:
		var out []string
		for _, item := range v {
			out = append(out, nestedStrings(item)...)
		}
		return out
	}
	return nil
}

// TestKroFeatureGates checks that the kro the operator installs runs with
// the feature gates the infrastructure add-on's graphs need, and that the
// released bundle is not what was changed.
func TestKroFeatureGates(t *testing.T) {
	bundle, err := parseKroBundle()
	if err != nil {
		t.Fatal(err)
	}
	if err := enableKroFeatureGates(bundle); err != nil {
		t.Fatal(err)
	}
	for _, object := range bundle {
		if object.GetKind() != "Deployment" {
			continue
		}
		containers, _, _ := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "containers")
		args, _, _ := unstructured.NestedStringSlice(containers[0].(map[string]any), "args")
		if n := len(args); n < 2 || args[n-2] != "--feature-gates" || args[n-1] != kroFeatureGates {
			t.Fatalf("kro controller args = %v, want them to end with --feature-gates %s", args, kroFeatureGates)
		}
		return
	}
	t.Fatal("the bundle has no Deployment")
}

// TestKroVersionIsTheDevLoops keeps the operator's pin and the dev loop's
// (make dev-kro-up) on one release: what is developed against is what is
// installed.
func TestKroVersionIsTheDevLoops(t *testing.T) {
	makefile, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^KRO_CHART_VERSION \?= (\S+)$`).FindSubmatch(makefile)
	if match == nil {
		t.Fatal("the Makefile no longer sets KRO_CHART_VERSION")
	}
	if dev := normalizeKroVersion(string(match[1])); dev != KroVersion {
		t.Errorf("the Makefile's dev loop runs kro %s, the operator installs %s", dev, KroVersion)
	}
}

func TestImageTag(t *testing.T) {
	for image, want := range map[string]string{
		"registry.k8s.io/kro/kro:v0.9.3":                 "v0.9.3",
		"registry.example.com:5000/kro/kro:v0.8.1":       "v0.8.1",
		"registry.example.com:5000/kro/kro":              "",
		"registry.k8s.io/kro/kro@sha256:0123":            "",
		"registry.k8s.io/kro/kro:v0.9.3@sha256:01234567": "v0.9.3",
		"kro": "",
		"":    "",
	} {
		if got := imageTag(image); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", image, got, want)
		}
	}
}
