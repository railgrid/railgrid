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

package hub

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform/kcp"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// hubPort is the hub's virtual workspace listener, the backend kcp
	// forwards /services to. webPort is the hub's public listener: the
	// console, published as spec.externalURL. kcpPort is embedded kcp's.
	// metricsPort is the hub's plain-HTTP Prometheus listener, which is not
	// on the Service.
	hubPort     = resources.HubPort
	webPort     = resources.HubWebPort
	kcpPort     = resources.EmbeddedKCPPort
	metricsPort = 9090

	hubPortName     = "https"
	webPortName     = resources.HubWebPortName
	kcpPortName     = resources.EmbeddedKCPPortName
	metricsPortName = "metrics"

	containerName = "hub"

	// hubUID is the user and group the hub image runs as (nobody).
	hubUID = 65534

	// dataVolume is the hub's data directory: with embedded kcp the volume
	// claim template, whose claim is <dataVolume>-<statefulset>-0, and an
	// emptyDir otherwise.
	dataVolume = "data"
	dataMount  = "/data"
	// kcpRootDir is where embedded kcp keeps its data, on the data volume.
	kcpRootDir = dataMount + "/kcp"

	tmpVolume = "tmp"
	tmpMount  = "/tmp"

	hubTLSVolume = "hub-tls"
	hubTLSMount  = resources.HubTLSDir

	kcpTLSVolume = "kcp-tls"
	kcpTLSMount  = "/etc/railgrid/kcp-tls"

	// addonClientVolume is the client certificate embedded kcp presents to
	// the add-ons' servers.
	addonClientVolume = "kcp-addon-client"
	addonClientMount  = "/etc/railgrid/kcp-addon-client"

	// addonTrustVolume is the bundle embedded kcp verifies an add-on's
	// server certificate against: the internal CA and the add-on endpoint
	// CA (resources.KCPAddonTrustConfigMapName).
	addonTrustVolume = "kcp-addon-trust"
	addonTrustMount  = "/etc/railgrid/kcp-addon-trust"

	kcpKubeconfigVolume = "kcp-kubeconfig"
	kcpKubeconfigMount  = "/etc/railgrid/kcp"
	kcpKubeconfigFile   = "kubeconfig"

	// meteringVolume is what embedded kcp reads to call metering: the
	// ConfigMap and the Secret resources.MeteringShardConfigName, projected
	// into the one directory admission.yaml expects them in.
	meteringVolume = "metering"

	identityCAVolume = "identity-ca"
	identityCAMount  = "/etc/railgrid/identity-ca"
	identityCAFile   = "ca.crt"

	notificationSecretVolume = "notification-secret"
	notificationSecretMount  = "/etc/railgrid/notifications"
	notificationSecretFile   = "webhook-secret"

	// systemCertDir is where the hub image keeps the public roots.
	systemCertDir = "/etc/ssl/certs"

	// secretMode makes a mounted Secret readable by the pod's group and by
	// nobody else. It is the fsGroup that gets the hub's user in.
	secretMode = 0o440

	// defaultStorage repeats the API server's default of
	// spec.kcp.embedded.storage for a Platform that did not pass through
	// one, as in a unit test.
	defaultStorage = "20Gi"
)

// Pod template annotations that carry the hash of something the hub reads
// once, at start. A changed hash is a changed template, which rolls the pods.
const (
	annotationHubCertHash            = operatorv1alpha1.GroupName + "/hub-tls-hash"
	annotationKCPCertHash            = operatorv1alpha1.GroupName + "/kcp-tls-hash"
	annotationAddonClientHash        = operatorv1alpha1.GroupName + "/kcp-addon-client-hash"
	annotationKCPKubeconfigHash      = operatorv1alpha1.GroupName + "/kcp-kubeconfig-hash"
	annotationIdentityCAHash         = operatorv1alpha1.GroupName + "/identity-ca-hash"
	annotationNotificationSecretHash = operatorv1alpha1.GroupName + "/notification-secret-hash"
	annotationMeteringHash           = operatorv1alpha1.GroupName + "/metering-shard-config-hash"
)

// hubSpec is spec.hub, empty when unset.
func hubSpec(p *operatorv1alpha1.Platform) operatorv1alpha1.PlatformHub {
	if p.Spec.Hub == nil {
		return operatorv1alpha1.PlatformHub{}
	}
	return *p.Spec.Hub.DeepCopy()
}

// embeddedSpec is spec.kcp.embedded with its defaults.
func embeddedSpec(p *operatorv1alpha1.Platform) operatorv1alpha1.EmbeddedKCP {
	var spec operatorv1alpha1.EmbeddedKCP
	if p.Spec.KCP.Embedded != nil {
		spec = *p.Spec.KCP.Embedded.DeepCopy()
	}
	if spec.Storage.IsZero() {
		spec.Storage = resource.MustParse(defaultStorage)
	}
	return spec
}

// volumeClaimName is the claim embedded kcp keeps its data on.
func volumeClaimName(p *operatorv1alpha1.Platform) string {
	return dataVolume + "-" + resources.HubWorkloadName(p) + "-0"
}

// args is the hub's command line. Every option of the hub is either set
// here, from where the comment says, or deliberately left at the hub's
// default.
func args(p *operatorv1alpha1.Platform, in inputs) []string {
	hub := hubSpec(p)
	identity := p.Status.Identity

	args := []string{
		"--data-dir=" + dataMount,
		"--listen-addr=:" + strconv.Itoa(int(hubPort)),
		"--web-listen-addr=:" + strconv.Itoa(int(webPort)),
		"--metrics-listen-addr=:" + strconv.Itoa(metricsPort),
		"--serving-cert-file=" + hubTLSMount + "/" + resources.TLSCertKey,
		"--serving-key-file=" + hubTLSMount + "/" + resources.TLSKeyKey,
		// The console's address: the identity provider redirects back to
		// it. The API's: the kubeconfigs handed out at login point at it.
		"--external-url=" + p.Spec.ExternalURL,
		"--api-url=" + p.Spec.APIURL,
		"--idp-issuer-url=" + identity.IssuerURL,
		"--idp-client-id=" + identity.ClientID,
	}
	if in.identityCA != nil {
		args = append(args, "--idp-ca-file="+identityCAMount+"/"+identityCAFile)
	}
	if identity.BrowserAuthURL != "" {
		args = append(args, "--idp-browser-auth-url="+identity.BrowserAuthURL)
	}
	// Whichever mode spec.identity is in: the identity sub-reconciler
	// checked them and put them in status.
	if len(identity.LinkVerifiedEmailIssuers) > 0 {
		args = append(args, "--idp-link-verified-email-issuers="+strings.Join(identity.LinkVerifiedEmailIssuers, ","))
	}

	if in.embedded {
		args = append(args,
			// kcp reaches the hub inside the pod. Over loopback the hub
			// also believes the X-Forwarded-For kcp sets, which it would
			// not from the Service's address.
			"--backend-url=https://127.0.0.1:"+strconv.Itoa(int(hubPort)),
			"--embedded-kcp",
			"--kcp-root-dir="+kcpRootDir,
			"--kcp-secure-port="+strconv.Itoa(int(kcpPort)),
			// Every interface: the Service has to reach kcp.
			"--kcp-bind-address=0.0.0.0",
			"--kcp-tls-cert-file="+kcpTLSMount+"/"+resources.TLSCertKey,
			"--kcp-tls-key-file="+kcpTLSMount+"/"+resources.TLSKeyKey,
			// What kcp writes into Workspace objects, for people.
			"--kcp-shard-external-url="+p.Spec.APIURL,
			// What kcp writes into APIExportEndpointSlices, for the
			// add-ons' servers, which are pods.
			"--kcp-shard-virtual-workspace-url="+p.Status.KCP.InternalURL,
			"--kcp-admin-kubeconfig-secret="+p.Namespace+"/"+resources.KCPAdminKubeconfigSecretName(p),
			"--kcp-admin-kubeconfig-server="+p.Status.KCP.InternalURL,
			"--kcp-admin-kubeconfig-ca-file="+kcpTLSMount+"/"+resources.CACertKey,
			// What kcp presents to an add-on's server when it forwards a
			// request, which the internal CA signs, and the bundle it
			// verifies the server by: the internal CA and the add-on
			// endpoint CA.
			"--kcp-addon-client-cert-file="+addonClientMount+"/"+resources.TLSCertKey,
			"--kcp-addon-client-key-file="+addonClientMount+"/"+resources.TLSKeyKey,
			"--kcp-addon-ca-file="+addonTrustMount+"/"+resources.CACertKey,
		)
		if in.meteringHash != "" {
			// kcp's global validating webhook calls metering's
			// enforcement webhook, and its audit backend metering's sink.
			args = append(args,
				"--kcp-admission-config-file="+kcp.MeteringShardConfigDir+"/"+resources.MeteringAdmissionConfigKey,
				"--kcp-audit-policy-file="+kcp.MeteringShardConfigDir+"/"+resources.MeteringAuditPolicyKey,
				"--kcp-audit-webhook-config-file="+kcp.MeteringShardConfigDir+"/"+resources.MeteringAuditKubeconfigKey,
			)
		}
	} else {
		args = append(args,
			"--backend-url="+resources.HubBackendURL(p),
			"--external-kcp-kubeconfig="+kcpKubeconfigMount+"/"+kcpKubeconfigFile,
		)
	}

	if len(in.coreAddons) > 0 {
		args = append(args, "--core-addons="+strings.Join(in.coreAddons, ","))
	}
	if hub.DefaultOrgsPerUser != nil {
		args = append(args, "--default-orgs-per-user="+strconv.Itoa(int(*hub.DefaultOrgsPerUser)))
	}
	if hub.FreeOrgsPerUser != nil {
		args = append(args, "--free-orgs-per-user="+strconv.Itoa(int(*hub.FreeOrgsPerUser)))
	}
	if hub.FreeOrgMembers != nil {
		args = append(args, "--free-org-members="+strconv.Itoa(int(*hub.FreeOrgMembers)))
	}
	// The default plan is metering's unless spec.hub says otherwise; the
	// hub's own default applies without either.
	defaultPlan := hub.MeteringDefaultPlan
	if defaultPlan == "" && p.Spec.Metering != nil {
		defaultPlan = p.Spec.Metering.DefaultPlan
	}
	if defaultPlan != "" {
		args = append(args, "--metering-default-plan="+defaultPlan)
	}
	if len(hub.TrustedProxyCIDRs) > 0 {
		args = append(args, "--trusted-proxy-cidrs="+strings.Join(hub.TrustedProxyCIDRs, ","))
	}
	if hub.DisableTokenLogin {
		args = append(args, "--disable-token-login")
	}
	if t := hub.Telemetry; t != nil {
		if t.Enabled != nil && !*t.Enabled {
			args = append(args, "--telemetry=false")
		}
		if t.InstanceReport != nil && !*t.InstanceReport {
			args = append(args, "--telemetry-instance-report=false")
		}
		if t.URL != "" {
			args = append(args, "--telemetry-url="+t.URL, "--telemetry-website-id="+t.WebsiteID)
		}
	}
	if n := hub.Notifications; n != nil && in.notificationSecret != nil {
		args = append(args,
			"--notification-webhook-url="+n.WebhookURL,
			"--notification-webhook-secret-file="+notificationSecretMount+"/"+notificationSecretFile,
		)
	}
	if managers := managementUsers(p); len(managers) > 0 {
		args = append(args, "--management-users="+strings.Join(managers, ","))
	}
	// One flag per source: a source expression is not the hub's to split.
	// The applications the add-ons' RuntimeClusters serve first, then what
	// the administrator adds; the hub drops a repeat.
	for _, source := range append(slices.Clone(in.appFrameSources), hub.PortalFrameSources...) {
		args = append(args, "--portal-frame-source="+source)
	}
	// The add-ons the hub runs in-process, at /services/<name>.
	args = append(args, hostedArgs(in.hosted)...)
	// Last, so that what the administrator writes wins over the above.
	return append(args, hub.ExtraArgs...)
}

// managementUsers are the platform managers the hub is started with:
// spec.hub.managementUsers, or, when the spec names none, the managed Dex's
// local user while Dex has it. With an external issuer, or with connectors
// configured, there is no such user and an empty spec leaves nobody.
func managementUsers(p *operatorv1alpha1.Platform) []string {
	if hub := p.Spec.Hub; hub != nil && len(hub.ManagementUsers) > 0 {
		return hub.ManagementUsers
	}
	if identity := p.Status.Identity; identity != nil && identity.LocalUserEmail != "" {
		return []string{identity.LocalUserEmail}
	}
	return nil
}

// replicas is how many hub pods run: one with embedded kcp, whatever the
// spec says, because two kcps cannot share a volume.
func replicas(p *operatorv1alpha1.Platform, in inputs) int32 {
	if in.embedded {
		return 1
	}
	return ptr.Deref(hubSpec(p).Replicas, 1)
}

// applyIdentity keeps what the hub's pod runs as when it embeds kcp: a
// ServiceAccount that may read and write the one Secret kcp's admin
// kubeconfig is published in.
func (r *reconciler) applyIdentity(ctx context.Context, p *operatorv1alpha1.Platform) error {
	// The three share a name (resources.HubServiceAccountName and
	// resources.HubRoleName are the same string).
	name := resources.HubRoleName(p)
	labels := resources.Labels(p, resources.ComponentHub)

	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.HubServiceAccountName(p)}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, account, func() error {
		account.Labels = resources.MergeLabels(account.Labels, labels)
		return nil
	}); err != nil {
		return fmt.Errorf("applying ServiceAccount %s/%s: %w", p.Namespace, name, err)
	}

	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, role, func() error {
		role.Labels = resources.MergeLabels(role.Labels, labels)
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			ResourceNames: []string{resources.KCPAdminKubeconfigSecretName(p)},
			Verbs:         []string{"get", "update"},
		}}
		return nil
	}); err != nil {
		return fmt.Errorf("applying Role %s/%s: %w", p.Namespace, name, err)
	}

	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, binding, func() error {
		binding.Labels = resources.MergeLabels(binding.Labels, labels)
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account.Name, Namespace: p.Namespace}}
		return nil
	}); err != nil {
		return fmt.Errorf("applying RoleBinding %s/%s: %w", p.Namespace, name, err)
	}
	return nil
}

// applyService keeps the Service in front of the hub's pods: the hub's two
// listeners and, with embedded kcp, kcp's. It is also the StatefulSet's
// governing Service.
func (r *reconciler) applyService(ctx context.Context, p *operatorv1alpha1.Platform, in inputs) error {
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.HubServiceName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, service, func() error {
		service.Labels = resources.MergeLabels(service.Labels, resources.Labels(p, resources.ComponentHub))
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.Selector = resources.SelectorLabels(p, resources.ComponentHub)
		service.Spec.Ports = []corev1.ServicePort{{
			Name:       hubPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       hubPort,
			TargetPort: intstr.FromString(hubPortName),
		}, {
			Name:       webPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       webPort,
			TargetPort: intstr.FromString(webPortName),
		}}
		if in.embedded {
			service.Spec.Ports = append(service.Spec.Ports, corev1.ServicePort{
				Name:       kcpPortName,
				Protocol:   corev1.ProtocolTCP,
				Port:       kcpPort,
				TargetPort: intstr.FromString(kcpPortName),
			})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Service %s/%s: %w", service.Namespace, service.Name, err)
	}
	return nil
}

// applyDeployment keeps the hub that has a kcp of its own and returns it as
// the cluster has it.
func (r *reconciler) applyDeployment(ctx context.Context, p *operatorv1alpha1.Platform, in inputs) (*appsv1.Deployment, error) {
	labels := resources.Labels(p, resources.ComponentHub)

	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.HubWorkloadName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, deployment, func() error {
		deployment.Labels = resources.MergeLabels(deployment.Labels, labels)
		// A selector cannot be changed. One the cluster does not have yet
		// has no resourceVersion.
		if deployment.ResourceVersion == "" {
			deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, resources.ComponentHub)}
		}
		deployment.Spec.Replicas = ptr.To(replicas(p, in))
		deployment.Spec.Template = podTemplate(p, in, labels, deployment.Spec.Template)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying Deployment %s/%s: %w", deployment.Namespace, deployment.Name, err)
	}
	return deployment, nil
}

// applyStatefulSet keeps the hub that embeds kcp and returns it as the
// cluster has it.
func (r *reconciler) applyStatefulSet(ctx context.Context, p *operatorv1alpha1.Platform, in inputs) (*appsv1.StatefulSet, error) {
	spec := embeddedSpec(p)
	labels := resources.Labels(p, resources.ComponentHub)

	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.HubWorkloadName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, sts, func() error {
		sts.Labels = resources.MergeLabels(sts.Labels, labels)

		// Everything but replicas, the template and a few policies is
		// immutable; the volume claim above all. It is set when the
		// StatefulSet is created and left alone after.
		if sts.ResourceVersion == "" {
			sts.Spec.ServiceName = resources.HubServiceName(p)
			sts.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, resources.ComponentHub)}
			// Parallel, although there is one pod and nothing to order: with
			// OrderedReady a StatefulSet does not replace a pod that is not
			// Ready, so one that crash-loops on a wrong setting would keep
			// its old template after the setting is corrected.
			sts.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
			sts.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{
				ObjectMeta: metav1.ObjectMeta{Name: dataVolume, Labels: labels},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: spec.StorageClassName,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: spec.Storage},
					},
				},
			}}
			// kcp's data is the platform. It outlives the StatefulSet and
			// the Platform: nothing deletes it as a side effect.
			sts.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
				WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
			}
		}

		sts.Spec.Replicas = ptr.To(replicas(p, in))
		sts.Spec.Template = podTemplate(p, in, labels, sts.Spec.Template)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying StatefulSet %s/%s: %w", sts.Namespace, sts.Name, err)
	}
	return sts, nil
}

// podTemplate is the hub's pod. Fields the API server defaults are set to
// those defaults, so that an unchanged spec is an unchanged object. The
// labels and annotations others put on have's metadata are kept.
func podTemplate(p *operatorv1alpha1.Platform, in inputs, labels map[string]string, have corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	hub := hubSpec(p)

	annotations := map[string]string{}
	for k, v := range have.Annotations {
		annotations[k] = v
	}
	for key, hash := range map[string]string{
		annotationHubCertHash:                 in.hubCertHash,
		annotationKCPCertHash:                 in.kcpCertHash,
		annotationAddonClientHash:             in.addonClientCertHash,
		resources.AnnotationKCPAddonTrustHash: in.addonTrustHash,
		annotationKCPKubeconfigHash:           in.kcpKubeconfigHash,
		annotationIdentityCAHash:              in.identityCAHash,
		annotationNotificationSecretHash:      in.notificationSecretHash,
		annotationMeteringHash:                in.meteringHash,
	} {
		if hash == "" {
			delete(annotations, key)
			continue
		}
		annotations[key] = hash
	}
	// The metrics listener is plain HTTP on a port of its own and is found
	// by annotation, not through the Service.
	annotations["prometheus.io/scrape"] = "true"
	annotations["prometheus.io/port"] = strconv.Itoa(metricsPort)
	annotations["prometheus.io/path"] = "/metrics"
	// Which add-ons the pods host, at which hash: a changed add-on rolls the
	// hub, and the add-on controller reads here when the hub serves it.
	if len(in.hosted) > 0 {
		annotations[resources.AnnotationHostedAddons] = hostedHashes(in.hosted)
	} else {
		delete(annotations, resources.AnnotationHostedAddons)
	}

	secretVolume := func(name, secretName string, items ...corev1.KeyToPath) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  secretName,
			Items:       items,
			DefaultMode: ptr.To[int32](secretMode),
		}}}
	}
	configMapVolume := func(name, configMapName string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: configMapName},
		}}}
	}
	readOnly := func(name, path string) corev1.VolumeMount {
		return corev1.VolumeMount{Name: name, MountPath: path, ReadOnly: true}
	}

	volumes := []corev1.Volume{
		{Name: tmpVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		secretVolume(hubTLSVolume, resources.HubServingCertSecretName(p)),
	}
	mounts := []corev1.VolumeMount{
		{Name: dataVolume, MountPath: dataMount},
		{Name: tmpVolume, MountPath: tmpMount},
		readOnly(hubTLSVolume, hubTLSMount),
	}
	ports := []corev1.ContainerPort{
		{Name: hubPortName, ContainerPort: hubPort, Protocol: corev1.ProtocolTCP},
		{Name: webPortName, ContainerPort: webPort, Protocol: corev1.ProtocolTCP},
		{Name: metricsPortName, ContainerPort: metricsPort, Protocol: corev1.ProtocolTCP},
	}
	requests := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("100m"),
		corev1.ResourceMemory: resource.MustParse("256Mi"),
	}

	if in.embedded {
		// The data volume is the StatefulSet's claim.
		volumes = append(volumes,
			secretVolume(kcpTLSVolume, resources.KCPServingCertSecretName(p)),
			secretVolume(addonClientVolume, resources.KCPAddonClientCertSecretName(p)),
			configMapVolume(addonTrustVolume, resources.KCPAddonTrustConfigMapName(p)))
		mounts = append(mounts, readOnly(kcpTLSVolume, kcpTLSMount), readOnly(addonClientVolume, addonClientMount),
			readOnly(addonTrustVolume, addonTrustMount))
		ports = append(ports, corev1.ContainerPort{Name: kcpPortName, ContainerPort: kcpPort, Protocol: corev1.ProtocolTCP})
		if in.meteringHash != "" {
			name := resources.MeteringShardConfigName(p)
			volumes = append(volumes, corev1.Volume{Name: meteringVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{
					{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: name}}},
					{Secret: &corev1.SecretProjection{
						LocalObjectReference: corev1.LocalObjectReference{Name: name},
						Items:                []corev1.KeyToPath{{Key: kcp.MeteringAuditSecretKey, Path: resources.MeteringAuditKubeconfigKey}},
					}},
				},
				DefaultMode: ptr.To[int32](secretMode),
			}}})
			mounts = append(mounts, readOnly(meteringVolume, kcp.MeteringShardConfigDir))
		}
		// kcp and its etcd run in this container too.
		requests = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("250m"),
			corev1.ResourceMemory: resource.MustParse("1Gi"),
		}
	} else {
		volumes = append(volumes,
			// Without kcp the hub keeps nothing; the directory only has
			// to be writable.
			corev1.Volume{Name: dataVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			secretVolume(kcpKubeconfigVolume, in.kcpKubeconfig.Name, corev1.KeyToPath{Key: in.kcpKubeconfig.Key, Path: kcpKubeconfigFile}),
		)
		mounts = append(mounts, readOnly(kcpKubeconfigVolume, kcpKubeconfigMount))
	}
	var env []corev1.EnvVar
	if in.identityCA != nil {
		volumes = append(volumes, secretVolume(identityCAVolume, in.identityCA.Name, corev1.KeyToPath{Key: in.identityCA.Key, Path: identityCAFile}))
		mounts = append(mounts, readOnly(identityCAVolume, identityCAMount))
		// --idp-ca-file reaches kcp's token authenticator only. The hub's own
		// login (its discovery of the issuer and the code exchange) verifies
		// the issuer against the process's roots, so the bundle is added to
		// those as well: Go reads every file of the directories SSL_CERT_DIR
		// lists, after the image's own bundle.
		env = append(env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: systemCertDir + ":" + identityCAMount})
	}
	if in.notificationSecret != nil {
		volumes = append(volumes, secretVolume(notificationSecretVolume, in.notificationSecret.Name, corev1.KeyToPath{Key: in.notificationSecret.Key, Path: notificationSecretFile}))
		mounts = append(mounts, readOnly(notificationSecretVolume, notificationSecretMount))
	}

	for _, h := range in.hosted {
		env, volumes, mounts = mergeHosted(env, volumes, mounts, h)
	}

	containerResources := hub.Resources
	if len(containerResources.Requests) == 0 && len(containerResources.Limits) == 0 && len(containerResources.Claims) == 0 {
		containerResources = corev1.ResourceRequirements{Requests: requests}
	}

	// The hub answers /readyz and /livez without a credential. It serves
	// them once kcp is up and bootstrapped, which with embedded kcp on an
	// empty volume takes minutes: liveness starts counting only after the
	// first answer, fifteen minutes at most.
	probe := func(path string, period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path:   path,
				Port:   intstr.FromString(hubPortName),
				Scheme: corev1.URISchemeHTTPS,
			}},
			TimeoutSeconds:   5,
			PeriodSeconds:    period,
			SuccessThreshold: 1,
			FailureThreshold: failures,
		}
	}

	pod := corev1.PodSpec{
		RestartPolicy:                 corev1.RestartPolicyAlways,
		DNSPolicy:                     corev1.DNSClusterFirst,
		SchedulerName:                 corev1.DefaultSchedulerName,
		TerminationGracePeriodSeconds: ptr.To[int64](60),
		// Only the hub that embeds kcp calls the hosting cluster, to
		// publish kcp's admin kubeconfig.
		AutomountServiceAccountToken: ptr.To(in.embedded),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: ptr.To(true),
			RunAsUser:    ptr.To[int64](hubUID),
			RunAsGroup:   ptr.To[int64](hubUID),
			// The volumes are made readable and writable for the group,
			// since the container cannot chown them as root would.
			FSGroup:             ptr.To[int64](hubUID),
			FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
			SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes: volumes,
		Containers: []corev1.Container{{
			Name:            containerName,
			Image:           resources.Image(p, resources.ComponentHub),
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args:            args(p, in),
			Env:             env,
			Ports:           ports,
			Resources:       containerResources,
			VolumeMounts:    mounts,
			StartupProbe:    probe("/readyz", 5, 180),
			ReadinessProbe:  probe("/readyz", 5, 3),
			LivenessProbe:   probe("/livez", 10, 6),
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: ptr.To(false),
				ReadOnlyRootFilesystem:   ptr.To(true),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			TerminationMessagePath:   corev1.TerminationMessagePathDefault,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		}},
	}
	if in.embedded {
		pod.ServiceAccountName = resources.HubServiceAccountName(p)
		// The API server copies the name into this deprecated field.
		pod.DeprecatedServiceAccount = pod.ServiceAccountName
	}

	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      resources.MergeLabels(have.Labels, labels),
			Annotations: annotations,
		},
		Spec: pod,
	}
}

// volumeDrift says, for the message of a Ready hub, that the spec asks for a
// volume other than the one the StatefulSet was created with; empty when it
// does not.
func volumeDrift(p *operatorv1alpha1.Platform, sts *appsv1.StatefulSet) string {
	if len(sts.Spec.VolumeClaimTemplates) == 0 {
		return ""
	}
	spec := embeddedSpec(p)
	have := sts.Spec.VolumeClaimTemplates[0].Spec
	haveStorage := have.Resources.Requests[corev1.ResourceStorage]

	const cannot = "a StatefulSet's volume claim cannot be changed, so it was not applied"
	switch {
	case haveStorage.Cmp(spec.Storage) != 0:
		return fmt.Sprintf("spec.kcp.embedded.storage is %s and the volume was created with %s: "+cannot+
			". Resize PersistentVolumeClaim %s/%s itself where its storage class allows it",
			spec.Storage.String(), haveStorage.String(), p.Namespace, volumeClaimName(p))
	case spec.StorageClassName != nil && ptr.Deref(have.StorageClassName, "") != *spec.StorageClassName:
		return fmt.Sprintf("spec.kcp.embedded.storageClassName is %q and the volume was created with %q: "+cannot,
			*spec.StorageClassName, ptr.Deref(have.StorageClassName, ""))
	}
	return ""
}
