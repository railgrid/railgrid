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

package addon

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/dbprovision"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// customWithDatabase is an add-on outside the catalog that asks for a
// database: it requires no other add-on, which keeps these tests to the
// database.
func customWithDatabase(mutate ...func(*operatorv1alpha1.PlatformAddon)) *operatorv1alpha1.PlatformAddon {
	return testAddon("my-addon", append([]func(*operatorv1alpha1.PlatformAddon){func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.Image = "example.com/my-addon:1"
		a.Spec.Custom = &operatorv1alpha1.CustomAddon{Port: 9000, Database: true}
	}}, mutate...)...)
}

func TestDatabaseIsProvisioned(t *testing.T) {
	const databaseReady = operatorv1alpha1.PlatformAddonConditionDatabaseReady
	h := newHarness(t, customWithDatabase())
	h.reconcile("my-addon")
	h.wantCondition("my-addon", databaseReady, metav1.ConditionFalse, ReasonDatabaseProvisioning)
	if len(h.jobs(componentInit)) != 0 {
		t.Fatal("init ran before the database was there")
	}

	// The add-on's Secret: its own role and database on the admin's server,
	// with the admin's port and parameters, and a password of its own.
	own := &corev1.Secret{}
	h.get("railgrid-addon-my-addon-database", own)
	if !metav1.IsControlledBy(own, h.addon("my-addon")) {
		t.Fatal("the database Secret is not owned by the PlatformAddon")
	}
	password := string(own.Data[dbprovision.PasswordKey])
	u, err := url.Parse(string(own.Data[resources.DatabaseURLKey]))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := u.User.Password(); len(password) != 48 || got != password || password == adminPassword {
		t.Fatalf("password %q in the URL, %q in the Secret", got, password)
	}
	if u.Scheme != "postgres" || u.User.Username() != "railgrid_my_addon" || u.Host != "pg.example.com:5433" ||
		u.Path != "/railgrid_my_addon" || u.RawQuery != "sslmode=require" {
		t.Fatalf("unexpected URL shape: %s://%s@%s%s?%s", u.Scheme, u.User.Username(), u.Host, u.Path, u.RawQuery)
	}

	// The Job: psql from the Platform's Postgres image, every secret taken
	// from a Secret, none of them in the Job itself.
	job := h.oneJob(componentDatabase)
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != resources.DefaultPostgresImage || !strings.Contains(strings.Join(container.Command, " "), "psql") {
		t.Fatalf("container %s %v", container.Image, container.Command)
	}
	env := envOf(container)
	admin := env["ADMIN_DATABASE_URL"].ValueFrom
	if admin == nil || admin.SecretKeyRef.Name != "railgrid-postgres-admin" || admin.SecretKeyRef.Key != resources.DatabaseURLKey {
		t.Fatalf("the admin URL must come from the Platform's Secret: %+v", env["ADMIN_DATABASE_URL"])
	}
	passwordRef := env["ADDON_PASSWORD"].ValueFrom
	if passwordRef == nil || passwordRef.SecretKeyRef.Name != own.Name || passwordRef.SecretKeyRef.Key != dbprovision.PasswordKey {
		t.Fatalf("the add-on's password must come from its Secret: %+v", env["ADDON_PASSWORD"])
	}
	if env["ADDON_ROLE"].Value != "railgrid_my_addon" || env["ADDON_DATABASE"].Value != "railgrid_my_addon" {
		t.Fatalf("env %v", container.Env)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatal("the provisioning pod is not locked down")
	}
	if container.TerminationMessagePolicy != corev1.TerminationMessageReadFile {
		t.Fatal("psql's log may quote the statement that sets the password: it must not be copied into the pod's status")
	}
	mustNotLeak(t, "the provisioning Job", job)
	if strings.Contains(mustJSON(t, job), password) {
		t.Fatal("the provisioning Job contains the add-on's password")
	}
	// Identifiers and the password are quoted by psql and the server.
	for _, want := range []string{`:"role"`, `:'pass'`, `%I`, `\getenv pass ADDON_PASSWORD`} {
		if !strings.Contains(strings.Join(container.Command, " "), want) {
			t.Fatalf("the script lacks %s", want)
		}
	}

	// Unchanged inputs: the same Job, the same password.
	h.reconcile("my-addon")
	h.get("railgrid-addon-my-addon-database", own)
	if string(own.Data[dbprovision.PasswordKey]) != password || h.oneJob(componentDatabase).Name != job.Name {
		t.Fatal("a second pass generated a password or a Job again")
	}

	h.finish(job, batchv1.JobComplete)
	h.reconcile("my-addon")
	h.wantCondition("my-addon", databaseReady, metav1.ConditionTrue, ReasonDatabaseProvisioned)
	h.completeInit("my-addon")
	h.reconcile("my-addon")

	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-my-addon", deployment)
	server := deployment.Spec.Template.Spec.Containers[0]
	ref := envOf(server)[catalog.DefaultCustomDatabaseEnv].ValueFrom
	if ref == nil || ref.SecretKeyRef.Name != own.Name || ref.SecretKeyRef.Key != resources.DatabaseURLKey {
		t.Fatalf("%s %+v", catalog.DefaultCustomDatabaseEnv, envOf(server)[catalog.DefaultCustomDatabaseEnv])
	}
	if server.Image != "example.com/my-addon:1" || server.Ports[0].ContainerPort != 9000 {
		t.Fatalf("custom add-on runs %s on %v", server.Image, server.Ports)
	}
	mustNotLeak(t, "the Deployment", deployment)
	mustNotLeak(t, "the PlatformAddon's status", h.addon("my-addon").Status)

	// A new host for the server is a new URL and a new Job; the password stays.
	adminSecret := &corev1.Secret{}
	h.get("railgrid-postgres-admin", adminSecret)
	adminSecret.Data[resources.DatabaseURLKey] = []byte("postgresql://admin:" + adminPassword + "@other.example.com")
	if err := h.client.Update(t.Context(), adminSecret); err != nil {
		t.Fatal(err)
	}
	h.reconcile("my-addon")
	h.get("railgrid-addon-my-addon-database", own)
	if got := string(own.Data[resources.DatabaseURLKey]); got != "postgresql://railgrid_my_addon:"+password+"@other.example.com/railgrid_my_addon" {
		t.Fatal("the add-on's URL did not follow the admin URL")
	}
	if moved := h.oneJob(componentDatabase); moved.Name == job.Name {
		t.Fatal("a changed server did not run provisioning again")
	}
	h.wantCondition("my-addon", databaseReady, metav1.ConditionFalse, ReasonDatabaseProvisioning)
}

func TestDatabaseProvisioningFailureAndAdminURL(t *testing.T) {
	const databaseReady = operatorv1alpha1.PlatformAddonConditionDatabaseReady

	t.Run("failed Job", func(t *testing.T) {
		h := newHarness(t, customWithDatabase())
		h.reconcile("my-addon")
		job := h.oneJob(componentDatabase)
		// A pod's message is not shown for this Job, whatever it says.
		if err := h.client.Create(t.Context(), &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "p", Labels: map[string]string{jobrunner.NameLabel: job.Name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 3, Message: "LINE 1: ALTER ROLE x PASSWORD 'leak'"}},
			}}},
		}); err != nil {
			t.Fatal(err)
		}
		h.finish(job, batchv1.JobFailed)
		if result := h.reconcile("my-addon"); result.RequeueAfter != jobrunner.RetryInterval {
			t.Fatalf("got %v", result)
		}
		condition := h.wantCondition("my-addon", databaseReady, metav1.ConditionFalse, ReasonDatabaseProvisioningFailed)
		if strings.Contains(condition.Message, "leak") || !strings.Contains(condition.Message, "kubectl logs job/"+job.Name) {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
	})

	for name, value := range map[string]string{
		"no URL":      "",
		"not a URL":   "postgres://admin:" + adminPassword + "@%zz/x",
		"wrong kind":  "mysql://admin:" + adminPassword + "@db.example.com/x",
		"host absent": "postgres:///x?password=" + adminPassword,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, customWithDatabase(), secret("railgrid-postgres-admin", map[string]string{resources.DatabaseURLKey: value}))
			h.reconcile("my-addon")
			h.wantCondition("my-addon", databaseReady, metav1.ConditionFalse, ReasonAdminDatabaseNotReady)
			mustNotLeak(t, "the PlatformAddon's status", h.addon("my-addon").Status)
			if len(h.jobs(componentDatabase)) != 0 {
				t.Fatal("provisioning ran without a usable admin URL")
			}
		})
	}
}

func TestDatabaseBroughtByTheUser(t *testing.T) {
	const databaseReady = operatorv1alpha1.PlatformAddonConditionDatabaseReady
	own := func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "mine", Key: "dsn"}
	}

	h := newHarness(t, customWithDatabase(own))
	h.reconcile("my-addon")
	h.wantCondition("my-addon", databaseReady, metav1.ConditionFalse, ReasonDatabaseSecretNotReady)

	h = newHarness(t, customWithDatabase(own), secret("mine", map[string]string{"dsn": "postgres://u:p@h/d"}))
	h.reconcile("my-addon")
	h.wantCondition("my-addon", databaseReady, metav1.ConditionTrue, ReasonDatabaseProvided)
	if len(h.jobs(componentDatabase)) != 0 || h.exists("railgrid-addon-my-addon-database", &corev1.Secret{}) {
		t.Fatal("a database was provisioned although the user brought one")
	}
	h.completeInit("my-addon")
	h.reconcile("my-addon")
	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-my-addon", deployment)
	ref := envOf(deployment.Spec.Template.Spec.Containers[0])[catalog.DefaultCustomDatabaseEnv].ValueFrom
	if ref == nil || ref.SecretKeyRef.Name != "mine" || ref.SecretKeyRef.Key != "dsn" {
		t.Fatalf("%s %+v", catalog.DefaultCustomDatabaseEnv, ref)
	}

	// An add-on without a database takes none.
	h = newHarness(t, testAddon("edges", own))
	h.reconcile("edges")
	h.wantCondition("edges", databaseReady, metav1.ConditionFalse, ReasonInvalidSpec)
	h = newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	h.wantCondition("edges", databaseReady, metav1.ConditionTrue, ReasonNoDatabase)
}

func TestDatabaseIdentifierAndImage(t *testing.T) {
	addon := testAddon("My-Addon.x")
	if got := databaseIdentifier(addon); got != "railgrid_my_addon_x" {
		t.Fatalf("got %q", got)
	}
	addon.Spec.PlatformRef.Name = strings.Repeat("p", 60)
	long := databaseIdentifier(addon)
	other := testAddon("my-addon-y")
	other.Spec.PlatformRef.Name = addon.Spec.PlatformRef.Name
	if len(long) != dbprovision.MaxIdentifierLength || long == databaseIdentifier(other) {
		t.Fatalf("long names must be cut to %d and stay distinct: %q", dbprovision.MaxIdentifierLength, long)
	}
	if strings.ContainsFunc(long, func(c rune) bool { return !slices.Contains([]rune("abcdefghijklmnopqrstuvwxyz0123456789_"), c) }) {
		t.Fatalf("unexpected character in %q", long)
	}

	p := platform()
	p.Spec.Database.Managed = &operatorv1alpha1.ManagedDatabase{Image: "postgres:16"}
	if got := resources.PostgresImage(p); got != "postgres:16" {
		t.Fatalf("got %q", got)
	}
	p.Spec.Images = map[string]string{resources.ComponentPostgres: "mirror/postgres:17"}
	if got := resources.PostgresImage(p); got != "mirror/postgres:17" {
		t.Fatalf("got %q", got)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
