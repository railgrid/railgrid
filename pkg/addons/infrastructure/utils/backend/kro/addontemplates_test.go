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
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/instancespec"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/networkpolicy"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/secretgen"
)

// The add-on Templates are three plain YAML files that must agree on
// everything that makes an Instance an add-on kcp can reach. A Template
// cannot include another, so these tests are what keeps a fix to one from
// silently missing the others.

// databaseAddonTemplates are the add-on Templates that carry a database.
var databaseAddonTemplates = []string{"addon-database", "addon-backend"}

// readTemplateMap reads a seed Template as plain data.
func readTemplateMap(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := utilyaml.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return obj
}

func readTemplateRaw(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "assets", "templates", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func field(t *testing.T, obj map[string]any, path ...string) any {
	t.Helper()
	v, found, err := unstructured.NestedFieldNoCopy(obj, path...)
	if err != nil || !found {
		t.Fatalf("%s: not found (%v)", strings.Join(path, "."), err)
	}
	return v
}

// graphResources indexes a Template's backendConfig resources by id.
func graphResources(t *testing.T, obj map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, raw := range field(t, obj, "spec", "backendConfig", "resources").([]any) {
		res := raw.(map[string]any)
		out[res["id"].(string)] = res
	}
	return out
}

// withoutDatabase is a flavour's add-on workload with what the database
// adds taken out: the dependency annotation and the database URL.
func withoutDatabase(t *testing.T, deployment map[string]any) map[string]any {
	t.Helper()
	out := deepCopy(t, deployment)
	annotations, _, _ := unstructured.NestedMap(out, "template", "metadata", "annotations")
	if _, ok := annotations["railgrid.ai/database"]; !ok {
		t.Fatal("the add-on workload does not name the database it waits for")
	}
	delete(annotations, "railgrid.ai/database")
	if len(annotations) == 0 {
		unstructured.RemoveNestedField(out, "template", "metadata", "annotations")
	} else if err := unstructured.SetNestedMap(out, annotations, "template", "metadata", "annotations"); err != nil {
		t.Fatal(err)
	}
	containers := field(t, out, "template", "spec", "template", "spec", "containers").([]any)
	addon := containers[0].(map[string]any)
	env := addon["env"].([]any)
	kept := env[:0]
	for _, e := range env {
		if e.(map[string]any)["name"] != "RAILGRID_ADDON_DATABASE_URL" {
			kept = append(kept, e)
		}
	}
	addon["env"] = kept
	return out
}

func deepCopy(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every add-on Template wires the add-on as the addon Template does: the
// same inputs, validation, development component (image, start command,
// reload rules), verbs, Service, TLS passthrough route, status, and the same
// workload but for the database URL and its dependency on the database.
func TestAddonTemplatesShareTheAddonWiring(t *testing.T) {
	base := readTemplateMap(t, "addon")
	baseRes := graphResources(t, base)
	for _, name := range databaseAddonTemplates {
		t.Run(name, func(t *testing.T) {
			flavour := readTemplateMap(t, name)
			same := func(path ...string) {
				t.Helper()
				if got, want := field(t, flavour, path...), field(t, base, path...); !reflect.DeepEqual(got, want) {
					t.Errorf("%s differs from addon.yaml:\n got %s\nwant %s", strings.Join(path, "."), mustJSON(t, got), mustJSON(t, want))
				}
			}
			same("spec", "exposure")
			same("spec", "backend")
			same("spec", "category")
			same("spec", "development", "build")
			same("spec", "development", "components")
			same("spec", "verbs")
			same("spec", "schema", "required")
			same("spec", "schema", "x-kubernetes-validations")
			for _, input := range []string{"name", "image", "port", "secretFiles", "expose", "railgridAddonServingSecret"} {
				same("spec", "schema", "properties", input)
			}
			if got := field(t, flavour, "spec", "development", "scaffold", "repository"); got != field(t, base, "spec", "development", "scaffold", "repository") {
				t.Errorf("scaffold repository = %v, want the add-on scaffold's", got)
			}

			res := graphResources(t, flavour)
			for _, id := range []string{"addonService", "tlsRoute"} {
				if !reflect.DeepEqual(res[id], baseRes[id]) {
					t.Errorf("%s differs from addon.yaml:\n got %s\nwant %s", id, mustJSON(t, res[id]), mustJSON(t, baseRes[id]))
				}
			}
			// Compared as JSON: the copy has JSON's numbers, the YAML int64s.
			if got, want := mustJSON(t, withoutDatabase(t, res["addonDeployment"])), mustJSON(t, baseRes["addonDeployment"]); got != want {
				t.Errorf("addonDeployment differs from addon.yaml beyond the database:\n got %s\nwant %s", got, want)
			}
			baseStatus := field(t, base, "spec", "backendConfig", "status").(map[string]any)
			status := field(t, flavour, "spec", "backendConfig", "status").(map[string]any)
			for key, want := range baseStatus {
				if !reflect.DeepEqual(status[key], want) {
					t.Errorf("status.%s = %v, want addon.yaml's %v", key, status[key], want)
				}
			}
		})
	}
}

// addon-backend is addon-database at the platform level: the backend
// endpoints and the controller are the add-on's own code on its one port.
// The two differ in the scaffold a project starts from, in what they declare
// a project of theirs runs (spec.provides.compute: the endpoints and the
// background reconciler that scaffold starts with) and in how they are
// described and named, nothing else.
func TestAddonBackendIsAddonDatabaseAtRuntime(t *testing.T) {
	strip := func(obj map[string]any) map[string]any {
		out := deepCopy(t, obj)
		unstructured.RemoveNestedField(out, "metadata", "name")
		for _, path := range [][]string{
			{"spec", "displayName"}, {"spec", "description"}, {"spec", "agent"},
			{"spec", "sampleValues"}, {"spec", "instanceCRD"}, {"spec", "development", "scaffold", "ref"},
			{"spec", "provides", "compute"},
		} {
			unstructured.RemoveNestedField(out, path...)
		}
		return out
	}
	database, backend := strip(readTemplateMap(t, "addon-database")), strip(readTemplateMap(t, "addon-backend"))
	if !reflect.DeepEqual(database, backend) {
		t.Fatalf("addon-backend and addon-database differ beyond their scaffold, declared compute and description:\n%s\n%s", mustJSON(t, backend), mustJSON(t, database))
	}
	// The declared compute differs by exactly what the backend scaffold adds.
	names := func(name string) []string {
		var out []string
		for _, c := range field(t, readTemplateMap(t, name), "spec", "provides", "compute").([]any) {
			out = append(out, c.(map[string]any)["name"].(string))
		}
		return out
	}
	if got, want := names("addon-backend"), append(names("addon-database"), "AddonEndpoints", "BackgroundReconciler"); !reflect.DeepEqual(got, want) {
		t.Errorf("addon-backend compute = %v, want addon-database's plus the backend endpoints and the background reconciler %v", got, want)
	}
	kinds := map[string]string{}
	for _, name := range append([]string{"addon"}, databaseAddonTemplates...) {
		kind := field(t, readTemplateMap(t, name), "spec", "instanceCRD", "kind").(string)
		if other, taken := kinds[kind]; taken {
			t.Errorf("%s and %s share the instance kind %s", name, other, kind)
		}
		kinds[kind] = name
	}
}

// containerNamed returns the named container of a graph workload.
func containerNamed(t *testing.T, res map[string]any, name string) map[string]any {
	t.Helper()
	for _, c := range field(t, res, "template", "spec", "template", "spec", "containers").([]any) {
		if m := c.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("%s has no container %s", res["id"], name)
	return nil
}

func envNamed(container map[string]any, name string) map[string]any {
	env, _ := container["env"].([]any)
	for _, e := range env {
		if m := e.(map[string]any); m["name"] == name {
			return m
		}
	}
	return nil
}

// The database flavours give the add-on its own Postgres in both modes: the
// URL from the generated Secret (never a value in the pod spec), the add-on
// created only once Postgres is ready, the data on a claim that goes with
// the Instance, and a policy that admits the add-on's pods alone. The
// development overlay rewrites the add-on's workload and leaves every
// database resource as it is, so the sandbox has a database of its own.
func TestAddonDatabaseTemplatesWireTheDatabase(t *testing.T) {
	dbResources := []string{"dbCredentials", "dbInit", "dbStatefulSet", "dbService", "dbNetworkPolicy"}
	for _, name := range databaseAddonTemplates {
		t.Run(name, func(t *testing.T) {
			rgd, err := buildRGD(decodeTemplate(t, readTemplateRaw(t, name)), testTokens())
			if err != nil {
				t.Fatalf("buildRGD: %v", err)
			}

			// The database survives the overlay: no mode gate on any of it.
			for _, id := range dbResources {
				res := findResource(t, rgd, id)
				if res == nil {
					t.Fatalf("the graph has no %s", id)
				}
				if when, found := res["includeWhen"]; found {
					t.Errorf("%s is gated on %v: the database must run in both modes", id, when)
				}
			}
			if when, _, _ := unstructured.NestedStringSlice(findResource(t, rgd, "addonDeployment"), "includeWhen"); len(when) != 1 || !strings.Contains(when[0], `!= "development"`) {
				t.Errorf("addonDeployment includeWhen = %v, want production only", when)
			}

			for _, id := range []string{"addonDeployment", "addonDevDeployment"} {
				res := findResource(t, rgd, id)
				if res == nil {
					t.Fatalf("the graph has no %s", id)
				}
				url := envNamed(containerNamed(t, res, "addon"), "RAILGRID_ADDON_DATABASE_URL")
				if url == nil {
					t.Fatalf("%s: the add-on has no RAILGRID_ADDON_DATABASE_URL", id)
				}
				if _, literal := url["value"]; literal {
					t.Errorf("%s: RAILGRID_ADDON_DATABASE_URL is a literal value", id)
				}
				ref, _, _ := unstructured.NestedStringMap(url, "valueFrom", "secretKeyRef")
				if ref["name"] != "${dbCredentials.metadata.name}" || ref["key"] != "uri" {
					t.Errorf("%s: RAILGRID_ADDON_DATABASE_URL from %v, want the credentials Secret's uri", id, ref)
				}
				if got, _, _ := unstructured.NestedString(res, "template", "metadata", "annotations", "railgrid.ai/database"); got != "${dbStatefulSet.metadata.name}" {
					t.Errorf("%s does not depend on the database (annotation %q): kro would start it before Postgres", id, got)
				}
				// The policy below admits the add-on by this label; the
				// overlay must keep it on the sandbox.
				if got, _, _ := unstructured.NestedString(res, "template", "spec", "template", "metadata", "labels", "app"); got != "${schema.spec.name}" {
					t.Errorf("%s pods are labelled app=%q, want the label the database admits", id, got)
				}
			}
			// The sandbox's commands never see the URL: only the server does.
			if executor := envNamed(containerNamed(t, findResource(t, rgd, "addonDevDeployment"), "railgrid-exec-runner"), "RAILGRID_ADDON_DATABASE_URL"); executor != nil {
				t.Error("the executor inherited RAILGRID_ADDON_DATABASE_URL")
			}

			sts := findResource(t, rgd, "dbStatefulSet")
			if when, _, _ := unstructured.NestedStringSlice(sts, "readyWhen"); len(when) != 1 || !strings.Contains(when[0], "readyReplicas == dbStatefulSet.spec.replicas") {
				t.Errorf("dbStatefulSet readyWhen = %v, want ready replicas", when)
			}
			probe, _, _ := unstructured.NestedStringSlice(containerNamed(t, sts, "postgres"), "readinessProbe", "exec", "command")
			for _, want := range []string{"pg_isready -q -h 127.0.0.1", "NOT r.rolsuper", "NOT r.rolbypassrls", "d.datdba = r.oid"} {
				if !strings.Contains(strings.Join(probe, " "), want) {
					t.Errorf("Postgres readiness %v lacks %q: it must pass on TCP, once the add-on's role owns its database", probe, want)
				}
			}
			if got, _, _ := unstructured.NestedString(sts, "template", "spec", "persistentVolumeClaimRetentionPolicy", "whenDeleted"); got != "Delete" {
				t.Errorf("the data claim outlives the Instance (whenDeleted %q)", got)
			}
			claims, _, _ := unstructured.NestedSlice(sts, "template", "spec", "volumeClaimTemplates")
			if len(claims) != 1 {
				t.Fatalf("volumeClaimTemplates = %v, want one persistent claim", claims)
			}
			if storage, _, _ := unstructured.NestedString(claims[0].(map[string]any), "spec", "resources", "requests", "storage"); !strings.Contains(storage, "schema.spec.database.size") {
				t.Errorf("claim size %q does not follow database.size", storage)
			}
			podLabels, _, _ := unstructured.NestedStringMap(sts, "template", "spec", "template", "metadata", "labels")
			if podLabels[networkpolicy.OwnIngressLabel] != networkpolicy.OwnIngressValue {
				t.Errorf("Postgres pod labels %v: the workspace-wide policy would admit every pod of the namespace", podLabels)
			}

			// The image's user is the server's superuser, read from its own
			// key; the add-on's role is another, made by the init script,
			// and the add-on's environment never names the superuser's
			// password.
			postgres := containerNamed(t, sts, "postgres")
			if user := envNamed(postgres, "POSTGRES_USER"); user == nil || user["value"] == "addon" {
				t.Errorf("POSTGRES_USER = %v: the image makes it a superuser, so it must not be the add-on's role", user)
			}
			for name, key := range map[string]string{"POSTGRES_PASSWORD": "admin-password", "ADDON_PASSWORD": "password"} {
				ref, _, _ := unstructured.NestedStringMap(envNamed(postgres, name), "valueFrom", "secretKeyRef")
				if ref["name"] != "${dbCredentials.metadata.name}" || ref["key"] != key {
					t.Errorf("Postgres %s from %v, want the credentials Secret's %s", name, ref, key)
				}
			}
			for _, id := range []string{"addonDeployment", "addonDevDeployment"} {
				if raw := mustJSON(t, findResource(t, rgd, id)); strings.Contains(raw, "admin-password") {
					t.Errorf("%s reads the superuser's password", id)
				}
			}
			script, _, _ := unstructured.NestedString(findResource(t, rgd, "dbInit"), "template", "data", "addon-role.sh")
			for _, want := range []string{
				"CREATE ROLE addon LOGIN PASSWORD %L", "WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'addon')",
				"ALTER ROLE addon LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;",
				"CREATE DATABASE addon OWNER addon", "ALTER DATABASE addon OWNER TO addon;", "ON_ERROR_STOP=1",
			} {
				if !strings.Contains(script, want) {
					t.Errorf("the init script lacks %q:\n%s", want, script)
				}
			}
			if strings.Contains(script, "${") {
				t.Error("the init script holds a ${...}: kro would read it as an expression")
			}
			mounted := false
			for _, m := range postgres["volumeMounts"].([]any) {
				mounted = mounted || m.(map[string]any)["mountPath"] == "/docker-entrypoint-initdb.d"
			}
			if !mounted {
				t.Error("the init script is not where the image runs it")
			}
			generated, _, _ := unstructured.NestedStringMap(findResource(t, rgd, "dbCredentials"), "template", "metadata", "annotations")
			for key, want := range map[string]string{
				"admin-password": "random:",
				"password":       "random:",
				"uri":            "template:postgres://addon:{{password}}@",
			} {
				if got := generated[secretgen.AnnotationPrefix+key]; !strings.HasPrefix(got, want) || (key == "uri" && !strings.HasSuffix(got, "/addon?sslmode=disable")) {
					t.Errorf("the credentials Secret generates %s as %q, want %s…", key, got, want)
				}
			}

			policy := findResource(t, rgd, "dbNetworkPolicy")
			selected, _, _ := unstructured.NestedStringMap(policy, "template", "spec", "podSelector", "matchLabels")
			if !reflect.DeepEqual(selected, map[string]string{"app": "${schema.spec.name}-db"}) {
				t.Errorf("the policy selects %v, want the Postgres pods", selected)
			}
			ingress, _, _ := unstructured.NestedSlice(policy, "template", "spec", "ingress")
			if len(ingress) != 1 {
				t.Fatalf("ingress = %v, want one rule", ingress)
			}
			from, _, _ := unstructured.NestedSlice(ingress[0].(map[string]any), "from")
			if len(from) != 1 {
				t.Fatalf("from = %v, want the add-on's pods alone", from)
			}
			peer := from[0].(map[string]any)
			if _, ns := peer["namespaceSelector"]; ns {
				t.Errorf("the policy admits another namespace: %v", peer)
			}
			if admitted, _, _ := unstructured.NestedStringMap(peer, "podSelector", "matchLabels"); !reflect.DeepEqual(admitted, map[string]string{"app": "${schema.spec.name}"}) {
				t.Errorf("the policy admits %v, want the add-on's pods", admitted)
			}

			// The password reaches the Secret through the generator alone.
			creds, _, _ := unstructured.NestedStringMap(findResource(t, rgd, "dbCredentials"), "template", "stringData")
			for _, key := range []string{"password", "uri"} {
				if _, set := creds[key]; set {
					t.Errorf("the graph writes the credentials' %s: kro would see it", key)
				}
			}
			status := mustJSON(t, rgd.Object["spec"].(map[string]any)["schema"].(map[string]any)["status"])
			for _, leak := range []string{"password", ".uri", "stringData", ".data."} {
				if strings.Contains(status, leak) {
					t.Errorf("the status reads %q: %s", leak, status)
				}
			}
		})
	}
}

// The database flavours admit their samples and development Instances like
// the addon Template, default a small Postgres 16, and refuse a change of
// size or version once the Instance exists.
func TestAddonDatabaseTemplatesValues(t *testing.T) {
	for _, name := range databaseAddonTemplates {
		t.Run(name, func(t *testing.T) {
			tmpl := decodeTemplate(t, readTemplateRaw(t, name))
			if err := tmpl.Spec.ValidateDevelopment(); err != nil {
				t.Fatalf("ValidateDevelopment: %v", err)
			}
			if got := tmpl.Annotations["railgrid.ai/immutable-inputs"]; got != "database.size,database.version" {
				t.Errorf("immutable inputs = %q", got)
			}
			contract, err := instancespec.NewContract(tmpl)
			if err != nil {
				t.Fatalf("NewContract: %v", err)
			}
			var sample map[string]any
			if err := json.Unmarshal(tmpl.Spec.SampleValues.Raw, &sample); err != nil {
				t.Fatal(err)
			}
			defaulted, errs := contract.ValidateAndDefault(context.Background(), sample)
			if len(errs) != 0 {
				t.Fatalf("the sample values: %v", errs)
			}
			database, _ := defaulted["database"].(map[string]any)
			if database["size"] != "small" || database["version"] != "16" {
				t.Errorf("database defaults = %v", database)
			}
			if _, errs := contract.ValidateAndDefault(context.Background(), map[string]any{"name": "notes"}); len(errs) == 0 {
				t.Error("an Instance naming no kubeconfig Secret was admitted")
			}
			dev := map[string]any{"name": "notes-dev", "railgridMode": "development", "access": "private"}
			if _, errs := contract.ValidateAndDefault(context.Background(), dev); len(errs) != 0 {
				t.Errorf("a development Instance without a kubeconfig was refused: %v", errs)
			}
			bad := map[string]any{"name": "notes", "secretFiles": map[string]any{"kubeconfig": "k"}, "database": map[string]any{"size": "huge"}}
			if _, errs := contract.ValidateAndDefault(context.Background(), bad); len(errs) == 0 {
				t.Error("an unknown database size was admitted")
			}
		})
	}
}

// A pod that opts out of the workspace-wide isolation policy is open to
// every pod of the cluster unless its own Template's policy selects it:
// every seed Template that sets the label also ships an ingress policy
// selecting that pod.
func TestSeedTemplatesOwnIngressPodsHaveAPolicy(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", "..", "assets", "templates"))
	if err != nil {
		t.Fatal(err)
	}
	optedOut := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		obj := readTemplateMap(t, strings.TrimSuffix(entry.Name(), ".yaml"))
		resources := graphResources(t, obj)
		var policies []map[string]string
		for _, res := range resources {
			if kind, _, _ := unstructured.NestedString(res, "template", "kind"); kind != "NetworkPolicy" {
				continue
			}
			types, _, _ := unstructured.NestedStringSlice(res, "template", "spec", "policyTypes")
			if !slices.Contains(types, "Ingress") {
				continue
			}
			selector, _, _ := unstructured.NestedStringMap(res, "template", "spec", "podSelector", "matchLabels")
			policies = append(policies, selector)
		}
		for id, res := range resources {
			labels, _, _ := unstructured.NestedStringMap(res, "template", "spec", "template", "metadata", "labels")
			if labels[networkpolicy.OwnIngressLabel] != networkpolicy.OwnIngressValue {
				continue
			}
			optedOut++
			selected := false
			for _, selector := range policies {
				matches := len(selector) > 0
				for k, v := range selector {
					matches = matches && labels[k] == v
				}
				selected = selected || matches
			}
			if !selected {
				t.Errorf("%s: %s opts out of the isolation policy but no ingress policy of its Template selects it", entry.Name(), id)
			}
		}
	}
	if optedOut == 0 {
		t.Fatal("no seed Template opts a pod out; the check proves nothing")
	}
}

// The Apps add-on promotes an add-on project like any project: each promotion
// sets a fresh railgridRedeployRevision, which must roll the server's pods
// (even on the same image) and is how the Instance reports the rollout it
// observed. Every add-on Template declares it and stamps it on the pods.
func TestAddonTemplatesTakeTheRolloutRevision(t *testing.T) {
	for _, name := range []string{"addon", "addon-database", "addon-backend"} {
		t.Run(name, func(t *testing.T) {
			tmpl := readTemplateMap(t, name)
			property, _ := field(t, tmpl, "spec", "schema", "properties", "railgridRedeployRevision").(map[string]any)
			if property["default"] != "initial" {
				t.Errorf("railgridRedeployRevision %v, want a string defaulting to initial", property)
			}
			deployment := graphResources(t, tmpl)["addonDeployment"]
			annotations, _ := field(t, deployment, "template", "spec", "template", "metadata", "annotations").(map[string]any)
			if annotations["railgrid.ai/redeploy-revision"] != "${schema.spec.railgridRedeployRevision}" {
				t.Errorf("the server's pods are annotated %v", annotations)
			}
		})
	}
}
