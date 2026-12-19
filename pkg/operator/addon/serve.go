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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the Available condition.
const (
	// ReasonAvailable: every replica of the server is ready.
	ReasonAvailable = "Available"
	// ReasonReplicasNotAllowed: the add-on does not run correctly with
	// spec.replicas replicas as it is configured.
	ReasonReplicasNotAllowed = "ReplicasNotAllowed"
	// ReasonPublicRouteNotPublished: the add-on's public listener could not
	// be published on the Platform's Gateway.
	ReasonPublicRouteNotPublished = "PublicRouteNotPublished"
	// ReasonRollingOut: the Deployment does not have its replicas ready.
	ReasonRollingOut = "RollingOut"
	// ReasonScaledToZero: spec.replicas is 0.
	ReasonScaledToZero = "ScaledToZero"
	// ReasonNotDeployed: there is no Deployment yet.
	ReasonNotDeployed = "NotDeployed"
	// ReasonExternalCANotReady: the Secret spec.gateway.caSecretRef of the
	// Platform names, which the add-on hands on, has no bundle.
	ReasonExternalCANotReady = "ExternalCANotReady"
)

const (
	// kubeconfigDir is where the server mounts the kubeconfig init wrote,
	// and runtimeDir the kubeconfig of its RuntimeCluster.
	kubeconfigDir = "/etc/railgrid/kubeconfig"
	runtimeDir    = "/etc/railgrid/runtime"
	// dataDir is where the server's data volume is mounted.
	dataDir = "/var/lib/railgrid"
	// externalCADir is where the CA bundle of the Platform's public address
	// is mounted, as externalCAFile, for the add-on that hands it on.
	externalCADir  = "/etc/railgrid/external-ca"
	externalCAFile = "ca.crt"
	// addonEndpointCADir is where the Platform's add-on endpoint CA, with
	// its key, is mounted for the add-on that issues add-on Instances'
	// serving certificates from it.
	addonEndpointCADir = "/etc/railgrid/addon-endpoint-ca"
	// tlsDir is where the server's serving certificate is mounted, with
	// the internal CA that signed it, which also signed the client
	// certificate kcp presents.
	tlsDir = "/etc/railgrid/tls"

	// defaultDataVolumeSize repeats the API server's default of
	// spec.storage.size, which is also the size of the claim of an add-on
	// whose spec has no storage at all.
	defaultDataVolumeSize = "10Gi"

	serverContainer = "server"
	// defaultContainerAnnotation names the container kubectl logs and exec
	// act on when a pod has several.
	defaultContainerAnnotation = "kubectl.kubernetes.io/default-container"
)

// reconcileServer runs the add-on's server, a Deployment behind a Service,
// with the kubeconfig init wrote, and sets Available.
func (r *Reconciler) reconcileServer(ctx context.Context, p *pass) (step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionAvailable
	addon, entry, platform := p.addon, p.entry, p.platform

	replicas := ptr.Deref(addon.Spec.Replicas, 1)
	// Files that must outlive the pod go on a volume claim. A ReadWriteOnce
	// claim is one replica's disk: an add-on that may run more replicas
	// only may with its files in an object store (CheckReplicas), and its
	// directories are then scratch space of which each replica has its own.
	// A ReadWriteMany claim is every replica's. Directories that hold only
	// what is in flight are scratch space at any number.
	hasData := len(entry.DataDirs) > 0
	shared := addon.Spec.Storage.Shared()
	persistent := entry.DurableDataDirs() && (replicas <= 1 || shared)
	if addon.Spec.Storage != nil && !entry.DurableDataDirs() {
		return p.unsatisfied(condition, ReasonInvalidSpec, fmt.Sprintf(
			"The %s add-on keeps no files that need a volume: remove spec.storage", addon.Name)), nil
	}
	if replicas > 1 && !shared {
		if err := checkSharedFiles(entry, fmt.Sprintf("%d replicas", replicas)); err != nil {
			return p.unsatisfied(condition, ReasonReplicasNotAllowed, err.Error()), nil
		}
	}

	// The server serves TLS with a certificate of the Platform's internal
	// CA for its Service's names, which is how kcp verifies it (init
	// registered an https URL), and believes what kcp forwards over a
	// connection presenting a client certificate of the same CA.
	pki := resources.PKI{Client: r.client, APIReader: r.apiReader, Scheme: r.scheme}
	certificate := resources.ServingCertRequest{
		SecretName: resources.AddonServingCertSecretName(addon),
		Component:  componentAddon,
		DNSNames:   resources.ServiceDNSNames(resources.AddonServiceName(addon), addon.Namespace),
		Owner:      addon,
	}
	// A kcp outside the cluster reaches the server at spec.url and verifies
	// the certificate by that name.
	if addon.Spec.URL != "" {
		if u, err := url.Parse(addon.Spec.URL); err == nil && u.Hostname() != "" {
			if ip := net.ParseIP(u.Hostname()); ip != nil {
				certificate.IPs = []net.IP{ip}
			} else {
				certificate.DNSNames = append(certificate.DNSNames, u.Hostname())
			}
		}
	}
	if _, err := pki.EnsureServingCert(ctx, platform, certificate); err != nil {
		return step{}, err
	}
	input, externalCA, blocked, err := r.serveInput(ctx, p, podFiles)
	if err != nil || blocked != nil {
		return ptr.Deref(blocked, step{}), err
	}
	input.TLSCertFile = path.Join(tlsDir, resources.TLSCertKey)
	input.TLSKeyFile = path.Join(tlsDir, resources.TLSKeyKey)
	input.KCPClientCAFile = path.Join(tlsDir, resources.CACertKey)
	route := publicRouteFor(p)

	env, err := entry.ServeEnv(input)
	if err != nil {
		return p.unsatisfied(condition, ReasonInvalidSpec, err.Error()), nil
	}
	// Checked before anything is written: a Deployment that runs is not
	// scaled to a number of replicas it does not run correctly with.
	if err := entry.CheckReplicas(replicas, env); err != nil {
		return p.unsatisfied(condition, ReasonReplicasNotAllowed, err.Error()), nil
	}

	if err := r.applyService(ctx, p); err != nil {
		return step{}, err
	}
	if err := r.reconcilePublicRoute(ctx, p, route); err != nil {
		if errors.Is(err, resources.ErrGatewayKindNotServed) {
			return p.unsatisfied(condition, ReasonPublicRouteNotPublished, fmt.Sprintf(
				"The %s add-on's public listener cannot be published: %v", addon.Name, err)), nil
		}
		return step{}, err
	}
	volumeNote := ""
	if persistent {
		if volumeNote, err = r.ensureDataClaim(ctx, addon); err != nil {
			return dataClaimStep(p, condition, err)
		}
	}
	secretsHash, err := r.secretsHash(ctx, p, externalCA)
	if err != nil {
		return step{}, err
	}

	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonDeploymentName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, deployment, func() error {
		deployment.Labels = resources.MergeLabels(deployment.Labels, resources.AddonLabels(addon))
		deployment.Spec.Replicas = ptr.To(replicas)
		deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.AddonSelectorLabels(addon)}
		deployment.Spec.RevisionHistoryLimit = ptr.To[int32](10)
		deployment.Spec.ProgressDeadlineSeconds = ptr.To[int32](600)
		if persistent && !shared {
			// The claim is mounted by one pod at a time: the old pod
			// goes before the new one comes.
			deployment.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		} else {
			quarter := intstr.FromString("25%")
			deployment.Spec.Strategy = appsv1.DeploymentStrategy{
				Type:          appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: &quarter, MaxSurge: &quarter},
			}
		}
		deployment.Spec.Template = serverPodTemplate(p, env, hasData, persistent, externalCA, secretsHash, deployment.Spec.Template)
		return nil
	}); err != nil {
		return step{}, fmt.Errorf("applying Deployment %s: %w", deployment.Name, err)
	}

	if reason, message, available := deploymentAvailable(deployment); !available {
		// Moving out of the hub, the hub serves until the server does.
		if pl := p.placement; addon.Status.URL == pl.hubURL && pl.hubRunsAt != "" {
			return p.satisfied(condition, ReasonMovingOutOfHub, "The hub serves the add-on while its own server rolls out: "+message), nil
		}
		return p.unsatisfied(condition, reason, message), nil
	}
	// Once kcp forwards to the server, the hub stops running the add-on.
	if addon.Status.URL == p.placement.serviceURL {
		if err := r.deleteHostedAddon(ctx, addon); err != nil {
			return step{}, err
		}
	}
	return p.satisfied(condition, ReasonAvailable, fmt.Sprintf("%d replica(s) of the server are ready", replicas)+volumeNote), nil
}

// serverFiles are the directories a server's files are mounted in: those
// of its own pod (podFiles), or those of the hub's pod when the hub hosts it
// (hostedFiles).
type serverFiles struct {
	kubeconfig, runtime, externalCA, endpointCA, data string
}

var podFiles = serverFiles{
	kubeconfig: kubeconfigDir,
	runtime:    runtimeDir,
	externalCA: externalCADir,
	endpointCA: addonEndpointCADir,
	data:       dataDir,
}

// hostedFiles are the add-on's directories in the hub's pod. The CA bundle
// of the Platform's public address is the same for every add-on and is
// mounted once.
func hostedFiles(name string) serverFiles {
	dir := resources.HostedAddonDir(name)
	return serverFiles{
		kubeconfig: path.Join(dir, "kubeconfig"),
		runtime:    path.Join(dir, "runtime"),
		externalCA: path.Join(resources.HostedSharedDir, "external-ca"),
		endpointCA: path.Join(dir, "addon-endpoint-ca"),
		data:       resources.HostedAddonDataDir(name),
	}
}

// serveInput is what the add-on's server is configured from, with its files
// in files, but for how it serves (TLS and kcp's CA), which is the
// placement's. It also returns the Secret of the CA bundle of the Platform's
// public address when the add-on hands that on, and, when the add-on cannot
// run yet, the step that says why.
func (r *Reconciler) serveInput(ctx context.Context, p *pass, files serverFiles) (catalog.ServeInput, *operatorv1alpha1.SecretKeyReference, *step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionAvailable
	addon, entry, platform := p.addon, p.entry, p.platform

	input := catalog.ServeInput{
		KubeconfigPath: path.Join(files.kubeconfig, kubeconfigFile),
		ExternalURL:    platform.Spec.APIURL,
		ConsoleURL:     platform.Spec.ExternalURL,
		Database:       p.database,
		ExtraEnv:       addon.Spec.Env,
	}
	if addon.Spec.Config != nil {
		input.Config = addon.Spec.Config.Raw
	}
	if len(entry.DataDirs) > 0 {
		input.DataDir = files.data
	}
	if p.runtime != nil {
		input.Runtime = &catalog.RuntimeInput{KubeconfigPath: path.Join(files.runtime, kubeconfigFile)}
		if gateway := p.runtime.Spec.Gateway; gateway != nil {
			input.Runtime.GatewayName = gateway.Name
			input.Runtime.GatewayNamespace = gateway.Namespace
			input.Runtime.AppBaseDomain = gateway.AppBaseDomain
			input.Runtime.AppPublicPort = ptr.Deref(gateway.PublicPort, 0)
		}
		if gateway := p.runtime.Spec.AddonGateway; gateway != nil {
			input.Runtime.AddonGatewayName = gateway.Name
			input.Runtime.AddonGatewayNamespace = gateway.Namespace
			input.Runtime.AddonBaseDomain = gateway.BaseDomain
			input.Runtime.AddonPort = ptr.Deref(gateway.Port, 0)
		}
		// The CA the add-on issues add-on Instances' certificates from,
		// which the Platform keeps while some add-on domain needs it.
		p.addonEndpointCA = ""
		if _, issues := entry.Setting("RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE"); issues {
			secret := &corev1.Secret{}
			name := resources.AddonEndpointCASecretName(platform)
			err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: name}, secret)
			if err != nil && !apierrors.IsNotFound(err) {
				return input, nil, nil, err
			}
			if err == nil && len(secret.Data[resources.TLSCertKey]) > 0 && len(secret.Data[resources.TLSKeyKey]) > 0 {
				p.addonEndpointCA = name
				input.Runtime.AddonEndpointCACertFile = path.Join(files.endpointCA, resources.TLSCertKey)
				input.Runtime.AddonEndpointCAKeyFile = path.Join(files.endpointCA, resources.TLSKeyKey)
			}
		}
	}
	if route := publicRouteFor(p); route != nil {
		input.PublicURL = route.publicURL
	}
	// The bundle the Platform's public address is verified with, for the
	// add-on that hands it to something outside the cluster.
	externalCA := p.platform.Spec.Gateway.CASecretRef
	if !entry.UsesExternalCA() {
		externalCA = nil
	}
	if externalCA != nil {
		secret := &corev1.Secret{}
		err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: externalCA.Name}, secret)
		if err != nil && !apierrors.IsNotFound(err) {
			return input, nil, nil, err
		}
		// A pod that mounts a key that is not there never starts, and one
		// started without the bundle would hand out credentials nobody can
		// verify the platform with.
		if len(secret.Data[externalCA.Key]) == 0 {
			blocked := p.unsatisfied(condition, ReasonExternalCANotReady, fmt.Sprintf(
				"Secret %s has no CA bundle under %q (spec.gateway.caSecretRef of Platform %s)", externalCA.Name, externalCA.Key, platform.Name))
			return input, nil, &blocked, nil
		}
		input.ExternalCAFile = path.Join(files.externalCA, externalCAFile)
	}
	return input, externalCA, nil, nil
}

// applyService keeps the Service kcp reaches the server at.
func (r *Reconciler) applyService(ctx context.Context, p *pass) error {
	addon := p.addon
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonServiceName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, service, func() error {
		service.Labels = resources.MergeLabels(service.Labels, resources.AddonLabels(addon))
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.SessionAffinity = corev1.ServiceAffinityNone
		service.Spec.Selector = resources.AddonSelectorLabels(addon)
		service.Spec.Ports = p.entry.ServicePorts()
		return nil
	}); err != nil {
		return fmt.Errorf("applying Service %s: %w", service.Name, err)
	}
	return nil
}

// checkSharedFiles says whether the add-on may run as where says (more than
// one replica, or in the hub) without a ReadWriteMany volume: not when its
// replicas must share files that only a volume holds.
func checkSharedFiles(entry catalog.Entry, where string) error {
	dir, ok := entry.SharedDataDir()
	if !ok {
		return nil
	}
	return fmt.Errorf("%s of the %s add-on must share %s (%s) on one volume: set spec.storage.accessMode to ReadWriteMany, with a storage class that offers it",
		where, entry.Name, dir.Description, dir.Env)
}

// claimNotSharedError is a claim spec.storage asks to be ReadWriteMany that
// exists with other access modes.
type claimNotSharedError struct {
	claim string
	modes []corev1.PersistentVolumeAccessMode
}

func (e claimNotSharedError) Error() string {
	return fmt.Sprintf("PersistentVolumeClaim %s is %v, not ReadWriteMany, and every replica mounts it: a volume claim cannot be changed, so delete it and create it again as ReadWriteMany (copying its files first)", e.claim, e.modes)
}

// dataClaimStep is what ensureDataClaim's error means for the condition: a
// claim that is not shared is the spec's problem, anything else is retried.
func dataClaimStep(p *pass, condition string, err error) (step, error) {
	var notShared claimNotSharedError
	if errors.As(err, &notShared) {
		return p.unsatisfied(condition, ReasonInvalidSpec, notShared.Error()), nil
	}
	return step{}, err
}

// storageSpec is spec.storage with its defaults.
func storageSpec(addon *operatorv1alpha1.PlatformAddon) operatorv1alpha1.AddonStorage {
	var spec operatorv1alpha1.AddonStorage
	if addon.Spec.Storage != nil {
		spec = *addon.Spec.Storage.DeepCopy()
	}
	if spec.Size.IsZero() {
		spec.Size = resource.MustParse(defaultDataVolumeSize)
	}
	return spec
}

// ensureDataClaim creates the volume claim of the add-on's durable data
// directories, of spec.storage's size and class, when there is none. A
// claim's spec cannot be changed, so one that exists is left alone, and note
// says, for the condition's message, when the spec asks for another volume
// than the one there is. The PlatformAddon does not own the claim: deleting
// the add-on keeps its tenants' files, as it keeps its kcp workspace, and an
// add-on created again under the same name finds them.
//
// A ReadWriteMany spec.storage that finds a claim of another access mode
// (one created by hand before a move into the hub) returns a
// claimNotSharedError: every replica would mount a volume only one pod can
// attach, and the rollout would stall.
func (r *Reconciler) ensureDataClaim(ctx context.Context, addon *operatorv1alpha1.PlatformAddon) (note string, err error) {
	spec := storageSpec(addon)
	key := client.ObjectKey{Namespace: addon.Namespace, Name: resources.AddonDataClaimName(addon)}
	existing := &corev1.PersistentVolumeClaim{}
	err = r.client.Get(ctx, key, existing)
	if err == nil {
		have := existing.Spec.Resources.Requests[corev1.ResourceStorage]
		switch {
		case addon.Spec.Storage.Shared() && !slices.Contains(existing.Spec.AccessModes, corev1.ReadWriteMany):
			return "", claimNotSharedError{claim: key.Name, modes: existing.Spec.AccessModes}
		case have.Cmp(spec.Size) != 0:
			return fmt.Sprintf(". spec.storage.size is %s and PersistentVolumeClaim %s was created with %s: a volume claim cannot be changed, so it was not applied",
				spec.Size.String(), key.Name, have.String()), nil
		case spec.StorageClassName != nil && ptr.Deref(existing.Spec.StorageClassName, "") != *spec.StorageClassName:
			return fmt.Sprintf(". spec.storage.storageClassName is %q and PersistentVolumeClaim %s was created with %q: a volume claim cannot be changed, so it was not applied",
				*spec.StorageClassName, key.Name, ptr.Deref(existing.Spec.StorageClassName, "")), nil
		}
		return "", nil
	}
	if !apierrors.IsNotFound(err) {
		return "", err
	}
	mode := corev1.ReadWriteOnce
	if addon.Spec.Storage.Shared() {
		mode = corev1.ReadWriteMany
	}
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: resources.AddonLabels(addon)},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{mode},
			StorageClassName: spec.StorageClassName,
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: spec.Size,
			}},
		},
	}
	if err := r.client.Create(ctx, claim); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating PersistentVolumeClaim %s: %w", claim.Name, err)
	}
	return "", nil
}

// secretsHash is a hash of the content of every Secret key the server's pod
// reads: its kubeconfig, its database URL, its RuntimeCluster's kubeconfig,
// the CA bundle of the Platform's public address when it mounts one, the
// add-on endpoint CA when it mounts that, and
// what spec.env takes from Secrets. A pod does not see a Secret change
// (a variable never, a kubeconfig file not until it is read again), so the
// hash is put on the pod template and a changed Secret rolls the pods.
func (r *Reconciler) secretsHash(ctx context.Context, p *pass, externalCA *operatorv1alpha1.SecretKeyReference) (string, error) {
	addon := p.addon
	refs := []operatorv1alpha1.SecretKeyReference{
		{Name: resources.AddonKubeconfigSecretName(addon), Key: resources.KubeconfigKey},
		{Name: resources.AddonServingCertSecretName(addon), Key: resources.TLSCertKey},
	}
	if p.database != nil {
		refs = append(refs, operatorv1alpha1.SecretKeyReference{Name: p.database.Name, Key: p.database.Key})
	}
	if p.runtime != nil {
		refs = append(refs, *p.runtime.Status.KubeconfigSecretRef)
	}
	if externalCA != nil {
		refs = append(refs, *externalCA)
	}
	if p.addonEndpointCA != "" {
		refs = append(refs, operatorv1alpha1.SecretKeyReference{Name: p.addonEndpointCA, Key: resources.TLSCertKey})
	}
	for _, variable := range addon.Spec.Env {
		if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef != nil {
			refs = append(refs, operatorv1alpha1.SecretKeyReference{Name: variable.ValueFrom.SecretKeyRef.Name, Key: variable.ValueFrom.SecretKeyRef.Key})
		}
	}

	sums := map[string]string{}
	secrets := map[string]*corev1.Secret{}
	for _, ref := range refs {
		secret, read := secrets[ref.Name]
		if !read {
			secret = &corev1.Secret{}
			// A Secret that is not there hashes as an empty one: the
			// kubelet reports it on the pod, and its arrival rolls.
			if err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: ref.Name}, secret); err != nil && !apierrors.IsNotFound(err) {
				return "", err
			}
			secrets[ref.Name] = secret
		}
		sum := sha256.Sum256(secret.Data[ref.Key])
		sums[ref.Name+"/"+ref.Key] = hex.EncodeToString(sum[:])
	}
	return jobrunner.HashOf(sums)
}

// serverPodTemplate is the server's pod. Fields the API server defaults are
// set to those defaults, so that an unchanged spec is an unchanged object.
// The labels and annotations others put on have's metadata are kept.
//
// The data directories are all below dataDir. With a volume claim (persistent)
// the claim is mounted there and each directory that is not durable gets the
// pod's scratch space mounted over its own path, so that what is only in
// flight does not fill the volume the tenants' files are on. Without one the
// whole of dataDir is scratch space.
func serverPodTemplate(p *pass, env []corev1.EnvVar, hasData, persistent bool, externalCA *operatorv1alpha1.SecretKeyReference, secretsHash string, have corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	const tlsVolume = "tls"
	addon, entry := p.addon, p.entry

	volumes, mounts := serverVolumes(p, podFiles, func(volume string) string { return volume }, hasData, persistent, externalCA)

	// The serving certificate, its key and the CA, under the Secret's keys.
	volumes = append(volumes, corev1.Volume{Name: tlsVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
		SecretName:  resources.AddonServingCertSecretName(addon),
		DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
	}}})
	mounts = append(mounts, corev1.VolumeMount{Name: tlsVolume, MountPath: tlsDir, ReadOnly: true})

	annotations := map[string]string{}
	for k, v := range have.Annotations {
		annotations[k] = v
	}
	annotations[secretsHashAnnotation] = secretsHash
	// With more than one container, the server is the one logs and exec
	// mean when none is named. A pod of the server alone needs no saying,
	// and is left as it is so that this does not roll it.
	if len(addon.Spec.Sidecars) > 0 {
		annotations[defaultContainerAnnotation] = serverContainer
	} else {
		delete(annotations, defaultContainerAnnotation)
	}

	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      resources.MergeLabels(have.Labels, resources.AddonLabels(addon)),
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyAlways,
			DNSPolicy:                     corev1.DNSClusterFirst,
			SchedulerName:                 corev1.DefaultSchedulerName,
			TerminationGracePeriodSeconds: ptr.To[int64](corev1.DefaultTerminationGracePeriodSeconds),
			// The server talks to kcp with the kubeconfig init wrote, and
			// to nothing of this cluster. Without a token it also cannot
			// mistake this cluster for the one it should deploy to.
			AutomountServiceAccountToken: ptr.To(false),
			SecurityContext:              resources.RestrictedPodSecurityContext(addonUID),
			Containers: append([]corev1.Container{{
				Name:                     serverContainer,
				Image:                    resources.AddonImage(p.platform, addon),
				ImagePullPolicy:          corev1.PullIfNotPresent,
				Args:                     entry.ServeArgs(),
				Env:                      env,
				Ports:                    entry.ContainerPorts(),
				Resources:                addon.Spec.Resources,
				VolumeMounts:             mounts,
				ReadinessProbe:           defaultedProbe(entry.ReadinessProbe(true)),
				LivenessProbe:            defaultedProbe(entry.LivenessProbe(true)),
				SecurityContext:          resources.RestrictedContainerSecurityContext(),
				TerminationMessagePath:   corev1.TerminationMessagePathDefault,
				TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			}}, sidecarContainers(addon.Spec.Sidecars)...),
			Volumes: volumes,
		},
	}
}

// sidecarContainers are the containers of spec.sidecars, after the server's.
// A sidecar has the server's security profile and none of its files: no
// volume is mounted in it, and its environment is the names and values the
// spec gives, so nothing the operator hands the server (its kubeconfig, its
// certificate, its database URL) is in a sidecar. It declares no port: the
// server reaches it on localhost, and the Service routes to the server only.
func sidecarContainers(sidecars []operatorv1alpha1.AddonSidecar) []corev1.Container {
	containers := make([]corev1.Container, 0, len(sidecars))
	for _, sidecar := range sidecars {
		var env []corev1.EnvVar
		for _, e := range sidecar.Env {
			// The API refuses valueFrom; an object written before it did
			// still gets no Secret here.
			env = append(env, corev1.EnvVar{Name: e.Name, Value: e.Value})
		}
		containers = append(containers, corev1.Container{
			Name:                     sidecar.Name,
			Image:                    sidecar.Image,
			ImagePullPolicy:          corev1.PullIfNotPresent,
			Command:                  sidecar.Command,
			Args:                     sidecar.Args,
			Env:                      env,
			Resources:                sidecar.Resources,
			SecurityContext:          resources.RestrictedContainerSecurityContext(),
			TerminationMessagePath:   corev1.TerminationMessagePathDefault,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		})
	}
	return containers
}

// The volumes of a server's files, by their names in a pod of the server's
// own. A hosted add-on's are named by volumeName in the hub's pod; the CA
// bundle of the Platform's public address keeps one name, for it is one
// volume there.
const (
	kubeconfigVolume = "kubeconfig"
	runtimeVolume    = "runtime-kubeconfig"
	externalCAVolume = "external-ca"
	endpointCAVolume = "addon-endpoint-ca"
	dataVolume       = "data"
	scratchVolume    = "scratch"
)

// serverVolumes are the volumes and mounts of the server's files in files:
// its kubeconfig, its RuntimeCluster's, the CA bundles it reads and its data
// directories (see serverPodTemplate).
func serverVolumes(p *pass, files serverFiles, volumeName func(string) string, hasData, persistent bool, externalCA *operatorv1alpha1.SecretKeyReference) ([]corev1.Volume, []corev1.VolumeMount) {
	addon, entry := p.addon, p.entry
	secretVolume := func(name, secret, key, file string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  secret,
			Items:       []corev1.KeyToPath{{Key: key, Path: file}},
			DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
		}}}
	}
	volumes := []corev1.Volume{secretVolume(volumeName(kubeconfigVolume), resources.AddonKubeconfigSecretName(addon), resources.KubeconfigKey, kubeconfigFile)}
	mounts := []corev1.VolumeMount{{Name: volumeName(kubeconfigVolume), MountPath: files.kubeconfig, ReadOnly: true}}
	if p.runtime != nil {
		ref := p.runtime.Status.KubeconfigSecretRef
		volumes = append(volumes, secretVolume(volumeName(runtimeVolume), ref.Name, ref.Key, kubeconfigFile))
		mounts = append(mounts, corev1.VolumeMount{Name: volumeName(runtimeVolume), MountPath: files.runtime, ReadOnly: true})
	}
	if externalCA != nil {
		name := externalCAVolume
		if files != podFiles {
			name = "addons-shared-" + externalCAVolume
		}
		volumes = append(volumes, secretVolume(name, externalCA.Name, externalCA.Key, externalCAFile))
		mounts = append(mounts, corev1.VolumeMount{Name: name, MountPath: files.externalCA, ReadOnly: true})
	}
	if p.addonEndpointCA != "" {
		volumes = append(volumes, corev1.Volume{Name: volumeName(endpointCAVolume), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: p.addonEndpointCA,
			Items: []corev1.KeyToPath{
				{Key: resources.TLSCertKey, Path: resources.TLSCertKey},
				{Key: resources.TLSKeyKey, Path: resources.TLSKeyKey},
			},
			DefaultMode: ptr.To[int32](corev1.SecretVolumeSourceDefaultMode),
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: volumeName(endpointCAVolume), MountPath: files.endpointCA, ReadOnly: true})
	}
	if hasData {
		source := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
		if persistent {
			source = corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: resources.AddonDataClaimName(addon)}}
		}
		volumes = append(volumes, corev1.Volume{Name: volumeName(dataVolume), VolumeSource: source})
		mounts = append(mounts, corev1.VolumeMount{Name: volumeName(dataVolume), MountPath: files.data})
		if persistent {
			scratch := false
			for _, dir := range entry.DataDirs {
				if dir.Durable {
					continue
				}
				scratch = true
				mounts = append(mounts, corev1.VolumeMount{Name: volumeName(scratchVolume), MountPath: path.Join(files.data, dir.Subdir), SubPath: dir.Subdir})
			}
			if scratch {
				volumes = append(volumes, corev1.Volume{Name: volumeName(scratchVolume), VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
			}
		}
	}
	return volumes, mounts
}

// defaultedProbe is probe with the API server's defaults filled in.
func defaultedProbe(probe *corev1.Probe) *corev1.Probe {
	if probe.TimeoutSeconds == 0 {
		probe.TimeoutSeconds = 1
	}
	if probe.PeriodSeconds == 0 {
		probe.PeriodSeconds = 10
	}
	if probe.SuccessThreshold == 0 {
		probe.SuccessThreshold = 1
	}
	if probe.FailureThreshold == 0 {
		probe.FailureThreshold = 3
	}
	return probe
}

// deploymentAvailable reports whether the Deployment has every replica its
// spec asks for ready, on its current pod template.
func deploymentAvailable(deployment *appsv1.Deployment) (reason, message string, available bool) {
	want := ptr.Deref(deployment.Spec.Replicas, 1)
	status := deployment.Status
	switch {
	case want == 0:
		return ReasonScaledToZero, fmt.Sprintf("Deployment %s is scaled to zero replicas", deployment.Name), false
	case status.ObservedGeneration < deployment.Generation:
		return ReasonRollingOut, fmt.Sprintf("Deployment %s has not been observed at its current generation yet", deployment.Name), false
	case status.UpdatedReplicas < want || status.Replicas > status.UpdatedReplicas:
		return ReasonRollingOut, fmt.Sprintf("Deployment %s is rolling out: %d of %d replica(s) are updated", deployment.Name, status.UpdatedReplicas, want), false
	case status.AvailableReplicas < want:
		return ReasonRollingOut, fmt.Sprintf("Deployment %s has %d of %d replica(s) ready", deployment.Name, status.AvailableReplicas, want), false
	}
	return "", "", true
}

// observeServer sets Available from the Deployment as it is, without
// touching it, for a pass that stopped before the server's step: the server
// that runs keeps running, on what it was last deployed with.
func (r *Reconciler) observeServer(ctx context.Context, p *pass, why string) {
	const condition = operatorv1alpha1.PlatformAddonConditionAvailable
	// An add-on the hub serves has no server of its own: the hub keeps
	// running it as it was last hosted.
	if p.platform != nil && p.addon.Status.URL != "" && p.addon.Status.URL == resources.HostedAddonURL(p.platform, p.addon.Name) {
		p.set(condition, metav1.ConditionTrue, ReasonServedByHub, "The hub runs the add-on as it was last hosted. "+why)
		return
	}
	deployment := &appsv1.Deployment{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: p.addon.Namespace, Name: resources.AddonDeploymentName(p.addon)}, deployment)
	switch {
	case apierrors.IsNotFound(err):
		p.set(condition, metav1.ConditionUnknown, ReasonNotDeployed, why)
	case err != nil:
		p.set(condition, metav1.ConditionUnknown, ReasonReconcileError, err.Error())
	default:
		if reason, message, available := deploymentAvailable(deployment); !available {
			p.set(condition, metav1.ConditionFalse, reason, message+". "+why)
			return
		}
		p.set(condition, metav1.ConditionTrue, ReasonAvailable, "The server runs as it was last deployed. "+why)
	}
}

// publicRoute is how an add-on's public listener is published.
type publicRoute struct {
	listener catalog.Listener
	// publicURL is the address the listener is reached at from outside.
	publicURL string
	hostname  string
}

// publicRouteFor decides whether the operator publishes the add-on's public
// listener: the add-on has one, the operator manages the Platform's routes,
// and the user did not give the listener an address of their own, in which
// case routing that address is theirs too. The listener is published on the
// Platform's own host, under the listener's paths.
func publicRouteFor(p *pass) *publicRoute {
	listener, has := p.entry.PublicListener()
	if !has || !resources.RoutesManaged(p.platform) || p.platform.Spec.Gateway.ParentRef == nil {
		return nil
	}
	if listener.URLEnv != "" {
		for _, variable := range p.addon.Spec.Env {
			if variable.Name == listener.URLEnv {
				return nil
			}
		}
		if p.addon.Spec.Config != nil {
			// A config that does not parse is reported by ServeEnv.
			configured, _ := p.entry.ConfigEnv(p.addon.Spec.Config.Raw)
			for _, variable := range configured {
				if variable.Name == listener.URLEnv {
					return nil
				}
			}
		}
	}
	return &publicRoute{listener: listener, publicURL: p.platform.Spec.ExternalURL, hostname: externalHostname(p.platform)}
}
