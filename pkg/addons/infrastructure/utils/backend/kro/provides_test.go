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

package kro

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// What a seed Template declares in spec.provides is shown to people and to
// the planning model as fact, so these tests tie each declaration to the
// graph and schema that make it true, in both directions where the graph can
// say so: a Template that runs Postgres declares it, one that declares it
// runs it and hands it to its server.

// seedTemplateNames is every seed Template, by file name.
func seedTemplateNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("..", "..", "..", "assets", "templates"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			names = append(names, strings.TrimSuffix(e.Name(), ".yaml"))
		}
	}
	if len(names) == 0 {
		t.Fatal("no seed templates found")
	}
	return names
}

// workloadContainers is every container of a graph workload (Deployment,
// StatefulSet, CronJob); nil for anything else.
func workloadContainers(res map[string]any) []map[string]any {
	kind, _, _ := unstructured.NestedString(res, "template", "kind")
	path := []string{"template", "spec", "template", "spec", "containers"}
	switch kind {
	case "Deployment", "StatefulSet":
	case "CronJob":
		path = []string{"template", "spec", "jobTemplate", "spec", "template", "spec", "containers"}
	default:
		return nil
	}
	raw, _, _ := unstructured.NestedSlice(res, path...)
	out := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		if m, ok := c.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// graphFacts is what a seed Template's graph and schema show about it.
type graphFacts struct {
	kinds map[string]int
	// postgres and redis: a StatefulSet of the graph runs that image.
	postgres, redis bool
	// ownDatabaseURL: a workload reads a database URL from a Secret of the
	// graph itself (not a connected Instance's).
	ownDatabaseURL bool
	// addonDatabaseURL: the add-on's server gets RAILGRID_ADDON_DATABASE_URL.
	addonDatabaseURL bool
	// volumeClaims: a StatefulSet keeps a claim.
	volumeClaims                                      bool
	servingInput, databaseConnection, cacheConnection bool
	development, platformOwned                        bool
	developmentComponents                             int
}

func factsOf(t *testing.T, name string) graphFacts {
	t.Helper()
	obj := readTemplateMap(t, name)
	resources := graphResources(t, obj)
	f := graphFacts{kinds: map[string]int{}}
	secrets := map[string]bool{}
	for id, res := range resources {
		kind, _, _ := unstructured.NestedString(res, "template", "kind")
		f.kinds[kind]++
		if kind == "Secret" {
			secrets[id] = true
		}
	}
	for _, res := range resources {
		kind, _, _ := unstructured.NestedString(res, "template", "kind")
		if kind == "StatefulSet" {
			if claims, _, _ := unstructured.NestedSlice(res, "template", "spec", "volumeClaimTemplates"); len(claims) > 0 {
				f.volumeClaims = true
			}
		}
		for _, c := range workloadContainers(res) {
			image, _ := c["image"].(string)
			if kind == "StatefulSet" && strings.HasPrefix(image, "postgres:") {
				f.postgres = true
			}
			if kind == "StatefulSet" && strings.HasPrefix(image, "redis:") {
				f.redis = true
			}
			env, _ := c["env"].([]any)
			for _, raw := range env {
				e, _ := raw.(map[string]any)
				envName, _ := e["name"].(string)
				if envName != "DATABASE_URL" && envName != "RAILGRID_ADDON_DATABASE_URL" {
					continue
				}
				secret, _, _ := unstructured.NestedString(e, "valueFrom", "secretKeyRef", "name")
				for id := range secrets {
					if strings.HasPrefix(secret, "${"+id+".") {
						f.ownDatabaseURL = true
						f.addonDatabaseURL = f.addonDatabaseURL || envName == "RAILGRID_ADDON_DATABASE_URL"
					}
				}
			}
		}
	}
	properties, _, _ := unstructured.NestedMap(obj, "spec", "schema", "properties")
	_, f.servingInput = properties[infrav1alpha1.RailgridAddonServingSecretField]
	_, f.databaseConnection, _ = unstructured.NestedFieldNoCopy(properties, "connections", "properties", "database")
	_, f.cacheConnection, _ = unstructured.NestedFieldNoCopy(properties, "connections", "properties", "cache")
	components, found, _ := unstructured.NestedMap(obj, "spec", "development", "components")
	f.development, f.developmentComponents = found, len(components)
	label, _, _ := unstructured.NestedString(obj, "metadata", "labels", "railgrid.ai/platform-owned")
	f.platformOwned = label == "true"
	return f
}

// Every seed Template declares what it provides, its declaration passes the
// API's validation, and it agrees with its graph.
func TestSeedTemplatesDeclareWhatTheyProvide(t *testing.T) {
	for _, name := range seedTemplateNames(t) {
		t.Run(name, func(t *testing.T) {
			tmpl := decodeTemplate(t, readTemplateRaw(t, name))
			p := tmpl.Spec.Provides
			if p == nil {
				t.Fatal("spec.provides is not declared: every seed Template says what it provides")
			}
			if err := tmpl.Spec.ValidateProvides(); err != nil {
				t.Fatalf("ValidateProvides: %v", err)
			}
			f := factsOf(t, name)
			check := func(declared, actual bool, what, why string) {
				t.Helper()
				if declared != actual {
					t.Errorf("declares %s = %t, but %s = %t", what, declared, why, actual)
				}
			}

			// Persistence.
			check(p.HasPersistence(infrav1alpha1.PersistenceRelationalDatabase), f.postgres, "RelationalDatabase", "the graph runs a Postgres StatefulSet")
			if p.HasPersistence(infrav1alpha1.PersistenceRelationalDatabase) && !p.HasCompute(infrav1alpha1.ComputePackagedService) && !f.ownDatabaseURL {
				t.Error("declares RelationalDatabase but no workload reads a database URL from the graph's own credentials Secret")
			}
			if p.HasCompute(infrav1alpha1.ComputeAddonServer) {
				check(p.HasPersistence(infrav1alpha1.PersistenceRelationalDatabase), f.addonDatabaseURL, "RelationalDatabase for an add-on", "the add-on gets RAILGRID_ADDON_DATABASE_URL from its own Secret")
			}
			check(p.HasPersistence(infrav1alpha1.PersistenceCache), f.redis, "Cache", "the graph runs a Redis StatefulSet")
			check(p.HasPersistence(infrav1alpha1.PersistenceDatabaseConnection), f.databaseConnection, "DatabaseConnection", "the schema has connections.database")
			check(p.HasPersistence(infrav1alpha1.PersistenceCacheConnection), f.cacheConnection, "CacheConnection", "the schema has connections.cache")
			check(p.HasPersistence(infrav1alpha1.PersistenceWorkspaceObjects), f.servingInput, "WorkspaceObjects", "the schema declares the add-on serving input")
			if p.HasPersistence(infrav1alpha1.PersistenceFiles) && !f.development {
				t.Error("declares Files but has no development block, whose workspace volume holds them")
			}
			if p.HasPersistence(infrav1alpha1.PersistenceNone) && (f.volumeClaims || f.kinds["PersistentVolumeClaim"] > 0) {
				t.Error("declares no persistence but the graph keeps a volume claim")
			}
			if f.volumeClaims && !p.HasPersistence(infrav1alpha1.PersistenceRelationalDatabase) {
				t.Error("the graph keeps a volume claim but declares no RelationalDatabase")
			}

			// Compute.
			check(p.HasCompute(infrav1alpha1.ComputeAddonServer), f.servingInput, "AddonServer", "the schema declares the add-on serving input")
			check(p.HasCompute(infrav1alpha1.ComputeScheduledJob), f.kinds["CronJob"] > 0, "ScheduledJob", "the graph has a CronJob")
			if p.HasCompute(infrav1alpha1.ComputeWorker) && (f.kinds["Service"] > 0 || f.kinds["HTTPRoute"] > 0 || f.kinds["Deployment"] == 0) {
				t.Error("declares Worker but the graph is not a Deployment with no Service or route")
			}
			if p.HasCompute(infrav1alpha1.ComputeWebServer) && !p.HasUserInterface(infrav1alpha1.UserInterfaceWebsite) {
				t.Error("declares WebServer without a Website for it to serve")
			}
			if p.HasCompute(infrav1alpha1.ComputeBackendTier) && (!p.HasCompute(infrav1alpha1.ComputeWebServer) || f.developmentComponents < 2) {
				t.Error("declares BackendTier but has no web tier beside it as a component of its own")
			}
			if p.HasCompute(infrav1alpha1.ComputePackagedService) && f.development {
				t.Error("declares PackagedService but runs a project's code (a development block)")
			}
			check(p.HasCompute(infrav1alpha1.ComputeSandbox), f.platformOwned && f.development, "Sandbox", "it is the platform-owned development workspace")

			// User interface.
			check(p.HasUserInterface(infrav1alpha1.UserInterfaceConsolePages), f.servingInput, "ConsolePages", "the schema declares the add-on serving input")
			if p.HasUserInterface(infrav1alpha1.UserInterfaceWebsite) && f.kinds["HTTPRoute"] == 0 {
				t.Error("declares a Website but the graph publishes no HTTPRoute")
			}
		})
	}
}

// The three add-on Templates are told apart by what they declare: the
// database flavour adds a relational database, the backend flavour that plus
// backend endpoints and a reconciler doing background work.
func TestAddonTemplatesDeclareTheirDifference(t *testing.T) {
	compute := func(name string) map[infrav1alpha1.ComputeName]bool {
		out := map[infrav1alpha1.ComputeName]bool{}
		for _, c := range decodeTemplate(t, readTemplateRaw(t, name)).Spec.Provides.Compute {
			out[c.Name] = true
		}
		return out
	}
	persistence := func(name string) map[infrav1alpha1.PersistenceName]bool {
		out := map[infrav1alpha1.PersistenceName]bool{}
		for _, p := range decodeTemplate(t, readTemplateRaw(t, name)).Spec.Provides.Persistence {
			out[p.Name] = true
		}
		return out
	}
	if got := persistence("addon"); len(got) != 1 || !got[infrav1alpha1.PersistenceWorkspaceObjects] {
		t.Errorf("addon persistence = %v, want objects in the workspace alone", got)
	}
	for _, name := range databaseAddonTemplates {
		if got := persistence(name); len(got) != 2 || !got[infrav1alpha1.PersistenceWorkspaceObjects] || !got[infrav1alpha1.PersistenceRelationalDatabase] {
			t.Errorf("%s persistence = %v, want objects in the workspace and a relational database", name, got)
		}
	}
	if got := compute("addon-database"); len(got) != 1 || !got[infrav1alpha1.ComputeAddonServer] {
		t.Errorf("addon-database compute = %v, want the add-on server alone (its data reached through verbs)", got)
	}
	if got := compute("addon-backend"); len(got) != 3 || !got[infrav1alpha1.ComputeAddonServer] || !got[infrav1alpha1.ComputeAddonEndpoints] || !got[infrav1alpha1.ComputeBackgroundReconciler] {
		t.Errorf("addon-backend compute = %v, want the add-on server, backend endpoints and a background reconciler", got)
	}
}
