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

// Package jobrunner runs a Job keyed by the hash of its inputs on behalf of
// the object that owns it: a PlatformAddon's init and database Jobs, and the
// database Job of metering, which a Platform owns.
package jobrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// BackoffLimit is how often a Job's pod is retried before the Job
	// fails: with the Job controller's doubling delay, about ten minutes of
	// a Postgres that is not answering yet. An add-on's init Job has no
	// such retries (package addon says why).
	BackoffLimit = 6

	// RetryInterval is how long a failed Job is left to be read before it
	// is deleted and run again. What failed it (kcp restarting, a database
	// that was down) usually passes without a change to the spec, and a
	// change to the spec makes a new Job at once.
	RetryInterval = 5 * time.Minute

	// NameLabel is the label the Job controller puts on a Job's pods.
	NameLabel = "batch.kubernetes.io/job-name"

	// maxFailureMessage bounds what of a pod's termination message goes
	// into a condition.
	maxFailureMessage = 1024
)

// Phase is where a Job stands.
type Phase int

const (
	Running Phase = iota
	Succeeded
	Failed
	// Held: Runner.Hold kept a Job from being started.
	Held
)

// Outcome is where a Job keyed by its inputs stands.
type Outcome struct {
	Phase Phase
	// Message describes a Job that has not succeeded; of a Job that is
	// held, it is empty when there is none and says how the last one failed
	// otherwise.
	Message string
	// After, for a failed Job, is when it is run again.
	After time.Duration
}

// Runner runs the Jobs of one controller.
type Runner struct {
	// Client reads from the cache and writes.
	Client client.Client
	// APIReader reads the pods of a failed Job, which no controller
	// watches.
	APIReader client.Reader
	// Scheme sets the owner references.
	Scheme *runtime.Scheme
	// Now is the clock a failed Job's retry is timed with; nil is
	// time.Now.
	Now func() time.Time
	// RetryInterval is how long a failed Job is left before it is run
	// again; zero is the package's RetryInterval.
	RetryInterval time.Duration
	// Hold says no Job is to be started now: what the Job needs is not
	// there. One that is missing is not created and one that failed is not
	// deleted to run again, and Run reports Held. A Job that runs is left
	// to end, and one that succeeded has succeeded.
	Hold bool
}

// HashOf is a hash of v's JSON form: the key of a Job by its inputs.
func HashOf(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("hashing inputs: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Run brings owner to the one Job desired describes and reports where that
// Job stands. desired's name carries the hash of its inputs: a Job with the
// same labels under another name ran for other inputs and is deleted, a Job
// under this name is left as it is, and one that is missing is created. A
// failed Job is deleted, to be created again, once it is RetryInterval old.
// With Hold set, no Job is started: neither the first nor one after a
// failure. labels select owner's Jobs of this kind; desired carries them.
//
// podMessages says whether a failed pod's termination message may be shown in
// a condition: not when the pod handles a password.
func (r Runner) Run(ctx context.Context, owner client.Object, labels map[string]string, desired *batchv1.Job, podMessages bool) (Outcome, error) {
	if err := r.DeleteSuperseded(ctx, owner, labels, desired.Name); err != nil {
		return Outcome{}, err
	}

	job := &batchv1.Job{}
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(desired), job)
	if apierrors.IsNotFound(err) {
		if r.Hold {
			return Outcome{Phase: Held}, nil
		}
		if err := resources.SetOwner(owner, desired, r.Scheme); err != nil {
			return Outcome{}, err
		}
		if err := r.Client.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
			return Outcome{}, err
		}
		return Outcome{Message: fmt.Sprintf("Job %s was created", desired.Name)}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	// The name carries the owner's name and the inputs' hash, and a Job
	// under it that is not the owner's ran something else.
	if !metav1.IsControlledBy(job, owner) {
		kind := "object"
		if gvk, err := apiutil.GVKForObject(owner, r.Scheme); err == nil {
			kind = gvk.Kind
		}
		return Outcome{}, fmt.Errorf("job %s exists and is not %s %s's: delete it to have the %s's own run", job.Name, kind, owner.GetName(), kind)
	}
	if !job.DeletionTimestamp.IsZero() {
		return Outcome{Message: fmt.Sprintf("Job %s is being deleted to run again", job.Name)}, nil
	}

	switch finished := Finished(job); {
	case finished == nil:
		message := fmt.Sprintf("Job %s is running", job.Name)
		if job.Status.Failed > 0 {
			message = fmt.Sprintf("Job %s is running; %d attempt(s) failed", job.Name, job.Status.Failed)
			if podMessages {
				message += r.podFailure(ctx, job)
			}
		}
		return Outcome{Message: message}, nil
	case finished.Type == batchv1.JobComplete:
		return Outcome{Phase: Succeeded}, nil
	default:
		message := fmt.Sprintf("Job %s failed (%s): %s", job.Name, finished.Reason, finished.Message)
		if podMessages {
			message += r.podFailure(ctx, job)
		} else {
			message += fmt.Sprintf(". Its pod's logs say why (kubectl logs job/%s)", job.Name)
		}
		if r.Hold {
			return Outcome{Phase: Held, Message: message}, nil
		}
		left := r.retryInterval() - r.now().Sub(finished.LastTransitionTime.Time)
		if left > 0 {
			return Outcome{Phase: Failed, Message: message, After: left}, nil
		}
		if err := Delete(ctx, r.Client, job); err != nil {
			return Outcome{}, err
		}
		// The Job's deletion is an event of an owned object: the next
		// pass, which creates it again, needs no timer.
		return Outcome{Phase: Failed, Message: message + ". It is being run again"}, nil
	}
}

func (r Runner) retryInterval() time.Duration {
	if r.RetryInterval > 0 {
		return r.RetryInterval
	}
	return RetryInterval
}

func (r Runner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// Finished is the Complete or Failed condition of a Job that has ended, nil
// while it has not.
func Finished(job *batchv1.Job) *batchv1.JobCondition {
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

// DeleteSuperseded deletes owner's Jobs with labels other than keep, with
// their pods: they ran, or still run, for inputs that changed. An empty keep
// deletes them all.
func (r Runner) DeleteSuperseded(ctx context.Context, owner client.Object, labels map[string]string, keep string) error {
	var jobs batchv1.JobList
	if err := r.Client.List(ctx, &jobs, client.InNamespace(owner.GetNamespace()), client.MatchingLabels(labels)); err != nil {
		return err
	}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if job.Name == keep || !job.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(job, owner) {
			continue
		}
		if err := Delete(ctx, r.Client, job); err != nil {
			return err
		}
	}
	return nil
}

// Delete deletes a Job and, in the background, its pods.
func Delete(ctx context.Context, c client.Client, job *batchv1.Job) error {
	err := c.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))
	return client.IgnoreNotFound(err)
}

// podFailure is the termination message of the Job's most recent pod that
// failed, as a suffix for a condition's message; empty when there is none to
// be had. The pods are read from the API server: no controller watches pods.
func (r Runner) podFailure(ctx context.Context, job *batchv1.Job) string {
	var pods corev1.PodList
	if err := r.APIReader.List(ctx, &pods, client.InNamespace(job.Namespace), client.MatchingLabels{NameLabel: job.Name}); err != nil {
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
