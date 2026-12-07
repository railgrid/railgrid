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

package instance

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
)

func devTokenPod(name, namespace, instanceName, templateName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels": map[string]any{
				devTokenNameLabel:      templateName,
				devTokenComponentLabel: devTokenComponent,
				devTokenManagedByLabel: devTokenManagedBy,
				devTokenJobNameLabel:   instanceName + "-dev-token",
			},
		},
	}}
}

func devTokenJob(name, namespace, instanceName, templateName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels": map[string]any{
				devTokenNameLabel:      templateName,
				devTokenComponentLabel: devTokenComponent,
				devTokenManagedByLabel: devTokenManagedBy,
			},
		},
	}}
}

func devTokenSecret(name, namespace, templateName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels": map[string]any{
				devTokenNameLabel:      templateName,
				devTokenComponentLabel: devTokenComponent,
				devTokenManagedByLabel: devTokenManagedBy,
			},
		},
	}}
}

// sandboxTemplate is the platform's universal coding sandbox; the cleanup is
// the same for every template with a development block.
const sandboxTemplate = "universal-coding-sandbox"

func TestCleanupDevTokenPodsIsExactAndTemplateScoped(t *testing.T) {
	ctx := context.Background()
	const (
		namespace    = "railgrid-sandbox-tenant-default"
		instanceName = "run-123"
	)
	matching := devTokenPod("run-123-dev-token-abc", namespace, instanceName, sandboxTemplate)
	wrongJob := devTokenPod("other-dev-token-abc", namespace, "other", sandboxTemplate)
	nonRun := devTokenPod("run-123-dev-token-app", namespace, instanceName, "worker")
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), matching, wrongJob, nonRun)

	done, err := cleanupDevTokenPods(ctx, client, sandboxTemplate, namespace, instanceName)
	if err != nil {
		t.Fatalf("cleanupDevTokenPods() error = %v", err)
	}
	if done {
		t.Fatal("cleanup reported done before a matching pod deletion was observed")
	}
	if _, err := client.Resource(podsGVR).Namespace(namespace).Get(ctx, matching.GetName(), metav1.GetOptions{}); err == nil {
		t.Fatal("matching token pod still exists after deletion request")
	}
	if _, err := client.Resource(podsGVR).Namespace(namespace).Get(ctx, wrongJob.GetName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("wrong-job pod was affected: %v", err)
	}
	if _, err := client.Resource(podsGVR).Namespace(namespace).Get(ctx, nonRun.GetName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("non-run pod was affected: %v", err)
	}

	done, err = cleanupDevTokenPods(ctx, client, sandboxTemplate, namespace, instanceName)
	if err != nil {
		t.Fatalf("second cleanupDevTokenPods() error = %v", err)
	}
	if !done {
		t.Fatal("cleanup did not report complete after matching pod disappeared")
	}
}

// Every template with a development block gets the control-token overlay,
// so an Instance of any of them is cleaned the same way, by its own template
// name.
func TestCleanupDevTokenResourcesCoversEveryDevelopmentTemplate(t *testing.T) {
	ctx := context.Background()
	const namespace = "tenant-default"
	pod := devTokenPod("shop-dev-token-abc", namespace, "shop", "simple-webapp")
	job := devTokenJob("shop-dev-token", namespace, "shop", "simple-webapp")
	secret := devTokenSecret("shop-dev-control", namespace, "simple-webapp")
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), pod, job, secret)

	done, err := cleanupDevTokenResources(ctx, client, "simple-webapp", namespace, "shop")
	if err != nil || done {
		t.Fatalf("cleanupDevTokenResources() = %t, %v; want deletes issued", done, err)
	}
	for _, r := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{{podsGVR, pod.GetName()}, {jobsGVR, job.GetName()}, {secretsGVR, secret.GetName()}} {
		if _, err := client.Resource(r.gvr).Namespace(namespace).Get(ctx, r.name, metav1.GetOptions{}); err == nil {
			t.Fatalf("%s %s survived", r.gvr.Resource, r.name)
		}
	}
	if done, err := cleanupDevTokenResources(ctx, client, "simple-webapp", namespace, "shop"); err != nil || !done {
		t.Fatalf("second cleanupDevTokenResources() = %t, %v; want done", done, err)
	}
}

// A Job or Secret of the overlay's name that does not carry the overlay's
// labels for this template is somebody else's: it is left alone, and it does
// not hold the finalizer.
func TestCleanupDevTokenResourcesLeavesForeignObjects(t *testing.T) {
	ctx := context.Background()
	const namespace = "tenant-default"
	job := devTokenJob("shop-dev-token", namespace, "shop", "another-template")
	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "shop-dev-control", "namespace": namespace},
	}}
	client := runtimeClient(job, secret)

	done, err := cleanupDevTokenResources(ctx, client, "simple-webapp", namespace, "shop")
	if err != nil || !done {
		t.Fatalf("cleanupDevTokenResources() = %t, %v; want done", done, err)
	}
	if _, err := client.Resource(jobsGVR).Namespace(namespace).Get(ctx, job.GetName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("foreign Job was deleted: %v", err)
	}
	if _, err := client.Resource(secretsGVR).Namespace(namespace).Get(ctx, secret.GetName(), metav1.GetOptions{}); err != nil {
		t.Fatalf("foreign Secret was deleted: %v", err)
	}
}

func TestCleanupDevTokenResourcesIsExactAndComplete(t *testing.T) {
	ctx := context.Background()
	const (
		namespace    = "railgrid-sandbox-tenant-default"
		instanceName = "run-123"
	)
	matchingPod := devTokenPod("run-123-dev-token-abc", namespace, instanceName, sandboxTemplate)
	matchingJob := devTokenJob(instanceName+"-dev-token", namespace, instanceName, sandboxTemplate)
	matchingSecret := devTokenSecret(instanceName+"-dev-control", namespace, sandboxTemplate)
	wrongJob := devTokenJob("other-dev-token", namespace, "other", sandboxTemplate)
	wrongSecret := devTokenSecret("other-dev-control", namespace, sandboxTemplate)
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), matchingPod, matchingJob, matchingSecret, wrongJob, wrongSecret)

	done, err := cleanupDevTokenResources(ctx, client, sandboxTemplate, namespace, instanceName)
	if err != nil {
		t.Fatalf("cleanupDevTokenResources() error = %v", err)
	}
	if done {
		t.Fatal("cleanup reported done before matching token resources disappeared")
	}
	for _, resource := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{
		{podsGVR, matchingPod.GetName()},
		{jobsGVR, matchingJob.GetName()},
		{secretsGVR, matchingSecret.GetName()},
	} {
		if _, err := client.Resource(resource.gvr).Namespace(namespace).Get(ctx, resource.name, metav1.GetOptions{}); err == nil {
			t.Fatalf("matching token resource %s/%s still exists", resource.gvr.Resource, resource.name)
		}
	}
	for _, resource := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{
		{jobsGVR, wrongJob.GetName()},
		{secretsGVR, wrongSecret.GetName()},
	} {
		if _, err := client.Resource(resource.gvr).Namespace(namespace).Get(ctx, resource.name, metav1.GetOptions{}); err != nil {
			t.Fatalf("unrelated token resource %s/%s was affected: %v", resource.gvr.Resource, resource.name, err)
		}
	}

	done, err = cleanupDevTokenResources(ctx, client, sandboxTemplate, namespace, instanceName)
	if err != nil {
		t.Fatalf("second cleanupDevTokenResources() error = %v", err)
	}
	if !done {
		t.Fatal("cleanup did not report complete after matching resources disappeared")
	}
}

// Every control-token Job an instance ran is its own, one per agent image,
// and no other instance's is.
func TestIsDevTokenJobName(t *testing.T) {
	for name, want := range map[string]bool{
		"shop-dev-token":                    true,
		"shop-dev-token-0123abcd":           true,
		"shop-dev-token-0123abc":            false,
		"shop-dev-token-0123abcz":           false,
		"shop-dev-token-0123abcd-dev-token": false,
		"shop-2-dev-token-0123abcd":         false,
		"other-dev-token-0123abcd":          false,
	} {
		if got := isDevTokenJobName("shop", name); got != want {
			t.Errorf("isDevTokenJobName(shop, %s) = %v, want %v", name, got, want)
		}
	}
}
