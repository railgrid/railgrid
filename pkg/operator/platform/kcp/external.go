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
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Keys of the ConfigMap that tells the administrator of an external kcp what
// to configure on it.
const (
	// MappingsKey holds the entries to add to kcp's proxy mapping file.
	MappingsKey = "mappings.yaml"

	// KCPFlagsKey holds the flags kcp has to run with, one per line.
	KCPFlagsKey = "kcp-flags"
)

// externalCAFile is where the mapping entries of an external kcp expect the
// internal authority's certificate, the ConfigMap's resources.CACertKey. It
// is a path on the external kcp, so it is a suggestion: whoever mounts the
// certificate elsewhere changes the entries to match.
const externalCAFile = "/etc/railgrid/hub-ca/" + resources.CACertKey

// The OIDC settings the hub gives an embedded kcp (pkg/hub/kcp/embedded.go,
// and the Makefile's run-kcp). The hub derives a user's kcp identity from
// them, so every kcp of a Platform has exactly these.
const (
	oidcUsernameClaim  = "email"
	oidcUsernamePrefix = "railgrid:"
	oidcGroupsClaim    = "groups"
	oidcGroupsPrefix   = "railgrid:"
)

// cacheAPIsFeatureGate is the feature gate the hub turns on in an embedded
// kcp: without it kcp does not find the add-on a verb is forwarded to.
const cacheAPIsFeatureGate = "--feature-gates=CacheAPIs=true"

// reconcileExternal checks the administrator's kubeconfig, copies it into
// the admin Secret and publishes what their kcp has to be configured with.
func (r *reconciler) reconcileExternal(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	ref := p.Spec.KCP.External.KubeconfigSecretRef

	// A kubeconfig that does not hold up is not handed on, and an external
	// kcp has no Service here.
	p.Status.KCP = nil
	if p.Status.Services != nil {
		p.Status.Services.FrontProxy = nil
	}

	if ref.Name == resources.KCPAdminKubeconfigSecretName(p) {
		return platform.NotReady(ReasonKubeconfigInvalid, fmt.Sprintf(
			"spec.kcp.external.kubeconfigSecretRef names Secret %s, which is the one the operator writes its copy to and deletes with the Platform. Keep the kubeconfig in a Secret of another name",
			ref.Name)), nil
	}

	var source corev1.Secret
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, &source); err != nil {
		if apierrors.IsNotFound(err) {
			return platform.NotReady(ReasonKubeconfigSecretNotFound, fmt.Sprintf(
				"Secret %s/%s, named by spec.kcp.external.kubeconfigSecretRef, does not exist", p.Namespace, ref.Name)), nil
		}
		return platform.Result{}, fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, ref.Name, err)
	}
	raw := source.Data[ref.Key]
	if len(raw) == 0 {
		return platform.NotReady(ReasonKubeconfigSecretKeyMissing, fmt.Sprintf(
			"Secret %s/%s has no value under key %q, named by spec.kcp.external.kubeconfigSecretRef", p.Namespace, ref.Name, ref.Key)), nil
	}
	kubeconfig, problem := normalizeKubeconfig(raw, "")
	if problem != "" {
		return platform.NotReady(ReasonKubeconfigInvalid, fmt.Sprintf(
			"Key %q of Secret %s/%s cannot be used as kcp's admin kubeconfig: %s", ref.Key, p.Namespace, ref.Name, problem)), nil
	}

	if err := r.applyAdminSecret(ctx, p, modeExternal, kubeconfig.data); err != nil {
		return platform.Result{}, err
	}
	setStatus(p, kubeconfig.baseURL, nil)

	// An external kcp mounts nothing of this cluster: what it needs to call
	// metering is in the mappings ConfigMap, and the objects a kcp of the
	// cluster would mount are not kept.
	metering, err := r.meteringConfig(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	if _, err := r.applyMeteringShardConfig(ctx, p, nil); err != nil {
		return platform.Result{}, err
	}

	configMap, err := r.applyMappingsConfigMap(ctx, p, metering)
	if err != nil {
		return platform.Result{}, err
	}

	result := platform.Ready()
	result.Message = fmt.Sprintf("Using the external kcp at %s. The operator cannot configure it: add the entries under key %q of ConfigMap %s/%s "+
		"to its proxy mapping file so that it forwards the hub's paths to %s, with the certificate under %q at %s, "+
		"and run it with the flags under %q. Logins fail until it is",
		kubeconfig.baseURL, MappingsKey, p.Namespace, configMap, resources.HubBackendURL(p), resources.CACertKey, externalCAFile, KCPFlagsKey)
	if metering != nil {
		result.Message += fmt.Sprintf(". For metering, put the files under keys %q, %q, %q and %q of the same ConfigMap in %s on kcp "+
			"(the flags load them from there) and let kcp reach %s and %s; until then nothing is counted or limited",
			resources.MeteringAdmissionConfigKey, resources.MeteringWebhookConfigKey, resources.MeteringAuditPolicyKey, resources.MeteringAuditKubeconfigKey,
			MeteringShardConfigDir, resources.MeteringWebhookURL(p), resources.MeteringAuditURL(p))
	}
	return result, nil
}

// applyMappingsConfigMap publishes what an external kcp needs: the mapping
// entries for the hub, the authority the hub's certificate is verified
// against, the flags that make kcp accept the platform's users and, with
// metering, the files and flags that have kcp call it. It returns the
// ConfigMap's name.
func (r *reconciler) applyMappingsConfigMap(ctx context.Context, p *operatorv1alpha1.Platform, metering *meteringShardConfig) (string, error) {
	ca, err := r.pki.EnsureCA(ctx, p)
	if err != nil {
		return "", err
	}
	mappings, err := renderMappings(hubMappings(resources.HubBackendURL(p), externalCAFile, "", ""))
	if err != nil {
		return "", err
	}
	mappings = "# Entries for kcp's proxy mapping file: a standalone kcp's --miniproxy-mapping-file, a front proxy's --mapping-file.\n" +
		"# A front proxy also needs proxy_client_cert and proxy_client_key on every entry: its own request header client\n" +
		"# certificate will do, the hub does not check it.\n" + mappings

	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.KCPHubMappingsConfigMapName(p)}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, configMap, func() error {
		configMap.Labels = resources.MergeLabels(configMap.Labels, resources.Labels(p, resources.ComponentKCP))
		files, meteringFlags := externalMeteringFiles(metering)
		configMap.Data = map[string]string{
			MappingsKey:         mappings,
			resources.CACertKey: string(ca),
			KCPFlagsKey:         strings.Join(append(externalKCPFlags(p), meteringFlags...), "\n") + "\n",
		}
		for key, value := range files {
			configMap.Data[key] = value
		}
		return nil
	}); err != nil {
		return "", fmt.Errorf("ConfigMap %s: %w", configMap.Name, err)
	}
	return configMap.Name, nil
}

// externalKCPFlags are the flags an external kcp runs with to serve this
// Platform: the issuer in status.identity with the hub's claims and
// prefixes, and the feature gate the add-ons' verbs need.
func externalKCPFlags(p *operatorv1alpha1.Platform) []string {
	flags := []string{cacheAPIsFeatureGate}
	identity := p.Status.Identity
	if identity == nil {
		return flags
	}
	flags = append(flags,
		"--oidc-issuer-url="+identity.IssuerURL,
		"--oidc-client-id="+identity.ClientID,
		"--oidc-username-claim="+oidcUsernameClaim,
		"--oidc-username-prefix="+oidcUsernamePrefix,
		"--oidc-groups-claim="+oidcGroupsClaim,
		"--oidc-groups-prefix="+oidcGroupsPrefix,
	)
	if ref := identity.CASecretRef; ref != nil {
		flags = append(flags, fmt.Sprintf("# --oidc-ca-file=<a file with key %q of Secret %s/%s>", ref.Key, p.Namespace, ref.Name))
	}
	return flags
}
