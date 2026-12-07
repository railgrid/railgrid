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
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// jobBackoffLimit is how often a Job's pod is retried before the Job
	// fails: with the Job controller's doubling delay, about ten minutes of
	// a kcp or a Postgres that is not answering yet.
	jobBackoffLimit = 6

	// jobRetryInterval is how long a failed Job is left to be read before
	// it is deleted and run again. What failed it (kcp restarting, a
	// database that was down) usually passes without a change to the spec,
	// and a change to the spec makes a new Job at once.
	jobRetryInterval = 5 * time.Minute

	// jobNameLabel is the label the Job controller puts on a Job's pods.
	jobNameLabel = "batch.kubernetes.io/job-name"

	// maxFailureMessage bounds what of a pod's termination message goes
	// into a condition.
	maxFailureMessage = 1024
)

type jobPhase int

const (
	jobRunning jobPhase = iota
	jobSucceeded
	jobFailed
)

// jobOutcome is where a Job keyed by its inputs stands.
type jobOutcome struct {
	phase jobPhase
	// message describes a Job that has not succeeded.
	message string
	// after, for a failed Job, is when it is run again.
	after time.Duration
}

// runJob brings the add-on to the one Job desired describes and reports where
// that Job stands. desired's name carries the hash of its inputs: a Job of
// the same component under another name ran for other inputs and is deleted,
// a Job under this name is left as it is, and one that is missing is created.
// A failed Job is deleted, to be created again, once it is jobRetryInterval
// old.
//
// podMessages says whether a failed pod's termination message may be shown in
// a condition: not when the pod handles a password.
func (r *Reconciler) runJob(ctx context.Context, addon *operatorv1alpha1.PlatformAddon, component string, desired *batchv1.Job, podMessages bool) (jobOutcome, error) {
	if err := r.deleteSupersededJobs(ctx, addon, component, desired.Name); err != nil {
		return jobOutcome{}, err
	}

	job := &batchv1.Job{}
	err := r.client.Get(ctx, client.ObjectKeyFromObject(desired), job)
	if apierrors.IsNotFound(err) {
		if err := resources.SetOwner(addon, desired, r.scheme); err != nil {
			return jobOutcome{}, err
		}
		if err := r.client.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
			return jobOutcome{}, err
		}
		return jobOutcome{message: fmt.Sprintf("Job %s was created", desired.Name)}, nil
	}
	if err != nil {
		return jobOutcome{}, err
	}
	// The name carries the add-on's name and the inputs' hash, and a Job
	// under it that is not the add-on's ran something else.
	if !metav1.IsControlledBy(job, addon) {
		return jobOutcome{}, fmt.Errorf("job %s exists and is not PlatformAddon %s's: delete it to have the add-on's own run", job.Name, addon.Name)
	}
	if !job.DeletionTimestamp.IsZero() {
		return jobOutcome{message: fmt.Sprintf("Job %s is being deleted to run again", job.Name)}, nil
	}

	switch finished := finishedCondition(job); {
	case finished == nil:
		message := fmt.Sprintf("Job %s is running", job.Name)
		if job.Status.Failed > 0 {
			message = fmt.Sprintf("Job %s is running; %d attempt(s) failed", job.Name, job.Status.Failed)
			if podMessages {
				message += r.podFailure(ctx, job)
			}
		}
		return jobOutcome{message: message}, nil
	case finished.Type == batchv1.JobComplete:
		return jobOutcome{phase: jobSucceeded}, nil
	default:
		message := fmt.Sprintf("Job %s failed (%s): %s", job.Name, finished.Reason, finished.Message)
		if podMessages {
			message += r.podFailure(ctx, job)
		} else {
			message += fmt.Sprintf(". Its pod's logs say why (kubectl logs job/%s)", job.Name)
		}
		left := jobRetryInterval - r.now().Sub(finished.LastTransitionTime.Time)
		if left > 0 {
			return jobOutcome{phase: jobFailed, message: message, after: left}, nil
		}
		if err := r.deleteJob(ctx, job); err != nil {
			return jobOutcome{}, err
		}
		// The Job's deletion is an event of an owned object: the next
		// pass, which creates it again, needs no timer.
		return jobOutcome{phase: jobFailed, message: message + ". It is being run again"}, nil
	}
}

// finishedCondition is the Complete or Failed condition of a Job that has
// ended, nil while it has not.
func finishedCondition(job *batchv1.Job) *batchv1.JobCondition {
	for i := range job.Status.Conditions {
		condition := &job.Status.Conditions[i]
		if condition.Status != corev1.ConditionTrue {
			continue
		}
		if condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed {
			return condition
		}
	}
	return nil
}

// deleteSupersededJobs deletes the add-on's Jobs of component other than
// keep, with their pods: they ran, or still run, for inputs that changed.
func (r *Reconciler) deleteSupersededJobs(ctx context.Context, addon *operatorv1alpha1.PlatformAddon, component, keep string) error {
	var jobs batchv1.JobList
	if err := r.client.List(ctx, &jobs, client.InNamespace(addon.Namespace), client.MatchingLabels(jobLabels(addon, component))); err != nil {
		return err
	}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if job.Name == keep || !job.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(job, addon) {
			continue
		}
		if err := r.deleteJob(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

// deleteJob deletes a Job and, in the background, its pods.
func (r *Reconciler) deleteJob(ctx context.Context, job *batchv1.Job) error {
	err := r.client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))
	return client.IgnoreNotFound(err)
}

// podFailure is the termination message of the Job's most recent pod that
// failed, as a suffix for a condition's message; empty when there is none to
// be had. The pods are read from the API server: the controller does not
// watch pods.
func (r *Reconciler) podFailure(ctx context.Context, job *batchv1.Job) string {
	var pods corev1.PodList
	if err := r.apiReader.List(ctx, &pods, client.InNamespace(job.Namespace), client.MatchingLabels{jobNameLabel: job.Name}); err != nil {
		ctrl.LoggerFrom(ctx).V(2).Info("Listing the pods of a failed Job failed", "job", job.Name, "error", err.Error())
		return ""
	}
	var latest *corev1.Pod
	var message string
	for i := range pods.Items {
		pod := &pods.Items[i]
		found := terminationMessage(pod)
		if found == "" {
			continue
		}
		if latest == nil || latest.CreationTimestamp.Before(&pod.CreationTimestamp) {
			latest, message = pod, found
		}
	}
	if latest == nil {
		return ""
	}
	// The end of a log is where the error is.
	if len(message) > maxFailureMessage {
		message = "..." + message[len(message)-maxFailureMessage:]
	}
	return fmt.Sprintf(". Pod %s: %s", latest.Name, message)
}

// terminationMessage is what a failed container of pod left: its termination
// message, which is the end of its log when it wrote none, or its exit code.
func terminationMessage(pod *corev1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		terminated := status.State.Terminated
		if terminated == nil {
			terminated = status.LastTerminationState.Terminated
		}
		if terminated == nil || terminated.ExitCode == 0 {
			continue
		}
		if message := strings.TrimSpace(terminated.Message); message != "" {
			return message
		}
		return fmt.Sprintf("%s (exit code %d)", terminated.Reason, terminated.ExitCode)
	}
	return ""
}

// restrictedPodSecurityContext and restrictedContainerSecurityContext are
// the restricted pod security profile, as user uid. The volumes are made
// writable for the user's group, since the container cannot chown them.
func restrictedPodSecurityContext(uid int64) *corev1.PodSecurityContext {
	nonRoot := true
	return &corev1.PodSecurityContext{
		RunAsNonRoot:        &nonRoot,
		RunAsUser:           &uid,
		RunAsGroup:          &uid,
		FSGroup:             &uid,
		FSGroupChangePolicy: fsGroupChangePolicy(),
		SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func fsGroupChangePolicy() *corev1.PodFSGroupChangePolicy {
	policy := corev1.FSGroupChangeOnRootMismatch
	return &policy
}

func restrictedContainerSecurityContext() *corev1.SecurityContext {
	no := false
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: &no,
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}
