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

package kcp

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	meteringShard   = "railgrid-metering-shard"
	meteringWebhook = "https://railgrid-metering-webhook.railgrid-system.svc:9443/validate"
	meteringAudit   = "http://railgrid-metering-audit.railgrid-system.svc:9444/audit"
)

func withMeteringSpec(p *operatorv1alpha1.Platform) *operatorv1alpha1.Platform {
	p.Spec.Metering = &operatorv1alpha1.PlatformMetering{Image: "ghcr.io/railgrid/contrib-metering:v0.0.13", DefaultPlan: "free"}
	return p
}

func TestRenderMeteringShardConfig(t *testing.T) {
	p := withMeteringSpec(newPlatform(embedded()))
	ca := []byte(testCA)
	config, err := renderMeteringShardConfig(p, "/mnt/metering", ca)
	if err != nil {
		t.Fatal(err)
	}

	var admission struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Plugins    []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"plugins"`
	}
	if err := yaml.UnmarshalStrict([]byte(config.files["admission.yaml"]), &admission); err != nil {
		t.Fatalf("admission.yaml: %v", err)
	}
	if admission.APIVersion != "apiserver.config.k8s.io/v1" || admission.Kind != "AdmissionConfiguration" || len(admission.Plugins) != 1 ||
		admission.Plugins[0].Name != "apis.kcp.io/GlobalValidatingWebhook" || admission.Plugins[0].Path != "/mnt/metering/globalwebhook.yaml" {
		t.Errorf("admission.yaml: %+v", admission)
	}

	var webhook admissionregistrationv1.ValidatingWebhookConfiguration
	if err := yaml.UnmarshalStrict([]byte(config.files["globalwebhook.yaml"]), &webhook); err != nil {
		t.Fatalf("globalwebhook.yaml: %v", err)
	}
	if webhook.APIVersion != "admissionregistration.k8s.io/v1" || webhook.Kind != "ValidatingWebhookConfiguration" || len(webhook.Webhooks) != 1 {
		t.Fatalf("globalwebhook.yaml: %+v", webhook)
	}
	hook := webhook.Webhooks[0]
	if hook.ClientConfig.URL == nil || *hook.ClientConfig.URL != meteringWebhook {
		t.Errorf("webhook URL = %v, want %s", hook.ClientConfig.URL, meteringWebhook)
	}
	if !bytes.Equal(hook.ClientConfig.CABundle, ca) {
		t.Errorf("webhook caBundle is not the internal CA")
	}
	// The CA is base64 in the file, as kube's loader expects bytes.
	if !strings.Contains(config.files["globalwebhook.yaml"], "caBundle: LS0t") {
		t.Errorf("caBundle is not base64 PEM:\n%s", config.files["globalwebhook.yaml"])
	}
	if *hook.FailurePolicy != admissionregistrationv1.Ignore || *hook.TimeoutSeconds != 3 || *hook.SideEffects != admissionregistrationv1.SideEffectClassNone {
		t.Errorf("webhook must fail open, briefly, without side effects: %+v", hook)
	}
	wantRules := []struct{ groups, resources []string }{
		{meteredGroups, []string{"*"}},
		{[]string{"tenancy.kcp.io"}, []string{"workspaces"}},
		{[]string{"apis.kcp.io"}, []string{"apibindings"}},
	}
	if len(hook.Rules) != len(wantRules) {
		t.Fatalf("rules: %+v", hook.Rules)
	}
	for i, want := range wantRules {
		rule := hook.Rules[i]
		if !reflect.DeepEqual(rule.APIGroups, want.groups) || !reflect.DeepEqual(rule.Resources, want.resources) ||
			!reflect.DeepEqual(rule.Operations, []admissionregistrationv1.OperationType{"CREATE", "DELETE"}) ||
			*rule.Scope != admissionregistrationv1.AllScopes {
			t.Errorf("rule %d = %+v, want groups %v resources %v", i, rule, want.groups, want.resources)
		}
	}
	for _, group := range []string{"edges.railgrid.ai", "agents.ai.railgrid.ai"} {
		if !strings.Contains(config.files["globalwebhook.yaml"], group) {
			t.Errorf("globalwebhook.yaml does not meter %s", group)
		}
	}

	var policy auditPolicy
	if err := yaml.UnmarshalStrict([]byte(config.files["audit-policy.yaml"]), &policy); err != nil {
		t.Fatalf("audit-policy.yaml: %v", err)
	}
	var audited []string
	for _, r := range policy.Rules[0].Resources {
		audited = append(audited, r.Group)
	}
	wantAudited := append(append([]string{}, meteredGroups...), "tenancy.kcp.io", "apis.kcp.io")
	if policy.APIVersion != "audit.k8s.io/v1" || policy.Kind != "Policy" || len(policy.Rules) != 2 ||
		policy.Rules[0].Level != "Metadata" || !reflect.DeepEqual(audited, wantAudited) ||
		policy.Rules[1].Level != "None" || len(policy.Rules[1].Resources) != 0 ||
		!reflect.DeepEqual(policy.OmitStages, []string{"RequestReceived", "ResponseStarted"}) {
		t.Errorf("audit-policy.yaml: %+v", policy)
	}

	kubeconfig, err := clientcmd.Load(config.auditKubeconfig)
	if err != nil {
		t.Fatalf("audit kubeconfig: %v", err)
	}
	current := kubeconfig.Contexts[kubeconfig.CurrentContext]
	if current == nil || kubeconfig.Clusters[current.Cluster] == nil || kubeconfig.Clusters[current.Cluster].Server != meteringAudit {
		t.Errorf("audit kubeconfig does not point at the sink:\n%s", config.auditKubeconfig)
	}
	if len(kubeconfig.AuthInfos) != 0 {
		t.Errorf("audit kubeconfig carries a credential:\n%s", config.auditKubeconfig)
	}

	// The hash follows what kcp reads.
	other, err := renderMeteringShardConfig(p, "/elsewhere", ca)
	if err != nil {
		t.Fatal(err)
	}
	if config.hash() == other.hash() {
		t.Error("the hash did not change with the files")
	}
}

func TestMeteringEmbedded(t *testing.T) {
	h := newHarness(t, gatewayKinds)
	p := withMeteringSpec(newPlatform(embedded()))
	assertReady(t, h.reconcile(p))

	var configMap corev1.ConfigMap
	h.get(meteringShard, &configMap)
	assertOwned(t, &configMap)
	if !strings.Contains(configMap.Data["admission.yaml"], "path: "+MeteringShardConfigDir+"/globalwebhook.yaml") ||
		!strings.Contains(configMap.Data["globalwebhook.yaml"], meteringWebhook) || configMap.Data["audit-policy.yaml"] == "" {
		t.Errorf("ConfigMap %s: %v", meteringShard, configMap.Data)
	}
	// The webhook trusts the internal authority, which issues its
	// certificate.
	ca, err := resources.CABundle(context.Background(), h.client, p)
	if err != nil {
		t.Fatal(err)
	}
	var webhook admissionregistrationv1.ValidatingWebhookConfiguration
	if err := yaml.Unmarshal([]byte(configMap.Data["globalwebhook.yaml"]), &webhook); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(webhook.Webhooks[0].ClientConfig.CABundle, ca) {
		t.Error("the webhook's caBundle is not the internal authority")
	}
	var secret corev1.Secret
	h.get(meteringShard, &secret)
	assertOwned(t, &secret)
	if !strings.Contains(string(secret.Data["kubeconfig"]), meteringAudit) {
		t.Errorf("Secret %s: %s", meteringShard, secret.Data["kubeconfig"])
	}

	// Without spec.metering the wiring goes.
	p.Spec.Metering = nil
	assertReady(t, h.reconcile(p))
	if h.exists(meteringShard, &corev1.ConfigMap{}) || h.exists(meteringShard, &corev1.Secret{}) {
		t.Error("the metering ConfigMap or Secret is left without spec.metering")
	}
}

func TestMeteringOperatorShards(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := withMeteringSpec(newPlatform(viaOperator(2)))
	h.reconcile(p)

	if !h.exists(meteringShard, &corev1.ConfigMap{}) || !h.exists(meteringShard, &corev1.Secret{}) {
		t.Fatal("the metering ConfigMap and Secret the shards mount were not written")
	}

	wantArgs := append(append([]any{}, wantAddonClientArgs...), "--admission-control-config-file=/etc/railgrid/metering/admission.yaml")
	wantVolumes := append(append([]any{}, wantAddonClientVolumes...), map[string]any{
		"name": "railgrid-metering", "configMap": map[string]any{"name": meteringShard},
	})
	wantMounts := append(append([]any{}, wantAddonClientMounts...), map[string]any{
		"name": "railgrid-metering", "mountPath": "/etc/railgrid/metering", "readOnly": true,
	})
	wantAudit := map[string]any{
		"policy":  map[string]any{"configMap": map[string]any{"name": meteringShard, "key": "audit-policy.yaml"}},
		"webhook": map[string]any{"configSecretName": meteringShard, "mode": "batch"},
	}
	hashes := map[string]string{}
	for _, obj := range []*unstructured.Unstructured{h.object(rootShardGVK, "railgrid-root"), h.object(shardGVK, "railgrid-shard-1")} {
		spec := obj.Object["spec"].(map[string]any)
		for field, want := range map[string]any{"extraArgs": wantArgs, "extraVolumes": wantVolumes, "extraVolumeMounts": wantMounts, "audit": wantAudit} {
			if !reflect.DeepEqual(spec[field], want) {
				t.Errorf("%s %s spec.%s:\n got %#v\nwant %#v", obj.GetKind(), obj.GetName(), field, spec[field], want)
			}
		}
		hash, _, _ := unstructured.NestedString(spec, meteringHashAnnotationPath...)
		if hash == "" {
			t.Errorf("%s %s has no metering hash on its pod template", obj.GetKind(), obj.GetName())
		}
		hashes[obj.GetName()] = hash
	}
	if hashes["railgrid-root"] != hashes["railgrid-shard-1"] {
		t.Error("the shards carry different hashes of the same files")
	}

	// What the shards read is the operator's: an edit is undone, and the
	// hash stays that of the operator's files.
	var configMap corev1.ConfigMap
	h.get(meteringShard, &configMap)
	configMap.Data["audit-policy.yaml"] = "changed"
	h.update(&configMap)
	h.reconcile(p)
	h.get(meteringShard, &configMap)
	if configMap.Data["audit-policy.yaml"] == "changed" {
		t.Error("an edit of the metering ConfigMap was not undone")
	}
	if hash, _, _ := unstructured.NestedString(h.object(rootShardGVK, "railgrid-root").Object, append([]string{"spec"}, meteringHashAnnotationPath...)...); hash != hashes["railgrid-root"] {
		t.Error("the hash changed although the operator's files did not")
	}

	// Without spec.metering the wiring goes, the hash with it.
	p.Spec.Metering = nil
	h.reconcile(p)
	if h.exists(meteringShard, &corev1.ConfigMap{}) || h.exists(meteringShard, &corev1.Secret{}) {
		t.Error("the metering ConfigMap or Secret is left without spec.metering")
	}
	for _, obj := range []*unstructured.Unstructured{h.object(rootShardGVK, "railgrid-root"), h.object(shardGVK, "railgrid-shard-1")} {
		spec := obj.Object["spec"].(map[string]any)
		if _, ok := spec["audit"]; ok {
			t.Errorf("%s %s keeps spec.audit", obj.GetKind(), obj.GetName())
		}
		if !reflect.DeepEqual(spec["extraArgs"], wantAddonClientArgs) || !reflect.DeepEqual(spec["extraVolumes"], wantAddonClientVolumes) ||
			!reflect.DeepEqual(spec["extraVolumeMounts"], wantAddonClientMounts) {
			t.Errorf("%s %s keeps the metering mount or flag: %#v", obj.GetKind(), obj.GetName(), spec)
		}
		if _, found, _ := unstructured.NestedString(spec, meteringHashAnnotationPath...); found {
			t.Errorf("%s %s keeps the metering hash", obj.GetKind(), obj.GetName())
		}
	}
}

func TestMeteringExternal(t *testing.T) {
	h := newHarness(t, gatewayKinds, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"},
		Data:       map[string][]byte{"admin.kubeconfig": kubeconfig(t, "https://kcp.example.com:6443", nil)},
	})
	p := withMeteringSpec(newPlatform(external()))
	result := h.reconcile(p)
	assertReady(t, result)
	if !strings.Contains(result.Message, MeteringShardConfigDir) || !strings.Contains(result.Message, meteringWebhook) {
		t.Errorf("the message does not tell the administrator about metering: %s", result.Message)
	}

	var configMap corev1.ConfigMap
	h.get(resources.KCPHubMappingsConfigMapName(p), &configMap)
	for _, key := range []string{"admission.yaml", "globalwebhook.yaml", "audit-policy.yaml", "audit-webhook.kubeconfig"} {
		if configMap.Data[key] == "" {
			t.Errorf("the mappings ConfigMap has no %s", key)
		}
	}
	for _, flag := range []string{
		"--admission-control-config-file=/etc/railgrid/metering/admission.yaml",
		"--audit-policy-file=/etc/railgrid/metering/audit-policy.yaml",
		"--audit-webhook-config-file=/etc/railgrid/metering/audit-webhook.kubeconfig",
	} {
		if !strings.Contains(configMap.Data[KCPFlagsKey], flag+"\n") {
			t.Errorf("the flags do not have %s:\n%s", flag, configMap.Data[KCPFlagsKey])
		}
	}
	// An external kcp mounts nothing of the cluster.
	if h.exists(meteringShard, &corev1.ConfigMap{}) || h.exists(meteringShard, &corev1.Secret{}) {
		t.Error("the shard ConfigMap or Secret was written for an external kcp")
	}

	p.Spec.Metering = nil
	result = h.reconcile(p)
	assertReady(t, result)
	h.get(resources.KCPHubMappingsConfigMapName(p), &configMap)
	if _, ok := configMap.Data["admission.yaml"]; ok || strings.Contains(configMap.Data[KCPFlagsKey], "audit") || strings.Contains(result.Message, "metering") {
		t.Errorf("the metering files are left without spec.metering: %v", configMap.Data)
	}
}

// TestRenderMeteringShardConfigAdditionalGroups checks that a custom
// add-on's group named in spec.metering.additionalGroups is metered after
// the first-party ones, once, in the webhook's rules and the audit policy,
// and that naming one changes the hash the shards roll on.
func TestRenderMeteringShardConfigAdditionalGroups(t *testing.T) {
	ca := []byte(testCA)
	plain, err := renderMeteringShardConfig(withMeteringSpec(newPlatform(embedded())), "/mnt/metering", ca)
	if err != nil {
		t.Fatal(err)
	}
	p := withMeteringSpec(newPlatform(embedded()))
	p.Spec.Metering.AdditionalGroups = []string{"custom.example.com", "edges.railgrid.ai", "custom.example.com"}
	config, err := renderMeteringShardConfig(p, "/mnt/metering", ca)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]string{}, meteredGroups...), "custom.example.com")

	var webhook admissionregistrationv1.ValidatingWebhookConfiguration
	if err := yaml.UnmarshalStrict([]byte(config.files["globalwebhook.yaml"]), &webhook); err != nil {
		t.Fatalf("globalwebhook.yaml: %v", err)
	}
	if got := webhook.Webhooks[0].Rules[0].APIGroups; !reflect.DeepEqual(got, want) {
		t.Errorf("webhook groups = %v, want %v", got, want)
	}

	var policy auditPolicy
	if err := yaml.UnmarshalStrict([]byte(config.files["audit-policy.yaml"]), &policy); err != nil {
		t.Fatalf("audit-policy.yaml: %v", err)
	}
	var audited []string
	for _, r := range policy.Rules[0].Resources {
		audited = append(audited, r.Group)
	}
	if wantAudited := append(append([]string{}, want...), "tenancy.kcp.io", "apis.kcp.io"); !reflect.DeepEqual(audited, wantAudited) {
		t.Errorf("audited groups = %v, want %v", audited, wantAudited)
	}

	if plain.hash() == config.hash() {
		t.Error("the hash did not change with an additional group")
	}
	if slices.Contains(meteredGroups, "custom.example.com") {
		t.Error("rendering an additional group changed meteredGroups")
	}
}

// TestMeteredGroupsMatchTheDevLoop keeps meteredGroups equal to the list
// hack/dev/metering.sh configures embedded kcp with for the dev loop, so
// that the two cannot meter different add-ons.
func TestMeteredGroupsMatchTheDevLoop(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "hack", "dev", "metering.sh"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^METERED_GROUPS="([^"]*)"`).FindSubmatch(script)
	if match == nil {
		t.Fatal("hack/dev/metering.sh has no METERED_GROUPS")
	}
	var groups []string
	for _, group := range strings.Split(string(match[1]), ",") {
		groups = append(groups, strings.TrimSpace(group))
	}
	if !reflect.DeepEqual(groups, meteredGroups) {
		t.Errorf("hack/dev/metering.sh meters %v, the operator %v", groups, meteredGroups)
	}
}
