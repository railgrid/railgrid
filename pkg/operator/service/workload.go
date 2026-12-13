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

package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/operator/systemworkspace"
)

const (
	// What every service is given (see PlatformService).
	kubeconfigDir = "/etc/railgrid/kubeconfig"
	scratchDir    = "/var/run/railgrid"

	KubeconfigEnv = "KUBECONFIG"
	WorkspaceEnv  = "RAILGRID_SERVICE_WORKSPACE"
	PublicURLEnv  = "RAILGRID_SERVICE_PUBLIC_URL"

	serverContainer = "server"
	initContainer   = "init"

	// serviceUID is the user the service's containers run as: the nonroot
	// user of a distroless image, as the add-ons do.
	serviceUID = 65532

	// kubeconfigHashAnnotation, on the pod template, replaces the pods when
	// the service's kubeconfig changes.
	kubeconfigHashAnnotation = operatorv1alpha1.GroupName + "/kubeconfig-hash"

	// componentPrefix starts the component label of a service's objects.
	componentPrefix = "service-"
)

// The objects of a service are named after it: a PlatformService's name is
// unique in its namespace, and at most 40 characters.

func workloadName(service *operatorv1alpha1.PlatformService) string {
	return "service-" + service.Name
}

func kubeconfigSecretName(service *operatorv1alpha1.PlatformService) string {
	return workloadName(service) + "-kubeconfig"
}

func routeName(service *operatorv1alpha1.PlatformService, port string) string {
	return workloadName(service) + "-" + port
}

func selectorLabels(p *pass) map[string]string {
	return resources.SelectorLabels(p.platform, componentPrefix+p.service.Name)
}

func labels(p *pass) map[string]string {
	return resources.Labels(p.platform, componentPrefix+p.service.Name)
}

// publicURL is the address of the service's first port with a hostname, in
// the scheme the Platform is published in, or "".
func publicURL(p *pass) string {
	scheme := "https"
	if u, err := url.Parse(p.platform.Spec.ExternalURL); err == nil && u.Scheme != "" {
		scheme = u.Scheme
	}
	for _, port := range p.service.Spec.Ports {
		if port.Hostname != "" {
			return scheme + "://" + port.Hostname
		}
	}
	return ""
}

// reconcileWorkload runs the service: its Service, its Deployment and the
// routes of its public ports, and sets Available.
func (r *Reconciler) reconcileWorkload(ctx context.Context, p *pass) error {
	const condition = operatorv1alpha1.PlatformServiceConditionAvailable
	service := p.service
	service.Status.URL = publicURL(p)

	if len(service.Spec.Ports) == 0 {
		// A Service without ports is not valid: the one an earlier spec had
		// goes.
		if err := r.deleteService(ctx, service); err != nil {
			return err
		}
	} else {
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: service.Namespace, Name: workloadName(service)}}
		if _, err := resources.Apply(ctx, r.client, r.scheme, service, svc, func() error {
			svc.Labels = resources.MergeLabels(svc.Labels, labels(p))
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.Selector = selectorLabels(p)
			ports := make([]corev1.ServicePort, 0, len(service.Spec.Ports))
			for _, port := range service.Spec.Ports {
				ports = append(ports, corev1.ServicePort{
					Name: port.Name, Port: port.Port, TargetPort: intstr.FromString(port.Name), Protocol: corev1.ProtocolTCP,
				})
			}
			svc.Spec.Ports = ports
			return nil
		}); err != nil {
			return err
		}
	}

	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: service.Namespace, Name: workloadName(service)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, service, deployment, func() error {
		deployment.Labels = resources.MergeLabels(deployment.Labels, labels(p))
		deployment.Spec.Replicas = ptr.To(ptr.Deref(service.Spec.Replicas, 1))
		deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: selectorLabels(p)}
		deployment.Spec.Template = podTemplate(p, deployment.Spec.Template)
		return nil
	}); err != nil {
		return err
	}

	routed, err := r.reconcileRoutes(ctx, p)
	if err != nil {
		return err
	}
	if routed != "" {
		p.set(condition, metav1.ConditionFalse, ReasonGatewayNotAvailable, routed)
		return nil
	}

	want := ptr.Deref(deployment.Spec.Replicas, 1)
	status := deployment.Status
	switch {
	case want == 0:
		p.set(condition, metav1.ConditionFalse, ReasonScaledToZero, fmt.Sprintf("Deployment %s is scaled to zero replicas", deployment.Name))
	case status.ObservedGeneration < deployment.Generation, status.UpdatedReplicas < want, status.Replicas > status.UpdatedReplicas:
		p.set(condition, metav1.ConditionFalse, ReasonRollingOut, fmt.Sprintf("Deployment %s is rolling out: %d of %d replica(s) are updated", deployment.Name, status.UpdatedReplicas, want))
	case status.AvailableReplicas < want:
		p.set(condition, metav1.ConditionFalse, ReasonRollingOut, fmt.Sprintf("Deployment %s has %d of %d replica(s) ready", deployment.Name, status.AvailableReplicas, want))
	default:
		p.set(condition, metav1.ConditionTrue, "", "")
	}
	return nil
}

// deleteService deletes the service's Service when the PlatformService
// controls it.
func (r *Reconciler) deleteService(ctx context.Context, service *operatorv1alpha1.PlatformService) error {
	svc := &corev1.Service{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: service.Namespace, Name: workloadName(service)}, svc)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(svc, service) {
		return nil
	}
	return client.IgnoreNotFound(r.client.Delete(ctx, svc))
}

// reconcileRoutes publishes every port with a hostname on the Platform's
// Gateway, and deletes every route of the service it does not publish now: a
// port that was removed, renamed or lost its hostname, or all of them when
// the operator no longer manages the Platform's routes. It returns what keeps
// a route from being made, when something the administrator has to change
// does.
func (r *Reconciler) reconcileRoutes(ctx context.Context, p *pass) (string, error) {
	service := p.service
	// With no Gateway of the Platform's, publishing the host is whoever runs
	// the cluster's: the Service is there for it.
	managed := resources.RoutesManaged(p.platform) && p.platform.Spec.Gateway.ParentRef != nil
	keep := map[string]bool{}
	for _, port := range service.Spec.Ports {
		if managed && port.Hostname != "" {
			keep[routeName(service, port.Name)] = true
		}
	}
	if err := resources.DeleteRoutesExcept(ctx, r.client, service, keep); err != nil {
		return "", err
	}

	for _, port := range service.Spec.Ports {
		name := routeName(service, port.Name)
		if !keep[name] {
			continue
		}
		err := resources.EnsureHTTPRoute(ctx, r.client, r.scheme, p.platform, service, resources.HTTPRoute{
			Name:      name,
			Component: componentPrefix + service.Name,
			Hostnames: []string{port.Hostname},
			Rules:     []resources.HTTPRouteRule{{PathPrefix: "/", ServiceName: workloadName(service), Port: port.Port}},
			// A model's answer streams for as long as it takes.
			DisableTimeouts: true,
		})
		if errors.Is(err, resources.ErrGatewayKindNotServed) {
			return fmt.Sprintf("Port %s is published on %s, and the cluster does not serve HTTPRoute: install Gateway API", port.Name, port.Hostname), nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", nil
}

// podTemplate is the service's pod: the server, after the init container
// when there is one, each with the kubeconfig, the scratch directory and the
// operator's variables. have is the template as the cluster has it, whose
// labels and annotations others may have added to.
func podTemplate(p *pass, have corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	const (
		kubeconfigVolume = "kubeconfig"
		scratchVolume    = "scratch"
	)
	service := p.service

	env := []corev1.EnvVar{
		{Name: KubeconfigEnv, Value: kubeconfigDir + "/" + resources.KubeconfigKey},
		{Name: WorkspaceEnv, Value: systemworkspace.Path(service.Name)},
		{Name: PublicURLEnv, Value: publicURL(p)},
		{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.namespace"}}},
	}
	// Later entries win, and $(NAME) in the arguments sees them all.
	env = append(env, service.Spec.Env...)

	mounts := []corev1.VolumeMount{
		{Name: kubeconfigVolume, MountPath: kubeconfigDir, ReadOnly: true},
		{Name: scratchVolume, MountPath: scratchDir},
	}
	container := func(name string, args []string) corev1.Container {
		return corev1.Container{
			Name:            name,
			Image:           service.Spec.Image,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args:            args,
			Env:             env,
			VolumeMounts:    mounts,
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: ptr.To(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			TerminationMessagePath:   corev1.TerminationMessagePathDefault,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		}
	}

	server := container(serverContainer, service.Spec.Args)
	server.Resources = service.Spec.Resources
	for _, port := range service.Spec.Ports {
		server.Ports = append(server.Ports, corev1.ContainerPort{Name: port.Name, ContainerPort: port.Port, Protocol: corev1.ProtocolTCP})
	}
	if probe := service.Spec.Probe; probe != nil {
		path := probe.Path
		if path == "" {
			path = "/readyz"
		}
		handler := func() *corev1.Probe {
			return &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
					Path: path, Port: intstr.FromString(probe.Port), Scheme: corev1.URISchemeHTTP,
				}},
				TimeoutSeconds: 1, PeriodSeconds: 10, SuccessThreshold: 1, FailureThreshold: 3,
			}
		}
		server.ReadinessProbe = handler()
		// A server that is slow to become ready is not restarted for it:
		// the startup probe gives it five minutes first.
		server.StartupProbe = handler()
		server.StartupProbe.FailureThreshold = 30
	}

	var initContainers []corev1.Container
	if service.Spec.Init != nil {
		initContainers = []corev1.Container{container(initContainer, service.Spec.Init.Args)}
	}

	var pullSecrets []corev1.LocalObjectReference
	for _, ref := range service.Spec.ImagePullSecrets {
		pullSecrets = append(pullSecrets, corev1.LocalObjectReference{Name: ref.Name})
	}

	annotations := map[string]string{}
	for k, v := range have.Annotations {
		annotations[k] = v
	}
	annotations[kubeconfigHashAnnotation] = p.kubeconfigHash

	uid := int64(serviceUID)
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      resources.MergeLabels(have.Labels, labels(p)),
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyAlways,
			DNSPolicy:                     corev1.DNSClusterFirst,
			SchedulerName:                 corev1.DefaultSchedulerName,
			TerminationGracePeriodSeconds: ptr.To[int64](corev1.DefaultTerminationGracePeriodSeconds),
			// The service talks to kcp with its kubeconfig, and to nothing
			// of this cluster.
			AutomountServiceAccountToken: ptr.To(false),
			ImagePullSecrets:             pullSecrets,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:        ptr.To(true),
				RunAsUser:           &uid,
				RunAsGroup:          &uid,
				FSGroup:             &uid,
				FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			InitContainers: initContainers,
			Containers:     []corev1.Container{server},
			Volumes: []corev1.Volume{
				{Name: kubeconfigVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName:  kubeconfigSecretName(service),
					Items:       []corev1.KeyToPath{{Key: resources.KubeconfigKey, Path: resources.KubeconfigKey}},
					DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
				}}},
				// What init writes for the server (credentials of its own
				// making) stays in memory and goes with the pod.
				{Name: scratchVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
			},
		},
	}
}
