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
	"encoding/hex"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
)

// The development overlay (utils/backend/kro/devoverlay.go
// synthesizeControlToken) adds the same control-token resources to EVERY
// template with a development block, not just the universal coding sandbox:
// a "<instance>-dev-control" Secret, a "<instance>-dev-token-<hash>" Job
// (one per agent image) and its pods, all labelled with devLabels(template). The universal sandbox keeps the
// Job for the warm cache lifetime; the others give it a 600s TTL. Either way a
// succeeded Job's pods (or the Job itself) have been observed outliving the
// runtime CR without ownerReferences, so finalize removes exactly these
// objects for whichever template the Instance ran. An Instance of a template
// without a development block has none, and the lookups find nothing.

const (
	devTokenComponent      = "railgrid-dev"
	devTokenManagedBy      = "railgrid-infrastructure"
	devTokenJobNameLabel   = "job-name"
	devTokenNameLabel      = "app.kubernetes.io/name"
	devTokenComponentLabel = "app.kubernetes.io/component"
	devTokenManagedByLabel = "app.kubernetes.io/managed-by"
)

var podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
var jobsGVR = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// devTokenSecretName is the overlay's name for an instance's control-token
// Secret.
func devTokenSecretName(instanceName string) string { return instanceName + "-dev-control" }

// isDevTokenJobName reports whether name is a control-token Job of the
// instance: "<instance>-dev-token-<hash of its agent image>" (kro.
// DevTokenJobSuffix), one per agent image the instance ran, or
// "<instance>-dev-token", the name before the hash.
func isDevTokenJobName(instanceName, name string) bool {
	prefix := instanceName + "-dev-token"
	if name == prefix {
		return true
	}
	hash, ok := strings.CutPrefix(name, prefix+"-")
	if !ok || len(hash) != 8 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// cleanupDevTokenPods removes only the control-token Job's pods of this
// instance. The exact job-name plus template/component/manager labels keep
// this cleanup from touching any ordinary application pod or another
// template's.
//
// The boolean is false when matching pods were found and delete requests were
// issued. Callers should requeue and call again before removing their finalizer
// so the finalizer does not claim the runtime namespace is clean too early.
func cleanupDevTokenPods(ctx context.Context, runtime dynamic.Interface, templateName, namespace, instanceName string) (bool, error) {
	if runtime == nil {
		return false, fmt.Errorf("runtime client is unavailable")
	}
	if templateName == "" || namespace == "" || instanceName == "" {
		return true, nil
	}
	pods, err := runtime.Resource(podsGVR).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: devTokenSelector(templateName)})
	if err != nil {
		return false, fmt.Errorf("list development token pods in %s: %w", namespace, err)
	}
	done := true
	for i := range pods.Items {
		name := pods.Items[i].GetName()
		if name == "" || !isDevTokenJobName(instanceName, pods.Items[i].GetLabels()[devTokenJobNameLabel]) {
			continue
		}
		done = false
		if err := runtime.Resource(podsGVR).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete development token pod %s/%s: %w", namespace, name, err)
		}
	}
	return done, nil
}

// devTokenSelector selects the overlay's control-token objects of a
// template; the instance is told by name.
func devTokenSelector(templateName string) string {
	return labels.Set{
		devTokenNameLabel:      templateName,
		devTokenComponentLabel: devTokenComponent,
		devTokenManagedByLabel: devTokenManagedBy,
	}.AsSelector().String()
}

// cleanupDevTokenResources removes the exact control-token resources the
// development overlay gave an instance. The runtime graph normally owns these
// and removes them with the runtime CR; this is the backstop for completed
// Jobs whose pods (or the Job itself) outlive graph teardown. Labels are
// checked before deletion, and an object of that name without them is not
// the overlay's and is left alone.
func cleanupDevTokenResources(ctx context.Context, runtime dynamic.Interface, templateName, namespace, instanceName string) (bool, error) {
	if runtime == nil {
		return false, fmt.Errorf("runtime client is unavailable")
	}
	if templateName == "" || namespace == "" || instanceName == "" {
		return true, nil
	}

	podsDone, err := cleanupDevTokenPods(ctx, runtime, templateName, namespace, instanceName)
	if err != nil {
		return false, err
	}
	jobs, err := runtime.Resource(jobsGVR).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: devTokenSelector(templateName)})
	if err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("list development token Jobs in %s: %w", namespace, err)
	}
	jobDone := true
	if jobs != nil {
		for i := range jobs.Items {
			if !isDevTokenJobName(instanceName, jobs.Items[i].GetName()) {
				continue
			}
			done, err := cleanupDevTokenResource(ctx, runtime, jobsGVR, templateName, namespace, jobs.Items[i].GetName(), "Job")
			if err != nil {
				return false, err
			}
			jobDone = jobDone && done
		}
	}
	secretDone, err := cleanupDevTokenResource(ctx, runtime, secretsGVR, templateName, namespace, devTokenSecretName(instanceName), "Secret")
	if err != nil {
		return false, err
	}
	return podsDone && jobDone && secretDone, nil
}

func cleanupDevTokenResource(ctx context.Context, runtime dynamic.Interface, gvr schema.GroupVersionResource, templateName, namespace, name, kind string) (bool, error) {
	obj, err := runtime.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("get development token %s %s/%s: %w", kind, namespace, name, err)
	}
	if !devTokenLabelsMatch(obj.GetLabels(), templateName) {
		klog.FromContext(ctx).V(2).Info("not the development overlay's object; leaving it", "kind", kind, "namespace", namespace, "name", name)
		return true, nil
	}
	if err := runtime.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("delete development token %s %s/%s: %w", kind, namespace, name, err)
	}
	return false, nil
}

func devTokenLabelsMatch(got map[string]string, templateName string) bool {
	return got[devTokenNameLabel] == templateName &&
		got[devTokenComponentLabel] == devTokenComponent &&
		got[devTokenManagedByLabel] == devTokenManagedBy
}

// instanceTemplateName is the Template an Instance was provisioned from:
// spec.template, else the name the status mirror recorded.
func instanceTemplateName(inst *unstructured.Unstructured) string {
	if inst == nil {
		return ""
	}
	if name, _, _ := unstructured.NestedString(inst.Object, "spec", "template"); name != "" {
		return name
	}
	name, _, _ := unstructured.NestedString(inst.Object, "status", "template")
	return name
}
