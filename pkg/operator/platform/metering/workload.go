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

package metering

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// meteringUID is the nonroot user of contrib-metering's distroless
	// image.
	meteringUID = 65532

	// kubeconfigDir is where every container finds metering's kubeconfig,
	// and tlsDir where the webhook finds its certificate.
	kubeconfigDir = "/var/run/metering"
	tlsDir        = "/tls"

	// metricsPort is the plain-HTTP /metrics listener of the webhook and
	// the audit sink, whose serving ports are TLS or a sink. The controller
	// serves /metrics on its own port.
	metricsPort int32 = 9090

	// inputsHashAnnotation, on a pod template, is a hash of the Secrets its
	// pods read, so that a changed one replaces them.
	inputsHashAnnotation = operatorv1alpha1.GroupName + "/inputs-hash"

	// initTimeout bounds how long init waits for the workspace and its
	// self-bindings; the pod is restarted after it.
	initTimeout = "2m"

	// adminTokenEnv is where init and the controller read the operator
	// API's token, and the Stripe variables where the controller reads
	// billing's credentials.
	adminTokenEnv          = "METERING_ADMIN_TOKEN"
	databaseEnv            = "DB_DSN"
	stripeAPIKeyEnv        = "STRIPE_API_KEY"
	stripeWebhookSecretEnv = "STRIPE_WEBHOOK_SECRET"
)

// workload is one of metering's three programs: its Deployment, its Service
// and its pod.
type workload struct {
	name      string
	component string
	replicas  int32
	// recreate stops the old pod before the new one starts: the
	// controller's aggregator and counters are process state, and two of
	// them would count twice.
	recreate bool
	port     corev1.ContainerPort
	// inputsHash is the hash of what the pods read from Secrets.
	inputsHash string
	pod        corev1.PodSpec
	// annotations are the pod template's scrape annotations.
	annotations map[string]string
}

// workloads are metering's controller, enforcement webhook and audit sink.
func workloads(p *operatorv1alpha1.Platform, in inputs) []workload {
	spec := p.Spec.Metering
	kubeconfigEnv := corev1.EnvVar{Name: "KUBECONFIG", Value: kubeconfigDir + "/" + resources.KubeconfigKey}
	adminToken := corev1.EnvVar{Name: adminTokenEnv, ValueFrom: secretKey(resources.MeteringAdminTokenSecretName(p), resources.MeteringAdminTokenKey)}
	kubeconfigMount := corev1.VolumeMount{Name: "kubeconfig", MountPath: kubeconfigDir, ReadOnly: true}
	kubeconfigVolume := corev1.Volume{Name: "kubeconfig", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
		SecretName:  resources.MeteringKubeconfigSecretName(p),
		Items:       []corev1.KeyToPath{{Key: resources.KubeconfigKey, Path: resources.KubeconfigKey}},
		DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
	}}}
	modest := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
	}

	// The controller, after init.
	initArgs := []string{
		"init",
		"--workspace-path=" + WorkspacePath,
		"--portal-url=" + resources.MeteringControllerURL(p),
		"--webhook-url=" + resources.MeteringWebhookURL(p),
		"--audit-url=" + resources.MeteringAuditURL(p),
		"--version=" + imageVersion(spec.Image),
		"--timeout=" + initTimeout,
	}
	controllerArgs := []string{
		"controller",
		"--listen=:" + strconv.Itoa(int(resources.MeteringControllerPort)),
		"--boundary-workspacetype-path=" + WorkspacePath,
	}
	if spec.DefaultPlan != "" {
		controllerArgs = append(controllerArgs, "--default-plan="+spec.DefaultPlan)
	}
	// The URL is expanded by the kubelet from the environment, which takes
	// it from its Secret: it is in no object the operator writes.
	controllerArgs = append(controllerArgs, "--db-dsn=$("+databaseEnv+")")
	controllerEnv := []corev1.EnvVar{
		kubeconfigEnv,
		adminToken,
		{Name: databaseEnv, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: in.database.DeepCopy()}},
	}
	if billing := spec.Billing; billing != nil {
		// Billing needs the stripe usage backend too: it is what gives an
		// account its Stripe customer.
		returnURL := billing.ReturnURL
		if returnURL == "" {
			returnURL = p.Spec.ExternalURL
		}
		controllerArgs = append(controllerArgs, "--backend=stripe", "--billing=stripe", "--billing-return-url="+returnURL)
		if billing.ResyncInterval != nil {
			controllerArgs = append(controllerArgs, "--billing-resync-interval="+billing.ResyncInterval.Duration.String())
		}
		controllerEnv = append(controllerEnv,
			corev1.EnvVar{Name: stripeAPIKeyEnv, ValueFrom: secretKey(billing.SecretRef.Name, billingAPIKeyKey)},
			corev1.EnvVar{Name: stripeWebhookSecretEnv, ValueFrom: secretKey(billing.SecretRef.Name, billingWebhookSecretKey)},
		)
	} else {
		controllerArgs = append(controllerArgs, "--backend=noop", "--billing=off")
	}
	controllerArgs = append(controllerArgs, spec.ExtraArgs...)

	controllerPort := corev1.ContainerPort{Name: "http", ContainerPort: resources.MeteringControllerPort, Protocol: corev1.ProtocolTCP}
	initContainer := container("init", spec.Image, initArgs)
	initContainer.Env = []corev1.EnvVar{kubeconfigEnv, adminToken}
	initContainer.VolumeMounts = []corev1.VolumeMount{kubeconfigMount}
	// init writes no termination message: the end of its log is what says
	// why it failed.
	initContainer.TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
	initContainer.Resources = modest
	controller := container("controller", spec.Image, controllerArgs)
	controller.Env = controllerEnv
	controller.Ports = []corev1.ContainerPort{controllerPort}
	controller.VolumeMounts = []corev1.VolumeMount{kubeconfigMount}
	controller.Resources = spec.Resources
	setProbes(&controller, controllerPort.Name, corev1.URISchemeHTTP)

	// The enforcement webhook.
	webhookPort := corev1.ContainerPort{Name: "https", ContainerPort: resources.MeteringWebhookPort, Protocol: corev1.ProtocolTCP}
	metrics := corev1.ContainerPort{Name: "metrics", ContainerPort: metricsPort, Protocol: corev1.ProtocolTCP}
	webhook := container("webhook", spec.Image, []string{
		"webhook",
		"--listen=:" + strconv.Itoa(int(resources.MeteringWebhookPort)),
		"--tls-cert-file=" + tlsDir + "/" + resources.TLSCertKey,
		"--tls-private-key-file=" + tlsDir + "/" + resources.TLSKeyKey,
		"--workspace-path=" + WorkspacePath,
		// Metering that is down or degraded must not break a tenant's API.
		"--fail-open=true",
		"--metrics-listen=:" + strconv.Itoa(int(metricsPort)),
	})
	webhook.Env = []corev1.EnvVar{kubeconfigEnv}
	webhook.Ports = []corev1.ContainerPort{webhookPort, metrics}
	webhook.VolumeMounts = []corev1.VolumeMount{kubeconfigMount, {Name: "tls", MountPath: tlsDir, ReadOnly: true}}
	webhook.Resources = modest
	setProbes(&webhook, webhookPort.Name, corev1.URISchemeHTTPS)
	tlsVolume := corev1.Volume{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
		SecretName: resources.MeteringWebhookCertSecretName(p),
		Items: []corev1.KeyToPath{
			{Key: resources.TLSCertKey, Path: resources.TLSCertKey},
			{Key: resources.TLSKeyKey, Path: resources.TLSKeyKey},
		},
		DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
	}}}

	// The audit sink: plain HTTP inside the cluster, as kcp's audit
	// backend posts to it.
	auditPort := corev1.ContainerPort{Name: "audit", ContainerPort: resources.MeteringAuditPort, Protocol: corev1.ProtocolTCP}
	audit := container("audit", spec.Image, []string{
		"audit",
		"--listen=:" + strconv.Itoa(int(resources.MeteringAuditPort)),
		"--tls-cert-file=",
		"--usage-workspace=" + WorkspacePath,
		"--membership-path=" + WorkspacePath,
		// Every replica reports under an id of its own, so that the counts
		// of two sum instead of colliding.
		"--reporter-id=$(POD_NAME)",
		"--metrics-listen=:" + strconv.Itoa(int(metricsPort)),
	})
	audit.Env = []corev1.EnvVar{
		kubeconfigEnv,
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.name"}}},
	}
	audit.Ports = []corev1.ContainerPort{auditPort, metrics}
	audit.VolumeMounts = []corev1.VolumeMount{kubeconfigMount}
	audit.Resources = modest
	setProbes(&audit, auditPort.Name, corev1.URISchemeHTTP)

	return []workload{
		{
			name: resources.MeteringControllerName(p), component: componentController, replicas: 1, recreate: true,
			port:        controllerPort,
			inputsHash:  joinHashes(in.kubeconfigHash, in.adminTokenHash, in.databaseHash, in.billingHash),
			pod:         podSpec(p, []corev1.Container{initContainer}, []corev1.Container{controller}, kubeconfigVolume),
			annotations: scrapeAnnotations(controllerPort),
		},
		{
			name: resources.MeteringWebhookName(p), component: componentWebhook, replicas: 2,
			port:        webhookPort,
			inputsHash:  joinHashes(in.kubeconfigHash, in.webhookCertHash),
			pod:         podSpec(p, nil, []corev1.Container{webhook}, kubeconfigVolume, tlsVolume),
			annotations: scrapeAnnotations(metrics),
		},
		{
			name: resources.MeteringAuditName(p), component: componentAudit, replicas: 1,
			port:        auditPort,
			inputsHash:  joinHashes(in.kubeconfigHash),
			pod:         podSpec(p, nil, []corev1.Container{audit}, kubeconfigVolume),
			annotations: scrapeAnnotations(metrics),
		},
	}
}

// scrapeAnnotations are the annotations contrib-metering's chart puts on its
// pods for an annotation-driven collector (Prometheus, Grafana Alloy):
// /metrics on port.
func scrapeAnnotations(port corev1.ContainerPort) map[string]string {
	return map[string]string{
		"prometheus.io/scrape":             "true",
		"prometheus.io/port":               strconv.Itoa(int(port.ContainerPort)),
		"prometheus.io/path":               "/metrics",
		"k8s.grafana.com/scrape":           "true",
		"k8s.grafana.com/metrics.portName": port.Name,
		"k8s.grafana.com/metrics.path":     "/metrics",
	}
}

func joinHashes(hashes ...string) string {
	return hashOf([]byte(strings.Join(hashes, ",")))
}

// imageVersion is the tag of image, which init publishes as metering's
// version; "unknown" for an image named by digest alone or without a tag.
func imageVersion(image string) string {
	if at := strings.Index(image, "@"); at >= 0 {
		image = image[:at]
	}
	colon := strings.LastIndex(image, ":")
	if colon < 0 || colon < strings.LastIndex(image, "/") || colon == len(image)-1 {
		return "unknown"
	}
	return image[colon+1:]
}

func container(name, image string, args []string) corev1.Container {
	return corev1.Container{
		Name:            name,
		Image:           image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Args:            args,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			ReadOnlyRootFilesystem:   ptr.To(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		TerminationMessagePath:   corev1.TerminationMessagePathDefault,
		TerminationMessagePolicy: corev1.TerminationMessageReadFile,
	}
}

// setProbes probes /readyz and /healthz, which all three programs serve on
// their serving port.
func setProbes(c *corev1.Container, port string, scheme corev1.URIScheme) {
	probe := func(path string, period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path: path, Port: intstr.FromString(port), Scheme: scheme,
			}},
			TimeoutSeconds: 1, PeriodSeconds: period, SuccessThreshold: 1, FailureThreshold: failures,
		}
	}
	c.ReadinessProbe = probe("/readyz", 5, 3)
	c.LivenessProbe = probe("/healthz", 20, 3)
	// A program slow to start is not restarted for it: the startup probe
	// gives it five minutes first.
	c.StartupProbe = probe("/healthz", 10, 30)
}

func podSpec(p *operatorv1alpha1.Platform, initContainers, containers []corev1.Container, volumes ...corev1.Volume) corev1.PodSpec {
	var pullSecrets []corev1.LocalObjectReference
	for _, ref := range p.Spec.Metering.ImagePullSecrets {
		pullSecrets = append(pullSecrets, corev1.LocalObjectReference{Name: ref.Name})
	}
	return corev1.PodSpec{
		RestartPolicy:                 corev1.RestartPolicyAlways,
		DNSPolicy:                     corev1.DNSClusterFirst,
		SchedulerName:                 corev1.DefaultSchedulerName,
		TerminationGracePeriodSeconds: ptr.To[int64](corev1.DefaultTerminationGracePeriodSeconds),
		// Metering talks to kcp with its kubeconfig, and to nothing of this
		// cluster.
		AutomountServiceAccountToken: ptr.To(false),
		ImagePullSecrets:             pullSecrets,
		SecurityContext:              resources.RestrictedPodSecurityContext(meteringUID),
		InitContainers:               initContainers,
		Containers:                   containers,
		Volumes:                      volumes,
	}
}

func secretKey(name, key string) *corev1.EnvVarSource {
	return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: key,
	}}
}

// applyService keeps the ClusterIP Service in front of w, on the port its
// container listens on.
func (r *reconciler) applyService(ctx context.Context, p *operatorv1alpha1.Platform, w workload) error {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: w.name}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, svc, func() error {
		svc.Labels = resources.MergeLabels(svc.Labels, resources.Labels(p, w.component))
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.Selector = resources.SelectorLabels(p, w.component)
		svc.Spec.Ports = []corev1.ServicePort{{
			Name: w.port.Name, Port: w.port.ContainerPort, TargetPort: intstr.FromString(w.port.Name), Protocol: corev1.ProtocolTCP,
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Service %s: %w", w.name, err)
	}
	return nil
}

// applyDeployment keeps w's Deployment and returns it as the cluster has it.
func (r *reconciler) applyDeployment(ctx context.Context, p *operatorv1alpha1.Platform, w workload) (*appsv1.Deployment, error) {
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: w.name}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, deployment, func() error {
		deployment.Labels = resources.MergeLabels(deployment.Labels, resources.Labels(p, w.component))
		deployment.Spec.Replicas = ptr.To(w.replicas)
		deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, w.component)}
		if w.recreate {
			deployment.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		} else if deployment.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
			deployment.Spec.Strategy = appsv1.DeploymentStrategy{}
		}
		// Labels and annotations others put on the template stay.
		template := &deployment.Spec.Template
		template.Labels = resources.MergeLabels(template.Labels, resources.Labels(p, w.component))
		annotations := resources.MergeLabels(template.Annotations, w.annotations)
		annotations[inputsHashAnnotation] = w.inputsHash
		template.Annotations = annotations
		template.Spec = w.pod
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying Deployment %s: %w", w.name, err)
	}
	return deployment, nil
}
