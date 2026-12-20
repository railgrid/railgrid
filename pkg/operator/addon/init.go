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
	"fmt"
	"path"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the Initialized condition.
const (
	// ReasonInitialized: the init Job succeeded for the current inputs.
	ReasonInitialized = "Initialized"
	// ReasonAdminKubeconfigInvalid: kcp's admin kubeconfig cannot be
	// addressed at the add-on's workspace.
	ReasonAdminKubeconfigInvalid = "AdminKubeconfigInvalid"
	// ReasonInitRunning and ReasonInitFailed: the init Job.
	ReasonInitRunning = "InitRunning"
	ReasonInitFailed  = "InitFailed"
	// ReasonWaitingForHub: init has to run, or to run again, and the hub's
	// workload is rolling out or not ready. No Job is started until it is.
	ReasonWaitingForHub = "WaitingForHub"
	// ReasonKubeconfigNotWritten: the init Job succeeded and the server's
	// kubeconfig Secret is empty all the same; init is run again.
	ReasonKubeconfigNotWritten = "KubeconfigNotWritten"
)

const (
	// addonUID is the user of the add-on images (distroless nonroot). It is
	// set as a number so that the kubelet can tell it is not root.
	addonUID = 65532

	// adminKubeconfigDir is where the init Job mounts kcp's admin
	// kubeconfig for the add-on's workspace.
	adminKubeconfigDir = "/etc/railgrid/admin"
	// kubeconfigFile is the file a kubeconfig Secret's key is mounted as.
	kubeconfigFile = "kubeconfig"

	// initRetryInterval is how long a failed init Job is left to be read
	// before it is run again. The Job itself makes one attempt, so this is
	// the only pace init is retried at.
	initRetryInterval = time.Minute
	// initDeadline ends an init that does not: a pod that never starts, an
	// init that waits for something that never comes. It fails the Job, and
	// the Job is run again like any failed one. An init that does not end
	// would also keep the hub from taking in the add-ons that wait to be
	// hosted (package hub).
	initDeadline = 10 * time.Minute
)

// serviceURL is where kcp reaches the add-on's server: spec.url when the
// administrator gives the add-on an address of its own, for a kcp outside the
// cluster, and otherwise its Service, by the name every pod of the cluster
// resolves. The server serves TLS with a certificate of the Platform's
// internal CA for that name (reconcileServer), which kcp verifies.
func serviceURL(addon *operatorv1alpha1.PlatformAddon, entry catalog.Entry) string {
	if addon.Spec.URL != "" {
		return addon.Spec.URL
	}
	return fmt.Sprintf("https://%s.%s.svc:%d", resources.AddonServiceName(addon), addon.Namespace, entry.Port)
}

// reconcileInit runs the add-on's init for the current inputs and sets
// Initialized. init installs the add-on into its kcp workspace as kcp's
// admin, registers the Service's URL there and writes the kubeconfig the
// server runs with into a Secret of this namespace.
//
// The Job is keyed by a hash of everything init reads. While the hash is
// status.initHash and the kubeconfig is there, nothing runs. A changed hash
// runs a new Job, and until that succeeds the step is not satisfied, which
// keeps the server's Deployment as it is.
//
// A Job is started only against a hub that is rolled out and ready
// (placement.hubWaiting), the first time and after a failure alike. The hub
// is what creates the add-on's workspace and serves what init reads there,
// and with embedded kcp it is kcp: a restart takes kcp away and gives its
// admin a new token, so an init started during one fails on a refused
// connection or, with the token it mounted, on Unauthorized. That is also
// why the Job makes one attempt and the retries are made here: the Job
// controller would start the next pod whatever the hub is doing. A Job that
// is running when the hub goes is left to end; if it fails, it is run again
// once the hub is back.
func (r *Reconciler) reconcileInit(ctx context.Context, p *pass) (step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionInitialized
	addon, entry := p.addon, p.entry

	adminKubeconfig, server, ca, err := workspaceKubeconfig(p.adminKubeconfig, entry.Workspace())
	if err != nil {
		return p.unsatisfied(condition, ReasonAdminKubeconfigInvalid, err.Error()), nil
	}

	kubeconfigSecret := resources.AddonKubeconfigSecretName(addon)
	image := resources.AddonImage(p.platform, addon)
	input := catalog.InitInput{
		AdminKubeconfigPath:   path.Join(adminKubeconfigDir, kubeconfigFile),
		URL:                   p.placement.endpoint(addon.Status.URL),
		WriteKubeconfigSecret: addon.Namespace + "/" + kubeconfigSecret,
		ExtraEnv:              addon.Spec.Env,
	}
	if addon.Spec.Config != nil {
		input.Config = addon.Spec.Config.Raw
	}
	args, err := entry.InitArgs(input)
	if err != nil {
		return p.unsatisfied(condition, ReasonInvalidSpec, err.Error()), nil
	}
	env, err := entry.InitEnv(input)
	if err != nil {
		return p.unsatisfied(condition, ReasonInvalidSpec, err.Error()), nil
	}

	// Of the admin kubeconfig, the server and the CA are what init copies
	// into the kubeconfig it writes; a rotated admin credential alone
	// changes nothing init leaves behind.
	hashInputs := map[string]any{
		"image":     image,
		"args":      args,
		"env":       env,
		"workspace": entry.Workspace(),
		"server":    server,
		"ca":        ca,
	}
	if len(p.optionalAvailable) > 0 {
		hashInputs["optional"] = p.optionalAvailable
	}
	hash, err := jobrunner.HashOf(hashInputs)
	if err != nil {
		return step{}, err
	}

	// An init that is to run is given the admin kubeconfig the API server
	// has now: the one of the hub's last start would be refused, and the
	// cache may still hold it when the hub is first seen ready.
	if addon.Status.InitHash != hash {
		fresh, err := readAdminKubeconfig(ctx, r.apiReader, p.platform)
		if err != nil {
			return step{}, err
		}
		if len(fresh) == 0 {
			return p.unsatisfied(condition, ReasonPlatformNotReady, noAdminKubeconfig(p.platform)), nil
		}
		if adminKubeconfig, _, _, err = workspaceKubeconfig(fresh, entry.Workspace()); err != nil {
			return p.unsatisfied(condition, ReasonAdminKubeconfigInvalid, err.Error()), nil
		}
	}
	if err := r.applyInitPrerequisites(ctx, addon, adminKubeconfig); err != nil {
		return step{}, err
	}

	// Read from the API server: the Job's pod writes this Secret, and the
	// cache may not have seen it yet when the Job is seen complete.
	written := &corev1.Secret{}
	if err := r.apiReader.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: kubeconfigSecret}, written); err != nil {
		return step{}, err
	}
	hasKubeconfig := len(written.Data[resources.KubeconfigKey]) > 0

	initialized := func() step {
		addon.Status.InitHash = hash
		addon.Status.URL = input.URL
		addon.Status.KubeconfigSecretRef = &operatorv1alpha1.SecretKeyReference{Name: kubeconfigSecret, Key: resources.KubeconfigKey}
		return p.satisfied(condition, ReasonInitialized, fmt.Sprintf("init ran for the current inputs (%s)", hash[:10]))
	}

	job := initJob(addon, hash, image, args, env)
	if addon.Status.InitHash == hash && hasKubeconfig {
		// The record of this init is in status; its Job may be gone.
		if err := r.jobs().DeleteSuperseded(ctx, addon, jobLabels(addon, componentInit), job.Name); err != nil {
			return step{}, err
		}
		return initialized(), nil
	}

	runner := r.jobs()
	runner.RetryInterval = initRetryInterval
	runner.Hold = p.placement.hubWaiting != ""
	outcome, err := runner.Run(ctx, addon, jobLabels(addon, componentInit), job, true)
	if err != nil {
		return step{}, err
	}
	rerun := ""
	if addon.Status.InitHash != "" && addon.Status.InitHash != hash {
		rerun = ". The server keeps running as it was initialized until init has run for the changed inputs"
	}
	switch outcome.Phase {
	case jobrunner.Succeeded:
		if !hasKubeconfig {
			// Someone emptied or replaced the Secret after init wrote
			// it. init is idempotent: it is run again.
			if err := jobrunner.Delete(ctx, r.client, job); err != nil {
				return step{}, err
			}
			return p.unsatisfied(condition, ReasonKubeconfigNotWritten, fmt.Sprintf(
				"Job %s succeeded but Secret %s has no kubeconfig; init is run again", job.Name, kubeconfigSecret)), nil
		}
		return initialized(), nil
	case jobrunner.Failed:
		s := p.unsatisfied(condition, ReasonInitFailed, outcome.Message+rerun)
		s.after = outcome.After
		return s, nil
	case jobrunner.Held:
		// The hub's workload is watched: its rollout ending makes the pass
		// that starts the Job.
		message := fmt.Sprintf("init runs once the hub of Platform %s is rolled out and ready: %s", p.platform.Name, p.placement.hubWaiting)
		if outcome.Message != "" {
			message = fmt.Sprintf("%s. It is run again once the hub of Platform %s is rolled out and ready: %s", outcome.Message, p.platform.Name, p.placement.hubWaiting)
		}
		return p.unsatisfied(condition, ReasonWaitingForHub, message+rerun), nil
	default:
		return p.unsatisfied(condition, ReasonInitRunning, outcome.Message+rerun), nil
	}
}

// readAdminKubeconfig is kcp's admin kubeconfig, read through reader from the
// Secret the Platform names. Empty, with no error, when the Secret or its
// key is not there yet. The requirements step reads it from the cache; init
// reads it from the API server, because with embedded kcp the hub writes it
// on every start with the token kcp made for that start, and the cache may
// still hold the one before.
func readAdminKubeconfig(ctx context.Context, reader client.Reader, platform *operatorv1alpha1.Platform) ([]byte, error) {
	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: ref.Name}, secret); err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("reading kcp's admin kubeconfig from Secret %s: %w", ref.Name, err)
	}
	return secret.Data[ref.Key], nil
}

// noAdminKubeconfig is the message of a step that has no admin kubeconfig.
func noAdminKubeconfig(platform *operatorv1alpha1.Platform) string {
	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	return fmt.Sprintf("Secret %s has no kcp admin kubeconfig under %q yet", ref.Name, ref.Key)
}

// applyInitPrerequisites keeps what the init Job's pod needs before it
// starts: kcp's admin kubeconfig for the add-on's workspace, the Secret init
// writes the server's kubeconfig into, and an identity that may write that
// one Secret and nothing else. The Secret is made here, empty, so that the
// identity needs no permission to create Secrets.
func (r *Reconciler) applyInitPrerequisites(ctx context.Context, addon *operatorv1alpha1.PlatformAddon, adminKubeconfig []byte) error {
	labels := resources.AddonLabels(addon)
	identityLabels := jobLabels(addon, componentInit)

	admin := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonAdminKubeconfigSecretName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, admin, func() error {
		admin.Labels = resources.MergeLabels(admin.Labels, identityLabels)
		admin.Type = corev1.SecretTypeOpaque
		admin.Data = map[string][]byte{resources.KubeconfigKey: adminKubeconfig}
		return nil
	}); err != nil {
		return fmt.Errorf("admin kubeconfig Secret: %w", err)
	}

	// Its data is init's: the mutation sets labels and nothing else.
	kubeconfig := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonKubeconfigSecretName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, kubeconfig, func() error {
		kubeconfig.Labels = resources.MergeLabels(kubeconfig.Labels, labels)
		if kubeconfig.Type == "" {
			kubeconfig.Type = corev1.SecretTypeOpaque
		}
		return nil
	}); err != nil {
		return fmt.Errorf("server kubeconfig Secret: %w", err)
	}

	// The three share a name (resources.AddonInitServiceAccountName and
	// resources.AddonInitRoleName are the same string).
	name := resources.AddonInitRoleName(addon)
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonInitServiceAccountName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, account, func() error {
		account.Labels = resources.MergeLabels(account.Labels, identityLabels)
		return nil
	}); err != nil {
		return fmt.Errorf("init ServiceAccount: %w", err)
	}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, role, func() error {
		role.Labels = resources.MergeLabels(role.Labels, identityLabels)
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			ResourceNames: []string{kubeconfig.Name},
			Verbs:         []string{"get", "update"},
		}}
		return nil
	}); err != nil {
		return fmt.Errorf("init Role: %w", err)
	}
	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: name}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, binding, func() error {
		binding.Labels = resources.MergeLabels(binding.Labels, identityLabels)
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account.Name, Namespace: addon.Namespace}}
		return nil
	}); err != nil {
		return fmt.Errorf("init RoleBinding: %w", err)
	}
	return nil
}

// initJob is the Job that runs the add-on's init for the inputs that hash to
// hash. Its pod is the only one that mounts kcp's admin kubeconfig, and the
// only one with a token for this cluster: init writes the server's
// kubeconfig Secret with it.
func initJob(addon *operatorv1alpha1.PlatformAddon, hash, image string, args []string, env []corev1.EnvVar) *batchv1.Job {
	const adminVolume = "admin-kubeconfig"
	labels := jobLabels(addon, componentInit)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: addon.Namespace,
			Name:      resources.AddonInitJobName(addon, hash),
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			// One attempt: the controller makes the next one, and only
			// against a hub that is ready (reconcileInit).
			BackoffLimit:          ptr.To[int32](0),
			ActiveDeadlineSeconds: ptr.To(int64(initDeadline / time.Second)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					ServiceAccountName:           resources.AddonInitServiceAccountName(addon),
					AutomountServiceAccountToken: ptr.To(true),
					SecurityContext:              resources.RestrictedPodSecurityContext(addonUID),
					Containers: []corev1.Container{{
						Name:            "init",
						Image:           image,
						Args:            args,
						Env:             env,
						SecurityContext: resources.RestrictedContainerSecurityContext(),
						VolumeMounts: []corev1.VolumeMount{{
							Name: adminVolume, MountPath: adminKubeconfigDir, ReadOnly: true,
						}},
						// init writes no termination message: the end
						// of its log is what says why it failed.
						TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
					}},
					Volumes: []corev1.Volume{{
						Name: adminVolume,
						VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: resources.AddonAdminKubeconfigSecretName(addon),
							Items:      []corev1.KeyToPath{{Key: resources.KubeconfigKey, Path: kubeconfigFile}},
						}},
					}},
				},
			},
		},
	}
}
