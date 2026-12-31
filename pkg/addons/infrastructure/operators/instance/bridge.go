// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package instance

// Cross-cluster Secret bridging: the BYO OIDC client secret must land as a
// Secret beside the oauth2-proxy pod on the runtime cluster WITHOUT sitting in
// the instance values in clear text, and the per-instance registry pull Secret
// (minted by the Apps add-on at promote) must reach the runtime namespace's default
// ServiceAccount so production pods can pull the private image.
//
// The third is the actions credential: the token another add-on hands to the
// actions-credential verb, which keeps it as this add-on's own tenant Secret
// (infrav1alpha1.ActionsCredentialSecretName) owned by the Instance. The
// controller bridges it beside the development workload, where the overlay
// mounts it.
//
// The tenant side is the record; the runtime copy follows it. A reference the
// tenant clears, a Secret that goes away or stops carrying its key, takes the
// runtime copy (and the default ServiceAccount's imagePullSecrets entry) with
// it on the next reconcile, not only when the Instance is deleted. A runtime
// Secret this add-on did not write is never overwritten or deleted: every
// copy carries the managed-by label and the annotations that map it back to
// its Instance, and the runtime-cluster Secret watch (watch.go) restores one
// that was deleted or edited by hand.
//
// Which tenant Secret the pull and OIDC copies come from is a TYPED reference
// on the Instance — spec.imagePullSecretRef and spec.oidcBridgeSecretRef — not
// from a name this controller derives. The derived names ("<instance>-registry", the
// well-known "cloud-credentials") coupled this provider to the Apps add-on and to
// every BYO tenant by a string nobody validated, which is finding M8 of
// docs/provider-contract-review.md. A ref that names nothing is reported on
// the Instance; it is never resolved by guessing.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// secretGVK is used to Get Secrets via the controller-runtime client
// (tenant side) and shape the bridged Secret (runtime side).
var secretGVK = schema.GroupVersionKind{Version: "v1", Kind: "Secret"}

var (
	secretGVR         = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	namespaceGVR      = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	serviceAccountGVR = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
)

const (
	// oidcClientSecretKey is the key the bridged Secret carries and the RGD's
	// oauth2-proxy reads via secretKeyRef. A BYO tenant puts their client
	// secret under this key in the Secret spec.oidcBridgeSecretRef names.
	oidcClientSecretKey = "oidc_client_secret"

	// dockerConfigKey is the key a kubernetes.io/dockerconfigjson Secret
	// carries, and the only key the pull-secret bridge copies.
	dockerConfigKey = ".dockerconfigjson"

	secretTypeOpaque           = "Opaque"
	secretTypeDockerConfigJSON = "kubernetes.io/dockerconfigjson"
)

// runtimePullSecretName is the name the bridged pull Secret takes in the
// RUNTIME namespace. That namespace belongs to this provider, so the name is
// this provider's to choose and is derived from the instance; only the
// TENANT-side name is a cross-provider fact, and that one comes from
// spec.imagePullSecretRef.
func runtimePullSecretName(instance string) string { return instance + "-registry" }

// secretRefName reads a typed Secret reference off the Instance. An absent
// ref, an absent name and a blank name are all "no reference".
func secretRefName(inst *unstructured.Unstructured, field string) string {
	name, _, _ := unstructured.NestedString(inst.Object, "spec", field, "name")
	return strings.TrimSpace(name)
}

// bridgeSecrets converges the cross-cluster Secrets of this instance on what
// the tenant side says: the registry pull Secret named by
// spec.imagePullSecretRef, the BYO OIDC client secret named by
// spec.oidcBridgeSecretRef when the exposure gate asked for a BYO gate, and
// the actions credential. Each runtime copy is written while its source is
// there and withdrawn when it is not.
//
// The returned condition is the Instance's SecretsBridged report. A reference
// that names a Secret which does not exist, or which lacks the key the
// reference is for, is a tenant-fixable configuration fault: it comes back as
// a False condition, not an error, so the instance still converges and says
// why rather than failing the whole reconcile in a retry loop.
func (c *Controller) bridgeSecrets(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured, bridgeOIDC bool) (*conditionSpec, error) {
	srcNamespace, name := inst.GetNamespace(), inst.GetName()
	ns := kro.RuntimeNamespace(tenant, srcNamespace)
	var cond *conditionSpec
	report := func(next *conditionSpec) {
		if cond == nil {
			cond = next
		}
	}

	if pullRef := secretRefName(inst, "imagePullSecretRef"); pullRef != "" {
		next, err := c.bridgeRegistryPullSecret(ctx, tenantClient, tenant, inst, pullRef)
		if err != nil {
			return nil, err
		}
		report(next)
	} else if err := c.withdrawRegistryPullSecret(ctx, ns, runtimePullSecretName(name)); err != nil {
		return nil, err
	}

	oidcRef := secretRefName(inst, "oidcBridgeSecretRef")
	switch {
	case bridgeOIDC && oidcRef == "":
		if err := c.withdrawRuntimeSecret(ctx, ns, kro.CredentialsSecretName(name)); err != nil {
			return nil, err
		}
		report(secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonBridgeSecretRefMissing,
			"spec.values.oidc.mode is \"byo\" but spec.oidcBridgeSecretRef names no Secret — set it to the Secret in this workspace that holds your client secret under the key "+oidcClientSecretKey))
	case bridgeOIDC:
		next, err := c.bridgeBYOSecret(ctx, tenantClient, tenant, inst, oidcRef)
		if err != nil {
			return nil, err
		}
		report(next)
	default:
		if err := c.withdrawRuntimeSecret(ctx, ns, kro.CredentialsSecretName(name)); err != nil {
			return nil, err
		}
	}

	next, err := c.bridgeActionsCredential(ctx, tenantClient, tenant, inst)
	if err != nil {
		return nil, err
	}
	report(next)

	if cond != nil {
		return cond, nil
	}
	return secretsBridgedCondition(metav1.ConditionTrue, infrav1alpha1.ReasonSecretsBridged, ""), nil
}

// secretsBridgedCondition builds the Instance's SecretsBridged report.
func secretsBridgedCondition(status metav1.ConditionStatus, reason, message string) *conditionSpec {
	return &conditionSpec{condType: infrav1alpha1.ConditionInstanceSecretsBridged, status: status, reason: reason, message: message}
}

// bridgeBYOSecret reads oidc_client_secret out of the Secret
// spec.oidcBridgeSecretRef names and writes it into the runtime per-tenant
// namespace as cloud-credentials-<name>, the name the RGD references. A
// source that is gone or lacks the key withdraws the runtime copy. A nil
// condition means it was bridged.
func (c *Controller) bridgeBYOSecret(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured, ref string) (*conditionSpec, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	secretName := kro.CredentialsSecretName(inst.GetName())
	src := &unstructured.Unstructured{}
	src.SetGroupVersionKind(secretGVK)
	key := types.NamespacedName{Namespace: c.cfg.CredentialsNamespace, Name: ref}
	if err := tenantClient.Get(ctx, key, src); err != nil {
		if apierrors.IsNotFound(err) {
			if err := c.withdrawRuntimeSecret(ctx, ns, secretName); err != nil {
				return nil, err
			}
			return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefNotFound,
				fmt.Sprintf("spec.oidcBridgeSecretRef names Secret %s/%s, which does not exist", c.cfg.CredentialsNamespace, ref)), nil
		}
		return nil, fmt.Errorf("reading OIDC bridge secret %s/%s: %w", c.cfg.CredentialsNamespace, ref, err)
	}

	// Secret.data values are base64 strings over the wire; pass them through
	// verbatim into the bridged Secret's data so we never decode the secret
	// into memory as plaintext.
	data, _, _ := unstructured.NestedStringMap(src.Object, "data")
	encoded, ok := data[oidcClientSecretKey]
	if !ok || encoded == "" {
		if err := c.withdrawRuntimeSecret(ctx, ns, secretName); err != nil {
			return nil, err
		}
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefInvalid,
			fmt.Sprintf("Secret %s/%s has no key %q", c.cfg.CredentialsNamespace, ref, oidcClientSecretKey)), nil
	}
	err := c.putRuntimeSecret(ctx, tenant, inst, runtimeSecret{
		name: secretName, secretType: secretTypeOpaque, data: map[string]string{oidcClientSecretKey: encoded},
	})
	return conflictCondition(err)
}

// bridgeActionsCredential bridges the Secret the actions-credential verb keeps
// for this Instance into the runtime namespace, under the name the
// development overlay mounts. The tenant Secret is optional: none (or one
// written for an earlier Instance of the same name, which kcp has yet to
// collect) withdraws the runtime copy. A nil condition means there was
// nothing to report.
func (c *Controller) bridgeActionsCredential(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured) (*conditionSpec, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	secretName := kro.ActionsCredentialSecretName(inst.GetName())
	src := &unstructured.Unstructured{}
	src.SetGroupVersionKind(secretGVK)
	key := types.NamespacedName{Namespace: c.cfg.CredentialsNamespace, Name: infrav1alpha1.ActionsCredentialSecretName(inst.GetName())}
	if err := tenantClient.Get(ctx, key, src); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, c.withdrawRuntimeSecret(ctx, ns, secretName)
		}
		return nil, fmt.Errorf("reading actions credential %s: %w", key, err)
	}
	data, _, _ := unstructured.NestedStringMap(src.Object, "data")
	encoded := data[kro.ActionsCredentialKey]
	if encoded == "" || !ownedBy(src, inst) {
		return nil, c.withdrawRuntimeSecret(ctx, ns, secretName)
	}
	annotations := map[string]string{}
	if expires := src.GetAnnotations()[infrav1alpha1.ActionsCredentialExpiresAnnotation]; expires != "" {
		annotations[infrav1alpha1.ActionsCredentialExpiresAnnotation] = expires
	}
	err := c.putRuntimeSecret(ctx, tenant, inst, runtimeSecret{
		name: secretName, secretType: secretTypeOpaque,
		data:        map[string]string{kro.ActionsCredentialKey: encoded},
		annotations: annotations,
	})
	return conflictCondition(err)
}

// ownedBy reports whether obj carries an ownerReference to this very
// Instance (by UID, so a recreated Instance of the same name does not inherit
// what its predecessor was handed).
func ownedBy(obj, inst *unstructured.Unstructured) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == instanceGVK.Kind && ref.UID == inst.GetUID() {
			return true
		}
	}
	return false
}

// runtimeSecret is one Secret the bridge keeps in an Instance's runtime
// namespace. data values are base64-encoded strings (Secret .data wire form).
type runtimeSecret struct {
	name        string
	secretType  string
	data        map[string]string
	annotations map[string]string
}

// runtimeObjectConflict is a runtime-cluster object that holds the name this
// add-on needs but was not written by it. It is never adopted.
type runtimeObjectConflict struct {
	kind, namespace, name string
}

func (e *runtimeObjectConflict) Error() string {
	return fmt.Sprintf("%s %s/%s on the runtime cluster was not written by this add-on for this instance; it is left alone", e.kind, e.namespace, e.name)
}

// conflictCondition turns a runtimeObjectConflict into the Instance's
// SecretsBridged report and passes any other error through.
func conflictCondition(err error) (*conditionSpec, error) {
	var conflict *runtimeObjectConflict
	if errors.As(err, &conflict) {
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonRuntimeConflict, conflict.Error()), nil
	}
	return nil, err
}

// managedRuntimeSecret reports whether a runtime Secret is one the bridge
// wrote: only those are overwritten or withdrawn.
func managedRuntimeSecret(obj *unstructured.Unstructured) bool {
	return obj.GetLabels()[kro.LabelManagedBy] == kro.ManagedByValue
}

// putRuntimeSecret creates or converges one bridged Secret in the instance's
// runtime namespace, creating the namespace first (the runtime sync also
// creates it, but a Secret may race ahead of the first sync). A Secret of
// that name the bridge did not write is a runtimeObjectConflict. A converged
// Secret is not written again.
func (c *Controller) putRuntimeSecret(ctx context.Context, tenant string, inst *unstructured.Unstructured, want runtimeSecret) error {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	if err := c.ensureNamespace(ctx, ns, tenant); err != nil {
		return err
	}
	labels := map[string]string{
		kro.LabelTenant:    kro.LabelTenantValue(tenant),
		kro.LabelManagedBy: kro.ManagedByValue,
	}
	annotations := instanceAnnotations(tenant, inst)
	maps.Copy(annotations, want.annotations)
	dataAny := make(map[string]any, len(want.data))
	for k, v := range want.data {
		dataAny[k] = v
	}
	desired := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": want.name, "namespace": ns},
		"type":       want.secretType,
		"data":       dataAny,
	}}
	desired.SetLabels(labels)
	desired.SetAnnotations(annotations)

	secrets := c.cfg.Runtime.Resource(secretGVR).Namespace(ns)
	existing, err := secrets.Get(ctx, want.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, desired, metav1.CreateOptions{})
		if err == nil {
			return nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create runtime secret %s/%s: %w", ns, want.name, err)
		}
		// Someone created it between the Get and the Create: it is ours to
		// converge only if it carries our marks, like any other.
		existing, err = secrets.Get(ctx, want.name, metav1.GetOptions{})
	}
	if err != nil {
		return fmt.Errorf("get runtime secret %s/%s: %w", ns, want.name, err)
	}
	if !managedRuntimeSecret(existing) {
		return &runtimeObjectConflict{kind: "Secret", namespace: ns, name: want.name}
	}
	gotData, _, _ := unstructured.NestedStringMap(existing.Object, "data")
	gotType, _, _ := unstructured.NestedString(existing.Object, "type")
	if gotType == want.secretType && maps.Equal(gotData, want.data) &&
		equalOn(existing.GetLabels(), labels) && maps.Equal(existing.GetAnnotations(), annotations) {
		return nil
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	if _, err := secrets.Update(ctx, desired, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update runtime secret %s/%s: %w", ns, want.name, err)
	}
	return nil
}

// equalOn reports whether got carries every key of want with the same value.
func equalOn(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// withdrawRuntimeSecret deletes a bridged Secret from the runtime namespace.
// NotFound (the namespace may already be gone) is success, and a Secret the
// bridge did not write is left alone.
func (c *Controller) withdrawRuntimeSecret(ctx context.Context, ns, name string) error {
	secrets := c.cfg.Runtime.Resource(secretGVR).Namespace(ns)
	existing, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get runtime secret %s/%s: %w", ns, name, err)
	}
	if !managedRuntimeSecret(existing) {
		return nil
	}
	uid := existing.GetUID()
	err = secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete runtime secret %s/%s: %w", ns, name, err)
	}
	return nil
}

// deleteBridgedSecret removes the per-instance bridged OIDC Secret from the
// runtime per-tenant namespace.
func (c *Controller) deleteBridgedSecret(ctx context.Context, tenant, srcNamespace, name string) error {
	return c.withdrawRuntimeSecret(ctx, kro.RuntimeNamespace(tenant, srcNamespace), kro.CredentialsSecretName(name))
}

// deleteActionsCredential removes the runtime copy of the instance's actions
// credential. The runtime namespace is shared by the tenant namespace's
// instances, so the Secret does not go with the runtime object.
func (c *Controller) deleteActionsCredential(ctx context.Context, tenant, srcNamespace, name string) error {
	return c.withdrawRuntimeSecret(ctx, kro.RuntimeNamespace(tenant, srcNamespace), kro.ActionsCredentialSecretName(name))
}

// bridgeRegistryPullSecret reads the Secret spec.imagePullSecretRef names,
// bridges it into the runtime per-tenant namespace and attaches it to that
// namespace's default ServiceAccount — so every pod there can pull the
// private image, across all components and templates. A source that is gone
// or lacks the key withdraws the runtime copy. A nil condition means it was
// bridged.
//
// A ref that names nothing is reported rather than ignored: an instance that
// says it pulls from a private registry and silently does not is the failure
// that shows up as ImagePullBackOff minutes later, on the runtime cluster the
// tenant cannot see.
func (c *Controller) bridgeRegistryPullSecret(ctx context.Context, tenantClient client.Client, tenant string, inst *unstructured.Unstructured, ref string) (*conditionSpec, error) {
	ns := kro.RuntimeNamespace(tenant, inst.GetNamespace())
	secretName := runtimePullSecretName(inst.GetName())
	src := &unstructured.Unstructured{}
	src.SetGroupVersionKind(secretGVK)
	key := types.NamespacedName{Namespace: c.cfg.CredentialsNamespace, Name: ref}
	if err := tenantClient.Get(ctx, key, src); err != nil {
		if apierrors.IsNotFound(err) {
			if err := c.withdrawRegistryPullSecret(ctx, ns, secretName); err != nil {
				return nil, err
			}
			// The reason is shared with the OIDC bridge Secret. The message's
			// "spec.imagePullSecretRef " prefix is what tells them apart: App
			// Studio hands the pull credential over again on this one only
			// (its controller/project/pull_credential.go), so keep it.
			return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefNotFound,
				fmt.Sprintf("spec.imagePullSecretRef names Secret %s/%s, which does not exist", c.cfg.CredentialsNamespace, ref)), nil
		}
		return nil, fmt.Errorf("reading image pull secret %s/%s: %w", c.cfg.CredentialsNamespace, ref, err)
	}
	// Secret .data is base64 over the wire; pass it through verbatim so the
	// credential is never decoded into memory as plaintext.
	data, _, _ := unstructured.NestedStringMap(src.Object, "data")
	encoded, ok := data[dockerConfigKey]
	if !ok || encoded == "" {
		if err := c.withdrawRegistryPullSecret(ctx, ns, secretName); err != nil {
			return nil, err
		}
		return secretsBridgedCondition(metav1.ConditionFalse, infrav1alpha1.ReasonSecretRefInvalid,
			fmt.Sprintf("Secret %s/%s has no %s", c.cfg.CredentialsNamespace, ref, dockerConfigKey)), nil
	}

	if cond, err := conflictCondition(c.putRuntimeSecret(ctx, tenant, inst, runtimeSecret{
		name: secretName, secretType: secretTypeDockerConfigJSON, data: map[string]string{dockerConfigKey: encoded},
	})); cond != nil || err != nil {
		return cond, err
	}
	if err := c.ensureDefaultSAImagePullSecret(ctx, ns, secretName); err != nil {
		return nil, err
	}
	return nil, nil
}

// withdrawRegistryPullSecret takes a bridged pull Secret away: off the
// default ServiceAccount first, then the Secret itself. The order is what
// lets a pass that finds no Secret stop there — the entry went before it —
// so an Instance without a pull reference costs one read.
func (c *Controller) withdrawRegistryPullSecret(ctx context.Context, ns, secretName string) error {
	existing, err := c.cfg.Runtime.Resource(secretGVR).Namespace(ns).Get(ctx, secretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get runtime pull secret %s/%s: %w", ns, secretName, err)
	}
	if !managedRuntimeSecret(existing) {
		return nil
	}
	if err := c.detachDefaultSAImagePullSecret(ctx, ns, secretName); err != nil {
		return err
	}
	return c.withdrawRuntimeSecret(ctx, ns, secretName)
}

// cleanupRegistryPullSecret removes the bridged pull Secret and detaches it from
// the default ServiceAccount when the instance is deleted. The entry is
// detached even when the Secret is already gone, so finalizing never leaves
// one behind. NotFound is success (the namespace may already be gone).
func (c *Controller) cleanupRegistryPullSecret(ctx context.Context, tenant, srcNamespace, name string) error {
	ns := kro.RuntimeNamespace(tenant, srcNamespace)
	secretName := runtimePullSecretName(name)
	if err := c.detachDefaultSAImagePullSecret(ctx, ns, secretName); err != nil {
		return err
	}
	return c.withdrawRuntimeSecret(ctx, ns, secretName)
}

// detachDefaultSAImagePullSecret removes secretName from the default SA's
// imagePullSecrets (idempotent). A missing namespace/SA is success.
func (c *Controller) detachDefaultSAImagePullSecret(ctx context.Context, ns, secretName string) error {
	sa, err := c.cfg.Runtime.Resource(serviceAccountGVR).Namespace(ns).Get(ctx, "default", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get default serviceaccount in %s: %w", ns, err)
	}
	pullSecrets, _, _ := unstructured.NestedSlice(sa.Object, "imagePullSecrets")
	kept := make([]any, 0, len(pullSecrets))
	changed := false
	for _, ps := range pullSecrets {
		if m, ok := ps.(map[string]any); ok && m["name"] == secretName {
			changed = true
			continue
		}
		kept = append(kept, ps)
	}
	if !changed {
		return nil
	}
	if len(kept) == 0 {
		unstructured.RemoveNestedField(sa.Object, "imagePullSecrets")
	} else if err := unstructured.SetNestedSlice(sa.Object, kept, "imagePullSecrets"); err != nil {
		return err
	}
	if _, err := c.cfg.Runtime.Resource(serviceAccountGVR).Namespace(ns).Update(ctx, sa, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("detach imagePullSecret from default serviceaccount in %s: %w", ns, err)
	}
	return nil
}

// ensureDefaultSAImagePullSecret appends secretName to the namespace's default
// ServiceAccount imagePullSecrets (idempotent), so kubelet applies it to every
// pod in the namespace without per-workload wiring.
func (c *Controller) ensureDefaultSAImagePullSecret(ctx context.Context, ns, secretName string) error {
	sa, err := c.cfg.Runtime.Resource(serviceAccountGVR).Namespace(ns).Get(ctx, "default", metav1.GetOptions{})
	if err != nil {
		// The default SA is created by the control plane shortly after the
		// namespace; a NotFound here just re-queues.
		return fmt.Errorf("get default serviceaccount in %s: %w", ns, err)
	}
	pullSecrets, _, _ := unstructured.NestedSlice(sa.Object, "imagePullSecrets")
	for _, ps := range pullSecrets {
		if m, ok := ps.(map[string]any); ok && m["name"] == secretName {
			return nil
		}
	}
	pullSecrets = append(pullSecrets, map[string]any{"name": secretName})
	if err := unstructured.SetNestedSlice(sa.Object, pullSecrets, "imagePullSecrets"); err != nil {
		return err
	}
	if _, err := c.cfg.Runtime.Resource(serviceAccountGVR).Namespace(ns).Update(ctx, sa, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("attach imagePullSecret to default serviceaccount in %s: %w", ns, err)
	}
	return nil
}
