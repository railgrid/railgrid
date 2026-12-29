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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/util/metering"
)

// meteredGroups are the add-on API groups whose creates and deletes
// metering counts and limits. A new add-on group is added here and nowhere
// else: the webhook's rules and the audit policy are both made from it. A
// new kind in a group that is already here needs no change: metering's own
// MeteringConfigs say which kinds count. hack/dev/metering.sh keeps the
// same list for the dev loop. A custom add-on's group is not listed here:
// the Platform names it in spec.metering.additionalGroups.
var meteredGroups = []string{
	"edges.railgrid.ai",
	"code.railgrid.ai",
	"infrastructure.railgrid.ai",
	"ai.railgrid.ai",
	"agents.ai.railgrid.ai",
	"apps.ai.railgrid.ai",
}

// platformMeteredGroups is meteredGroups followed by the Platform's
// spec.metering.additionalGroups, the groups of its custom add-ons, each
// group once and in a stable order so the rendered files, and with them the
// shards' pod template, change only when the list does.
func platformMeteredGroups(p *operatorv1alpha1.Platform) []string {
	groups := slices.Clone(meteredGroups)
	if p.Spec.Metering == nil {
		return groups
	}
	for _, group := range p.Spec.Metering.AdditionalGroups {
		if group != "" && !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
	}
	return groups
}

// meteredKCPResources are kcp's own resources metering sees: workspaces,
// which an organization's workspace count is made of, and apibindings,
// which say what an organization has enabled. Only these resources of their
// groups are sent to the webhook.
var meteredKCPResources = []struct{ group, resource string }{
	{group: "tenancy.kcp.io", resource: "workspaces"},
	{group: "apis.kcp.io", resource: "apibindings"},
}

// MeteringShardConfigDir is where kcp finds the files of the ConfigMap
// resources.MeteringShardConfigName: in a kcp-operator shard's container, in
// the hub's container that embeds kcp, and, as a suggestion, on an external
// kcp. admission.yaml names globalwebhook.yaml by its path in this
// directory, so every kcp that is given the files has to mount them here.
const MeteringShardConfigDir = "/etc/railgrid/metering"

// MeteringAuditSecretKey is the key of the audit webhook's kubeconfig in the
// Secret resources.MeteringShardConfigName. It is "kubeconfig" because
// kcp-operator mounts spec.audit.webhook.configSecretName as a directory and
// passes <directory>/kubeconfig to kcp; the hub's pod projects the key to
// resources.MeteringAuditKubeconfigKey next to the ConfigMap's files.
const MeteringAuditSecretKey = resources.KubeconfigKey

// meteringVolume is the ConfigMap resources.MeteringShardConfigName in a
// kcp-operator shard's pod.
const meteringVolume = "railgrid-metering"

// meteringHashAnnotation is the pod template annotation of a kcp-operator
// shard that carries the hash of the metering files. kcp reads them once, at
// start: a changed hash is a changed pod template, which rolls the shard.
const meteringHashAnnotation = operatorv1alpha1.GroupName + "/metering-shard-config-hash"

// Names in the ValidatingWebhookConfiguration kcp's global webhook plugin
// reads. They are not objects of any cluster; kcp logs them.
const (
	meteringWebhookConfigName = "railgrid-metering"
	meteringWebhookName       = metering.WebhookName
	meteringAuditClusterName  = "metering-audit"
)

// meteringShardConfig is what a kcp is given to call metering.
type meteringShardConfig struct {
	// files are the ConfigMap's: the AdmissionConfiguration, the
	// ValidatingWebhookConfiguration it points at and the audit policy.
	files map[string]string
	// auditKubeconfig is the audit webhook backend's kubeconfig.
	auditKubeconfig []byte
}

// hash changes whenever anything kcp reads changes.
func (c meteringShardConfig) hash() string {
	keys := make([]string, 0, len(c.files))
	for key := range c.files {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	sum := sha256.New()
	for _, key := range keys {
		_, _ = fmt.Fprintf(sum, "%s\x00%s\x00", key, c.files[key])
	}
	sum.Write(c.auditKubeconfig)
	return hex.EncodeToString(sum.Sum(nil))
}

// admissionConfiguration and admissionPlugin are kube's
// apiserver.config.k8s.io/v1 AdmissionConfiguration. The type is not
// imported: its package links the API server library into the operator.
type admissionConfiguration struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Plugins    []admissionPlugin `json:"plugins"`
}

type admissionPlugin struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// auditPolicy, auditPolicyRule and auditGroupResources are kube's
// audit.k8s.io/v1 Policy, for the same reason.
type auditPolicy struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	OmitStages []string          `json:"omitStages"`
	Rules      []auditPolicyRule `json:"rules"`
}

type auditPolicyRule struct {
	Level     string                `json:"level"`
	Resources []auditGroupResources `json:"resources,omitempty"`
}

type auditGroupResources struct {
	Group string `json:"group"`
}

// renderMeteringShardConfig makes the files that have kcp call metering:
// its global validating webhook plugin calls the enforcement webhook at
// resources.MeteringWebhookURL, trusting ca (the internal authority, which
// issues the webhook's certificate), and its audit backend sends to the sink
// at resources.MeteringAuditURL. dir is where the files are in kcp's file
// system. It is the same configuration hack/dev/metering.sh writes for the
// dev loop.
func renderMeteringShardConfig(p *operatorv1alpha1.Platform, dir string, ca []byte) (meteringShardConfig, error) {
	admission, err := yaml.Marshal(admissionConfiguration{
		APIVersion: "apiserver.config.k8s.io/v1",
		Kind:       "AdmissionConfiguration",
		Plugins: []admissionPlugin{{
			Name: "apis.kcp.io/GlobalValidatingWebhook",
			Path: dir + "/" + resources.MeteringWebhookConfigKey,
		}},
	})
	if err != nil {
		return meteringShardConfig{}, err
	}

	rule := func(groups, resources []string) admissionregistrationv1.RuleWithOperations {
		return admissionregistrationv1.RuleWithOperations{
			Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Delete},
			Rule: admissionregistrationv1.Rule{
				APIGroups:   groups,
				APIVersions: []string{"*"},
				Resources:   resources,
				Scope:       ptr.To(admissionregistrationv1.AllScopes),
			},
		}
	}
	groups := platformMeteredGroups(p)
	rules := []admissionregistrationv1.RuleWithOperations{rule(groups, []string{"*"})}
	audited := make([]auditGroupResources, 0, len(groups)+len(meteredKCPResources))
	for _, group := range groups {
		audited = append(audited, auditGroupResources{Group: group})
	}
	for _, r := range meteredKCPResources {
		rules = append(rules, rule([]string{r.group}, []string{r.resource}))
		audited = append(audited, auditGroupResources{Group: r.group})
	}
	// The TypeMeta is set by hand: kcp's loader decodes the file by it,
	// and nothing here goes through a scheme that would set it.
	webhook, err := yaml.Marshal(&admissionregistrationv1.ValidatingWebhookConfiguration{
		TypeMeta:   metav1.TypeMeta{APIVersion: admissionregistrationv1.SchemeGroupVersion.String(), Kind: "ValidatingWebhookConfiguration"},
		ObjectMeta: metav1.ObjectMeta{Name: meteringWebhookConfigName},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{{
			Name: meteringWebhookName,
			ClientConfig: admissionregistrationv1.WebhookClientConfig{
				URL:      ptr.To(resources.MeteringWebhookURL(p)),
				CABundle: ca,
			},
			Rules: rules,
			// Metering that is down, or not installed yet, must not break
			// a tenant's API: the request goes through, and briefly.
			FailurePolicy:           ptr.To(admissionregistrationv1.Ignore),
			TimeoutSeconds:          ptr.To[int32](3),
			SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
			AdmissionReviewVersions: []string{"v1"},
		}},
	})
	if err != nil {
		return meteringShardConfig{}, err
	}

	// Metadata of the metered requests is all the sink reads; everything
	// else is not sent at all.
	policy, err := yaml.Marshal(auditPolicy{
		APIVersion: "audit.k8s.io/v1",
		Kind:       "Policy",
		OmitStages: []string{"RequestReceived", "ResponseStarted"},
		Rules: []auditPolicyRule{
			{Level: "Metadata", Resources: audited},
			{Level: "None"},
		},
	})
	if err != nil {
		return meteringShardConfig{}, err
	}

	// No credential: the sink is a Service of the namespace and
	// authenticates nobody.
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters[meteringAuditClusterName] = &clientcmdapi.Cluster{Server: resources.MeteringAuditURL(p)}
	kubeconfig.Contexts[meteringAuditClusterName] = &clientcmdapi.Context{Cluster: meteringAuditClusterName}
	kubeconfig.CurrentContext = meteringAuditClusterName
	auditKubeconfig, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return meteringShardConfig{}, err
	}

	return meteringShardConfig{
		files: map[string]string{
			resources.MeteringAdmissionConfigKey: string(admission),
			resources.MeteringWebhookConfigKey:   string(webhook),
			resources.MeteringAuditPolicyKey:     string(policy),
		},
		auditKubeconfig: auditKubeconfig,
	}, nil
}

// meteringConfig renders the files for spec.metering, with the internal
// authority as the webhook's CA; nil without spec.metering.
func (r *reconciler) meteringConfig(ctx context.Context, p *operatorv1alpha1.Platform) (*meteringShardConfig, error) {
	if p.Spec.Metering == nil {
		return nil, nil
	}
	ca, err := r.pki.EnsureCA(ctx, p)
	if err != nil {
		return nil, err
	}
	config, err := renderMeteringShardConfig(p, MeteringShardConfigDir, ca)
	if err != nil {
		return nil, fmt.Errorf("rendering kcp's metering configuration: %w", err)
	}
	return &config, nil
}

// applyMeteringShardConfig keeps the ConfigMap and the Secret
// resources.MeteringShardConfigName that a kcp in the cluster mounts to call
// metering, and returns the hash of what they hold. config nil, they are
// deleted and the hash is empty: removing spec.metering takes the wiring
// away with it.
//
// They are written before metering runs, and nothing waits for it: a shard
// that starts before the webhook's Service exists lets every request
// through (failurePolicy Ignore) and drops the audit events, and calls
// metering once it is there.
func (r *reconciler) applyMeteringShardConfig(ctx context.Context, p *operatorv1alpha1.Platform, config *meteringShardConfig) (string, error) {
	name := resources.MeteringShardConfigName(p)
	if config == nil {
		for _, obj := range []client.Object{&corev1.ConfigMap{}, &corev1.Secret{}} {
			if err := r.deleteOwned(ctx, p, name, obj); err != nil {
				return "", err
			}
		}
		return "", nil
	}

	labels := resources.Labels(p, resources.ComponentKCP)
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, configMap, func() error {
		configMap.Labels = resources.MergeLabels(configMap.Labels, labels)
		configMap.Data = config.files
		return nil
	}); err != nil {
		return "", fmt.Errorf("applying ConfigMap %s: %w", name, err)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, labels)
		secret.Data = map[string][]byte{MeteringAuditSecretKey: config.auditKubeconfig}
		return nil
	}); err != nil {
		return "", fmt.Errorf("applying Secret %s: %w", name, err)
	}
	return config.hash(), nil
}

// deleteOwned deletes the object of obj's kind and the given name when the
// Platform controls it. One that is not the Platform's is the
// administrator's, and left alone.
func (r *reconciler) deleteOwned(ctx context.Context, p *operatorv1alpha1.Platform, name string, obj client.Object) error {
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading %T %s/%s: %w", obj, p.Namespace, name, err)
	}
	if !metav1.IsControlledBy(obj, p) {
		return nil
	}
	if err := r.deps.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %T %s/%s: %w", obj, p.Namespace, name, err)
	}
	return nil
}

// withMetering wires a kcp-operator RootShard's or Shard's spec to metering,
// or takes the wiring out when hash is empty. The files of the ConfigMap
// are mounted at MeteringShardConfigDir for admission.yaml; the audit policy
// and the audit webhook's kubeconfig go through kcp-operator's spec.audit,
// which mounts them itself and passes --audit-policy-file and
// --audit-webhook-config-file.
//
// kcp reads all of them once, at start, and a changed ConfigMap or Secret
// does not restart a pod. So their hash is a pod template annotation, set
// through spec.deploymentTemplate, which kcp-operator copies onto the
// Deployment's pod template: a change rolls the shard. The annotation of a
// spec without metering is removed by the caller after the merge (see
// desired.removePaths), since a nil in the merged map would leave empty
// parents behind on every shard that never had metering.
func withMetering(spec map[string]any, p *operatorv1alpha1.Platform, hash string) map[string]any {
	if hash == "" {
		spec["audit"] = nil
		return spec
	}
	name := resources.MeteringShardConfigName(p)
	spec["extraArgs"] = append(spec["extraArgs"].([]any),
		"--admission-control-config-file="+MeteringShardConfigDir+"/"+resources.MeteringAdmissionConfigKey)
	spec["extraVolumes"] = append(spec["extraVolumes"].([]any), map[string]any{
		"name":      meteringVolume,
		"configMap": map[string]any{"name": name},
	})
	spec["extraVolumeMounts"] = append(spec["extraVolumeMounts"].([]any), map[string]any{
		"name":      meteringVolume,
		"mountPath": MeteringShardConfigDir,
		"readOnly":  true,
	})
	spec["audit"] = map[string]any{
		"policy": map[string]any{"configMap": map[string]any{"name": name, "key": resources.MeteringAuditPolicyKey}},
		// Batch: a request never waits for the sink.
		"webhook": map[string]any{"configSecretName": name, "mode": "batch"},
	}
	spec["deploymentTemplate"] = map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{meteringHashAnnotation: hash}},
	}}}
	return spec
}

// meteringHashAnnotationPath is where withMetering puts the hash in a
// shard's spec.
var meteringHashAnnotationPath = []string{"deploymentTemplate", "spec", "template", "metadata", "annotations", meteringHashAnnotation}

// externalMeteringFiles are the metering files for an administrator to give
// an external kcp, keyed by file name, and the flags that load them; both
// empty without spec.metering. The files are expected in
// MeteringShardConfigDir on the external kcp, which is where admission.yaml
// names globalwebhook.yaml.
func externalMeteringFiles(config *meteringShardConfig) (files map[string]string, flags []string) {
	if config == nil {
		return nil, nil
	}
	files = map[string]string{resources.MeteringAuditKubeconfigKey: string(config.auditKubeconfig)}
	for key, value := range config.files {
		files[key] = value
	}
	return files, []string{
		"--admission-control-config-file=" + MeteringShardConfigDir + "/" + resources.MeteringAdmissionConfigKey,
		"--audit-policy-file=" + MeteringShardConfigDir + "/" + resources.MeteringAuditPolicyKey,
		"--audit-webhook-config-file=" + MeteringShardConfigDir + "/" + resources.MeteringAuditKubeconfigKey,
	}
}
