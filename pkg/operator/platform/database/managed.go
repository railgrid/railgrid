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

package database

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// adminUser and adminDatabase are the superuser and the database the
	// Postgres image creates when it is told neither.
	adminUser     = "postgres"
	adminDatabase = "postgres"

	postgresPort     = 5432
	postgresPortName = "postgres"

	// postgresUID is the postgres user of the official Debian-based image.
	postgresUID = 999

	containerName = "postgres"

	// dataVolume is the volume claim template; the claim of the one
	// replica is <dataVolume>-<statefulset>-0.
	dataVolume = "data"
	// dataMount is where the volume is mounted and dataDirectory, below
	// it, is PGDATA: initdb refuses a directory that is a mount point with
	// a lost+found in it.
	dataMount     = "/var/lib/postgresql/data"
	dataDirectory = dataMount + "/pgdata"

	// defaultStorage repeats the API server's default for a Platform that
	// did not pass through one, as in a unit test.
	defaultStorage = "20Gi"

	// passwordBytes is the entropy of a generated password, which is
	// written in hex so that it needs no escaping in a URL.
	passwordBytes = 24
)

// volumeClaimName is the claim the managed Postgres keeps its data on.
func volumeClaimName(p *operatorv1alpha1.Platform) string {
	return dataVolume + "-" + resources.PostgresStatefulSetName(p) + "-0"
}

// adminURL is the URL in the managed Postgres admin Secret.
func adminURL(p *operatorv1alpha1.Platform, password string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(adminUser, password),
		Host:     net.JoinHostPort(resources.PostgresServiceName(p)+"."+p.Namespace+".svc", strconv.Itoa(postgresPort)),
		Path:     "/" + adminDatabase,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

// managedSpec is spec.database.managed with its defaults. The image is
// resources.PostgresImage: spec.images["postgres"] wins over the field, and
// the Job that creates an add-on's database runs the same one.
func managedSpec(p *operatorv1alpha1.Platform) operatorv1alpha1.ManagedDatabase {
	var spec operatorv1alpha1.ManagedDatabase
	if p.Spec.Database.Managed != nil {
		spec = *p.Spec.Database.Managed.DeepCopy()
	}
	spec.Image = resources.PostgresImage(p)
	if len(spec.Resources.Requests) == 0 && len(spec.Resources.Limits) == 0 && len(spec.Resources.Claims) == 0 {
		spec.Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("256Mi"),
		}}
	}
	if spec.Storage.IsZero() {
		spec.Storage = resource.MustParse(defaultStorage)
	}
	return spec
}

// reconcileManaged runs the operator's own Postgres: the admin Secret first,
// because the StatefulSet's pod reads its password from it.
func (r *reconciler) reconcileManaged(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	p.Status.Database = nil

	result, err := r.ensureAdminSecret(ctx, p)
	if err != nil || result != nil {
		return ptr.Deref(result, platform.Result{}), err
	}
	p.Status.Database = &operatorv1alpha1.PlatformDatabaseStatus{
		AdminSecretRef: &operatorv1alpha1.SecretKeyReference{
			Name: resources.PostgresAdminSecretName(p),
			Key:  resources.DatabaseURLKey,
		},
	}

	if err := r.applyService(ctx, p); err != nil {
		return platform.Result{}, err
	}
	sts, err := r.applyStatefulSet(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}

	name := p.Namespace + "/" + sts.Name
	switch {
	case sts.Status.ObservedGeneration < sts.Generation:
		return platform.NotReady(ReasonPostgresNotReady, fmt.Sprintf("StatefulSet %s has not been observed at its current generation yet", name)), nil
	case sts.Status.ReadyReplicas < 1:
		return platform.NotReady(ReasonPostgresNotReady, fmt.Sprintf("StatefulSet %s has no ready replica yet", name)), nil
	}

	ready := platform.Ready()
	ready.Message = volumeDrift(p, sts)
	return ready, nil
}

// ensureAdminSecret makes sure the admin Secret holds a password and the URL
// that goes with it, generating the password when there has never been one.
// It returns a Result only when the database cannot be Ready.
func (r *reconciler) ensureAdminSecret(ctx context.Context, p *operatorv1alpha1.Platform) (*platform.Result, error) {
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.PostgresAdminSecretName(p)}
	labels := resources.Labels(p, resources.ComponentPostgres)

	var secret corev1.Secret
	err := r.deps.Client.Get(ctx, key, &secret)
	if apierrors.IsNotFound(err) {
		// The cache may not have a Secret this controller created a moment
		// ago, and a second password must never be generated: ask the API
		// server before believing there is none.
		err = r.deps.APIReader.Get(ctx, key, &secret)
	}
	switch {
	case apierrors.IsNotFound(err):
		// Postgres takes its password when it initializes an empty volume.
		// With a volume already there, a new password would be one the
		// server does not accept.
		var claim corev1.PersistentVolumeClaim
		claimKey := types.NamespacedName{Namespace: p.Namespace, Name: volumeClaimName(p)}
		if err := r.deps.APIReader.Get(ctx, claimKey, &claim); err == nil {
			return ptr.To(platform.NotReady(ReasonAdminSecretLost, fmt.Sprintf(
				"Secret %s is gone and PersistentVolumeClaim %s still holds a database initialized with the password that was in it. "+
					"No new password is generated, because the server would not accept it: restore the Secret (key %q), "+
					"or delete the PersistentVolumeClaim to start with an empty database",
				key, claimKey, resources.PostgresPasswordKey))), nil
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("reading PersistentVolumeClaim %s: %w", claimKey, err)
		}

		password, err := generatePassword()
		if err != nil {
			return nil, err
		}
		secret = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: labels},
			Type:       corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				resources.PostgresPasswordKey: []byte(password),
				resources.DatabaseURLKey:      []byte(adminURL(p, password)),
			},
		}
		if err := resources.SetOwner(p, &secret, r.deps.Scheme); err != nil {
			return nil, err
		}
		// Create, never update: when another pass got here first this
		// fails with AlreadyExists and the next pass reads its password.
		if err := r.deps.Client.Create(ctx, &secret); err != nil {
			return nil, fmt.Errorf("creating Secret %s: %w", key, err)
		}
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading Secret %s: %w", key, err)
	}

	password := string(secret.Data[resources.PostgresPasswordKey])
	if password == "" {
		return ptr.To(platform.NotReady(ReasonAdminSecretKeyMissing, fmt.Sprintf(
			"Secret %s has no value under key %q, the managed Postgres superuser's password. Put the password back, "+
				"or delete the Secret and PersistentVolumeClaim %s/%s to start with an empty database",
			key, resources.PostgresPasswordKey, p.Namespace, volumeClaimName(p)))), nil
	}

	// The password is the Secret's own; the rest is derived and kept right.
	updated := secret.DeepCopy()
	updated.Labels = resources.MergeLabels(updated.Labels, labels)
	updated.Data[resources.DatabaseURLKey] = []byte(adminURL(p, password))
	if err := resources.SetOwner(p, updated, r.deps.Scheme); err != nil {
		return nil, err
	}
	if !equality.Semantic.DeepEqual(&secret, updated) {
		if err := r.deps.Client.Update(ctx, updated); err != nil {
			return nil, fmt.Errorf("updating Secret %s: %w", key, err)
		}
	}
	return nil, nil
}

// generatePassword returns a new superuser password.
func generatePassword() (string, error) {
	b := make([]byte, passwordBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating the Postgres password: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// applyService keeps the Service in front of the managed Postgres. It is
// also the StatefulSet's governing Service.
func (r *reconciler) applyService(ctx context.Context, p *operatorv1alpha1.Platform) error {
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.PostgresServiceName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, service, func() error {
		service.Labels = resources.MergeLabels(service.Labels, resources.Labels(p, resources.ComponentPostgres))
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.Selector = resources.SelectorLabels(p, resources.ComponentPostgres)
		service.Spec.Ports = []corev1.ServicePort{{
			Name:       postgresPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       postgresPort,
			TargetPort: intstr.FromString(postgresPortName),
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Service %s/%s: %w", service.Namespace, service.Name, err)
	}
	return nil
}

// applyStatefulSet keeps the managed Postgres and returns it as the cluster
// has it.
func (r *reconciler) applyStatefulSet(ctx context.Context, p *operatorv1alpha1.Platform) (*appsv1.StatefulSet, error) {
	spec := managedSpec(p)
	labels := resources.Labels(p, resources.ComponentPostgres)
	selector := resources.SelectorLabels(p, resources.ComponentPostgres)

	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.PostgresStatefulSetName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, sts, func() error {
		sts.Labels = resources.MergeLabels(sts.Labels, labels)

		// Everything but replicas, the template and a few policies is
		// immutable; the volume claim above all. It is set when the
		// StatefulSet is created and left alone after. One the cluster
		// does not have yet has no resourceVersion.
		if sts.ResourceVersion == "" {
			sts.Spec.ServiceName = resources.PostgresServiceName(p)
			sts.Spec.Selector = &metav1.LabelSelector{MatchLabels: selector}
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
			// The data outlives the StatefulSet and the Platform: nothing
			// deletes a database as a side effect.
			sts.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
				WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
			}
		}

		// One replica, always: two Postgres servers cannot share a
		// volume, and a second volume would be a second, empty database.
		sts.Spec.Replicas = ptr.To[int32](1)
		sts.Spec.Template = podTemplate(p, spec, labels, sts.Spec.Template)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying StatefulSet %s/%s: %w", sts.Namespace, sts.Name, err)
	}
	return sts, nil
}

// podTemplate is the Postgres pod. Fields the API server defaults are set to
// those defaults, so that an unchanged spec is an unchanged object. The
// labels and annotations others put on have's metadata are kept.
func podTemplate(p *operatorv1alpha1.Platform, spec operatorv1alpha1.ManagedDatabase, labels map[string]string, have corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	// pg_isready over TCP: during first-start initialization Postgres runs
	// a temporary server on the Unix socket only, and the socket would
	// report ready before the real server is up.
	probe := func(period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{
				"pg_isready", "-h", "127.0.0.1", "-p", strconv.Itoa(postgresPort), "-U", adminUser, "-d", adminDatabase,
			}}},
			TimeoutSeconds:   5,
			PeriodSeconds:    period,
			SuccessThreshold: 1,
			FailureThreshold: failures,
		}
	}

	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      resources.MergeLabels(have.Labels, labels),
			Annotations: have.Annotations,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyAlways,
			DNSPolicy:                     corev1.DNSClusterFirst,
			SchedulerName:                 corev1.DefaultSchedulerName,
			TerminationGracePeriodSeconds: ptr.To[int64](60),
			// Postgres has no business with the cluster's API.
			AutomountServiceAccountToken: ptr.To(false),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptr.To(true),
				RunAsUser:    ptr.To[int64](postgresUID),
				RunAsGroup:   ptr.To[int64](postgresUID),
				// The volume is made writable for the group, since the
				// container cannot chown it as root would.
				FSGroup:             ptr.To[int64](postgresUID),
				FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            containerName,
				Image:           spec.Image,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Env: []corev1.EnvVar{
					{Name: "POSTGRES_USER", Value: adminUser},
					{Name: "POSTGRES_DB", Value: adminDatabase},
					{Name: "POSTGRES_PASSWORD", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: resources.PostgresAdminSecretName(p)},
						Key:                  resources.PostgresPasswordKey,
					}}},
					{Name: "PGDATA", Value: dataDirectory},
				},
				Ports:        []corev1.ContainerPort{{Name: postgresPortName, ContainerPort: postgresPort, Protocol: corev1.ProtocolTCP}},
				Resources:    spec.Resources,
				VolumeMounts: []corev1.VolumeMount{{Name: dataVolume, MountPath: dataMount}},
				// Initializing a volume or replaying the log after a crash
				// takes as long as it takes; liveness starts counting only
				// once the server has answered, fifteen minutes at most.
				StartupProbe:   probe(5, 180),
				ReadinessProbe: probe(5, 3),
				LivenessProbe:  probe(10, 6),
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				TerminationMessagePath:   corev1.TerminationMessagePathDefault,
				TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			}},
		},
	}
}

// volumeDrift says, for the message of a Ready managed database, that the
// spec asks for a volume other than the one the StatefulSet was created
// with; empty when it does not.
func volumeDrift(p *operatorv1alpha1.Platform, sts *appsv1.StatefulSet) string {
	if len(sts.Spec.VolumeClaimTemplates) == 0 {
		return ""
	}
	spec := managedSpec(p)
	have := sts.Spec.VolumeClaimTemplates[0].Spec
	haveStorage := have.Resources.Requests[corev1.ResourceStorage]

	const cannot = "a StatefulSet's volume claim cannot be changed, so it was not applied"
	switch {
	case haveStorage.Cmp(spec.Storage) != 0:
		return fmt.Sprintf("spec.database.managed.storage is %s and the volume was created with %s: "+cannot+
			". Resize PersistentVolumeClaim %s/%s itself where its storage class allows it",
			spec.Storage.String(), haveStorage.String(), p.Namespace, volumeClaimName(p))
	case spec.StorageClassName != nil && ptr.Deref(have.StorageClassName, "") != *spec.StorageClassName:
		return fmt.Sprintf("spec.database.managed.storageClassName is %q and the volume was created with %q: "+cannot,
			*spec.StorageClassName, ptr.Deref(have.StorageClassName, ""))
	}
	return ""
}
