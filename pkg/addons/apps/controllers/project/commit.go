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

package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// Keeping git in step with the working copy.
//
// Edits land in the working copy (and stream into the development sandbox)
// at once; git is the durable copy, and it converges here: the working
// copy's ledger (Project.status.workspace) holds the uncommitted paths, and
// this pass commits them. Nothing is posted after a write: a write changes
// the Project's status, which wakes this reconciler, so a burst of edits
// collapses into one commit, and a commit that fails is retried by the next
// pass.
//
// A commit is asked of the code add-on, as this add-on, through its own
// export's virtual workspace (utils/codecommit). The add-on first stages an
// immutable bundle there, then reserves the request in the ledger, and only
// then calls the keyed commit verb: a lost answer is replayed with the same
// request and bundle, and the code add-on answers with the same
// RepositoryCommit. That object is what this pass follows, over its watch,
// to settlement.
//
// The working copy is this replica's files (appsworkspace.FileStore). The
// reconcilers run on the leader, so this converges the leader's copy: with
// one replica, the copy every verb wrote.

// retryPendingCommitAnnotation is a person's signal to replay one blocked
// request. Its value is `<requestID>:<fresh-token>`: the request ID fences
// it to one intent and the token makes each retry distinct.
const retryPendingCommitAnnotation = "apps.ai.railgrid.ai/retry-pending-commit"

// skipCICommitsAnnotation opts a Project's automatic workspace commits out of
// triggering CI builds by adding "[skip ci]" to the commit subject when set to
// "true". It defaults to false so promotion CI builds run as usual.
const (
	skipCICommitsAnnotation = "apps.ai.railgrid.ai/skip-ci-commits"
	skipCIToken             = "[skip ci]"
)

const (
	repositoryCommitFailedReason     = "RepositoryCommitFailed"
	repositoryCommitFailedMessage    = "The RepositoryCommit failed. Railgrid will automatically retry these dirty source files after a 30-second cooldown."
	repositoryCommitFailedRetryDelay = 30 * time.Second
)

var errPendingRepositoryCommitFailed = errors.New("pending RepositoryCommit failed")

// workingCopy is the working copy of p in the workspace cluster.
func workingCopy(cluster string, p *appsv1alpha1.Project) appsworkspace.Scope {
	return appsworkspace.Scope{Cluster: cluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
}

// Config implements codecommit.Configs: a workspace's client config, as the
// add-on, from the manager that engaged it.
func (r *Reconciler) Config(ctx context.Context, cluster string) (*rest.Config, error) {
	cl, err := r.clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return nil, err
	}
	return cl.GetConfig(), nil
}

// code reaches the code add-on's verbs.
func (r *Reconciler) code() *codecommit.Client {
	return &codecommit.Client{Configs: r}
}

// commitOutcome reports what commitWorkspace left behind.
type commitOutcome struct {
	// dirty means uncommitted work remains — waiting on something an event
	// announces (an idle turn, a Ready repository, a landing commit).
	dirty bool
	// retry means work remains that nothing will announce (files beyond one
	// commit's bounds, a failed call): the caller requeues with backoff.
	retry bool
	// retryAfter schedules a terminal failed RepositoryCommit after its
	// persisted cooldown, even if watch events enqueue this Project meanwhile.
	retryAfter time.Duration
}

// commitWorkspace commits the working copy's uncommitted paths to the
// project's Repository, and follows a commit in flight to settlement. c is
// the manager's client in the project's workspace: the Project, its ledger
// and the RepositoryCommit are all read and written through it.
func (r *Reconciler) commitWorkspace(ctx context.Context, c client.Client, scope appsworkspace.Scope, p *appsv1alpha1.Project, repo *unstructured.Unstructured) (commitOutcome, error) {
	if r.Files == nil {
		return commitOutcome{}, nil // no working copy to commit
	}
	b := p.Spec.Repository

	// A Repository a person attached (set-repository), or one a rename put
	// in place of a taken name, gets the whole working copy as its first
	// commit. The annotation is the once-only record, cleared as soon as the
	// paths are in the ledger; the union it performs is idempotent if this
	// pass runs again before the clear lands.
	if b != nil && strings.TrimSpace(b.RepositoryRef) != "" && p.Annotations[bindings.InitializeRepositoryAnnotation] == b.RepositoryRef {
		if err := r.Files.InitializeRepositorySource(ctx, scope); err != nil {
			return commitOutcome{dirty: true}, fmt.Errorf("initialize repository source: %w", err)
		}
		if c != nil {
			if err := patchProjectAnnotation(ctx, c, p, bindings.InitializeRepositoryAnnotation, ""); err != nil {
				return commitOutcome{dirty: true}, fmt.Errorf("clear repository initialization request: %w", err)
			}
		}
	}

	// Finish a settlement that was recorded but not applied (a pass that
	// died between the two).
	if _, err := r.Files.ReconcileCommitSettlement(ctx, scope); err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("reconcile commit settlement: %w", err)
	}

	// A reserved commit intent is completed from its immutable Code bundle,
	// even if the original action response was lost. Newer workspace edits wait
	// until that one intent settles.
	pending, hasPending, err := r.Files.PendingCommit(ctx, scope)
	if err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("read pending commit: %w", err)
	}
	// An older bundle may contain inferred deletions. Rebuild from the
	// current ledger and leave any already-created RepositoryCommit to settle.
	if hasPending && pending.RequestID != "" && pending.Name == "" && !pending.ExplicitDeletionsVerified {
		return r.recoverUnverifiedCommit(ctx, c, p, scope, pending)
	}
	if hasPending && pending.BlockedReason == repositoryCommitFailedReason {
		return r.failedPendingCommitCooldown(ctx, c, p, repo, scope, pending)
	}
	if hasPending {
		if pending.BlockedReason != "" {
			token := pendingCommitRetryToken(p, pending)
			if token != "" && token != pending.RetryToken {
				var retried bool
				if pending.Name == "" {
					retried, err = r.Files.RetryBlockedPendingCommit(ctx, scope, pending.RequestID, token)
				} else {
					retried, err = r.Files.RetryNamedBlockedPendingCommit(ctx, scope, pending.RequestID, pending.Name, token)
				}
				if err != nil {
					return commitOutcome{dirty: true, retry: true}, fmt.Errorf("acknowledge pending commit retry: %w", err)
				}
				if !retried {
					return commitOutcome{dirty: true}, nil // a concurrent settlement or newer request won
				}
				pending, hasPending, err = r.Files.PendingCommit(ctx, scope)
				if err != nil {
					return commitOutcome{dirty: true, retry: true}, fmt.Errorf("read retried pending commit: %w", err)
				}
				if !hasPending {
					return commitOutcome{dirty: true}, nil
				}
			} else if pending.Name == "" {
				return commitOutcome{dirty: true}, nil
			} else {
				// A named block still watches its RepositoryCommit. If the same CR
				// reappears, settle it even without an operator retry; if it remains
				// gone, do not replay the expired bundle automatically.
				resolved, err := r.resolvePendingCommit(ctx, c, p, repo, scope, pending)
				if errors.Is(err, errPendingRepositoryCommitFailed) {
					return r.failedPendingCommitCooldown(ctx, c, p, repo, scope, pending)
				}
				if err != nil {
					return commitOutcome{dirty: true}, err
				}
				if resolved {
					return commitOutcome{dirty: true, retry: true}, nil
				}
				return commitOutcome{dirty: true}, nil
			}
		}
		if pending.RequestID != "" && pending.Name == "" {
			if err := r.ensurePendingCommit(ctx, p, repo, scope, pending); err != nil {
				if blocked, blockErr := r.blockPendingCommitReplay(ctx, scope, pending, err); blocked {
					if blockErr != nil {
						return commitOutcome{dirty: true, retry: true}, blockErr
					}
					return commitOutcome{dirty: true}, nil
				}
				return commitOutcome{dirty: true, retry: true}, fmt.Errorf("resume reserved commit: %w", err)
			}
			return commitOutcome{dirty: true}, nil // wait for the RepositoryCommit watch
		}
		resolved, err := r.resolvePendingCommit(ctx, c, p, repo, scope, pending)
		if errors.Is(err, errPendingRepositoryCommitFailed) {
			return r.failedPendingCommitCooldown(ctx, c, p, repo, scope, pending)
		}
		if err != nil {
			if blocked, blockErr := r.blockPendingCommitReplay(ctx, scope, pending, err); blocked {
				if blockErr != nil {
					return commitOutcome{dirty: true, retry: true}, blockErr
				}
				return commitOutcome{dirty: true}, nil
			}
		}
		if err != nil || !resolved {
			return commitOutcome{dirty: true}, err
		}
	}
	if b == nil || strings.TrimSpace(b.RepositoryRef) == "" {
		return commitOutcome{}, nil
	}

	sourceRevision, err := r.Files.SourceRevision(ctx, scope)
	if err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("read workspace source revision: %w", err)
	}
	paths, err := r.Files.UncommittedPaths(ctx, scope)
	if err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("list uncommitted paths: %w", err)
	}
	if len(paths) == 0 {
		return commitOutcome{}, nil
	}
	if err := r.Files.VerifySourceTree(ctx, scope, sourceRevision); err != nil {
		return commitOutcome{dirty: true}, err
	}
	if !repositoryReady(repo) {
		return commitOutcome{dirty: true}, nil // repository still provisioning; its watch wakes us
	}
	// The payload is the current bytes and the recorded deletions; binaries
	// travel base64 (the verb's input declares the encoding). A file over
	// the per-file bound is skipped and stays dirty without a requeue, so it
	// neither blocks the others nor spins the reconciler. Files past the
	// bundle's bound are committed on the next pass, at once.
	sort.Strings(paths)
	deletions, err := r.Files.SourceDeletions(ctx, scope, sourceRevision)
	if err != nil {
		return commitOutcome{dirty: true, retry: errors.Is(err, appsworkspace.ErrSourceRevisionConflict)}, err
	}
	bundle, err := r.buildCommitBundle(ctx, scope, paths, deletions)
	if err != nil {
		return commitOutcome{dirty: true}, err
	}
	r.noteSkippedPaths(ctx, scope, bundle.skipped)
	if len(bundle.files) == 0 && len(bundle.deletePaths) == 0 {
		return commitOutcome{dirty: bundle.deferred || len(bundle.skipped) > 0, retry: bundle.deferred}, nil
	}

	writtenPaths := make([]string, 0, len(bundle.files))
	for _, f := range bundle.files {
		writtenPaths = append(writtenPaths, f.Path)
	}
	digest, err := r.Files.WorkspaceDigest(ctx, scope, bundle.committed)
	if err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("workspace digest for pending commit: %w", err)
	}
	attributions, err := r.Files.SourceAttributions(ctx, scope, bundle.committed)
	if err != nil {
		return commitOutcome{dirty: true}, fmt.Errorf("capture pending commit attributions: %w", err)
	}
	if err := r.Files.VerifySourceRevision(ctx, scope, sourceRevision); err != nil {
		return commitOutcome{dirty: true, retry: true}, nil
	}
	message := commitMessage(writtenPaths, bundle.deletePaths)
	if shouldSkipCICommits(p) {
		message = appendSkipCI(message)
	}
	requestID := uuid.NewString()
	code := r.code()
	staged, err := code.StageBundle(ctx, codecommit.Request{
		Cluster:       scope.Cluster,
		RepositoryRef: b.RepositoryRef,
		RepositoryUID: string(repo.GetUID()),
		Message:       message,
		Files:         bundle.wireFiles(),
	})
	if err != nil {
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("stage workspace commit: %w", err)
	}
	intent := appsworkspace.PendingCommit{
		RequestID:                 requestID,
		RepositoryRef:             b.RepositoryRef,
		RepositoryUID:             string(repo.GetUID()),
		BundleRef:                 staged.BundleRef,
		BundleDigest:              staged.BundleDigest,
		ExplicitDeletionsVerified: true,
		Message:                   message,
		WorkspaceDigest:           digest,
		Paths:                     bundle.committed,
		SourceRevision:            sourceRevision,
		Attributions:              attributions,
	}
	if err := r.Files.ReservePendingCommit(ctx, scope, intent); err != nil {
		if errors.Is(err, appsworkspace.ErrPendingCommitExists) || errors.Is(err, appsworkspace.ErrSourceRevisionConflict) {
			// A different writer reserved a commit or changed source while this
			// bundle was being staged. The bundle is an orphan, but no commit was
			// created; the next pass rebuilds against the current ledger.
			return commitOutcome{dirty: true, retry: true}, nil
		}
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("reserve workspace commit: %w", err)
	}
	created, err := code.Commit(ctx, codecommit.Request{
		Cluster:       scope.Cluster,
		RepositoryRef: intent.RepositoryRef,
		RepositoryUID: intent.RepositoryUID,
		RequestID:     intent.RequestID,
		BundleRef:     intent.BundleRef,
		BundleDigest:  intent.BundleDigest,
		Message:       intent.Message,
		Branch:        intent.Branch,
	})
	if err != nil {
		if blocked, blockErr := r.blockPendingCommitReplay(ctx, scope, intent, err); blocked {
			if blockErr != nil {
				return commitOutcome{dirty: true, retry: true}, blockErr
			}
			return commitOutcome{dirty: true}, nil
		}
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("create reserved workspace commit: %w", err)
	}
	if err := r.Files.BindPendingCommitName(ctx, scope, intent.RequestID, created.Name); err != nil {
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("bind reserved workspace commit: %w", err)
	}
	// The verb answers at once; the RepositoryCommit's watch settles the
	// request, which was recorded before the call.
	klog.FromContext(ctx).Info("RepositoryCommit requested; following it to settlement", "project", p.Name, "commit", created.Name, "files", len(bundle.files), "deletions", len(bundle.deletePaths))
	// Deliberately not resolved here. The RepositoryCommit was created a
	// moment ago by another add-on; reading it back immediately would race
	// its own creation, and a NotFound at that instant is indistinguishable
	// from "the commit is gone", which would clear the record and resend.
	// The watch delivers the object, and the pass it wakes settles it.
	return commitOutcome{dirty: true, retry: bundle.deferred}, nil
}

// commitBundle is one bounded commit payload.
type commitBundle struct {
	files       []codecommit.File
	deletePaths []string
	// committed are the paths this commit settles, deletions included.
	committed []string
	// skipped maps a path that cannot be committed to the reason.
	skipped map[string]string
	// deferred reports files left for the next pass by the bundle bounds.
	deferred bool
}

// wireFiles is the bundle as the commit verb's files: the writes, and the
// deletions as {path, delete}.
func (b commitBundle) wireFiles() []codecommit.File {
	out := make([]codecommit.File, 0, len(b.files)+len(b.deletePaths))
	out = append(out, b.files...)
	for _, path := range b.deletePaths {
		out = append(out, codecommit.File{Path: path, Delete: true})
	}
	return out
}

// buildCommitBundle reads dirty paths into one payload bounded by the code
// add-on's limits (decoded bytes): 2 MiB per text file, 25 MiB per binary,
// 48 MiB and 500 files per commit.
func (r *Reconciler) buildCommitBundle(ctx context.Context, scope appsworkspace.Scope, paths []string, deletions map[string]bool) (commitBundle, error) {
	bundle := commitBundle{skipped: map[string]string{}}
	var total int64
	for _, path := range paths {
		if len(bundle.committed) >= codecommit.BundleMaxFiles {
			bundle.deferred = true
			break
		}
		data, err := r.Files.ReadFileBytes(ctx, scope, path, codecommit.BinaryFileMaxBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if !deletions[path] {
					bundle.skipped[path] = "missing without a source deletion record"
					continue
				}
				bundle.deletePaths = append(bundle.deletePaths, path)
				bundle.committed = append(bundle.committed, path)
				continue
			}
			var tooLarge *appsworkspace.FileTooLargeError
			if errors.As(err, &tooLarge) {
				bundle.skipped[path] = "larger than the 25 MiB per-file limit"
				continue
			}
			return commitBundle{}, fmt.Errorf("read %s: %w", path, err)
		}
		if codecommit.IsText(data) {
			if len(data) > codecommit.TextFileMaxBytes {
				bundle.skipped[path] = "text larger than the 2 MiB per-file commit limit"
				continue
			}
		}
		if total+int64(len(data)) > codecommit.BundleMaxBytes && len(bundle.committed) > 0 {
			bundle.deferred = true
			break
		}
		total += int64(len(data))
		bundle.files = append(bundle.files, codecommit.WireFile(path, data))
		bundle.committed = append(bundle.committed, path)
	}
	return bundle, nil
}

// noteSkippedPaths logs files that stay uncommitted, once per distinct set.
func (r *Reconciler) noteSkippedPaths(ctx context.Context, scope appsworkspace.Scope, skipped map[string]string) {
	key := strings.Join([]string{scope.Cluster, scope.ProjectName, scope.ProjectUID}, "/")
	lines := make([]string, 0, len(skipped))
	for path, reason := range skipped {
		lines = append(lines, path+" ("+reason+")")
	}
	sort.Strings(lines)
	notice := strings.Join(lines, ", ")
	r.noticeMu.Lock()
	defer r.noticeMu.Unlock()
	if r.skipNotices == nil {
		r.skipNotices = map[string]string{}
	}
	if r.skipNotices[key] == notice {
		return
	}
	r.skipNotices[key] = notice
	if notice != "" {
		klog.FromContext(ctx).Info("Files stay uncommitted in the working copy", "project", scope.ProjectName, "files", notice)
	}
}

// settleCommit records and applies the local cleanup for committed paths.
// The settlement only clears paths whose content still has digest, so edits
// made after the commit was sent stay dirty for the next commit.
func (r *Reconciler) settleCommit(ctx context.Context, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) error {
	if err := r.Files.RecordPendingCommitSettlement(ctx, scope, pending.RequestID, pending.Name, pending.WorkspaceDigest, pending.Paths); err != nil {
		return fmt.Errorf("record commit settlement: %w", err)
	}
	if _, err := r.Files.ReconcileCommitSettlement(ctx, scope); err != nil {
		return fmt.Errorf("settle committed paths: %w", err)
	}
	return nil
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Pending commits.
//
// Every commit intent is reserved in the Project ledger before the keyed
// action can create a RepositoryCommit. The reservation contains the request
// ID, immutable staged bundle, and source snapshot; a lost response therefore
// resumes the same action instead of building a new commit from mutable files.
// Once the response binds a RepositoryCommit name, the reconciler follows it
// through the watch until it settles. Nothing is polled: the watch drives each
// follow-up, and a commit queued behind a GitHub rate limit is just a commit
// that takes longer.
//
// The RepositoryCommit is created by the code add-on, not by this
// reconciler, because its spec references a source bundle only that add-on
// can store; the object it names is still the one pointer everything
// converges on.

// repositoryCommitGVK is the code add-on's RepositoryCommit.
var repositoryCommitGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "RepositoryCommit"}

// recoverUnverifiedCommit looks up the keyed object without submitting an old
// bundle, which may contain inferred deletions. The code add-on may have
// accepted it before its answer was lost. Only a confirmed absence permits a
// replacement request.
func (r *Reconciler) recoverUnverifiedCommit(ctx context.Context, c client.Client, p *appsv1alpha1.Project, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) (commitOutcome, error) {
	outcome := commitOutcome{dirty: true, retry: true}
	cluster := scope.Cluster
	if c == nil || cluster == "" || pending.RepositoryUID == "" {
		return outcome, fmt.Errorf("cannot look up reserved RepositoryCommit")
	}
	name := codecommit.KeyedCommitName(cluster, pending.RepositoryUID, pending.RequestID)
	obj, err := readRepositoryCommit(ctx, c, name)
	if apierrors.IsNotFound(err) {
		outcome.retry, err = r.Files.DiscardUnverifiedReservation(ctx, scope, pending.RequestID)
		return outcome, err
	}
	if err != nil {
		return outcome, fmt.Errorf("look up reserved RepositoryCommit %q: %w", name, err)
	}
	if obj.GetAnnotations()["kcp.io/cluster"] != cluster {
		return outcome, fmt.Errorf("reserved RepositoryCommit %q does not belong to logical cluster %q", name, cluster)
	}
	for _, field := range []struct {
		path []string
		want string
	}{
		{[]string{"spec", "repositoryRef"}, pending.RepositoryRef},
		{[]string{"spec", "message"}, pending.Message},
		{[]string{"spec", "branch"}, pending.Branch},
		{[]string{"spec", "source", "bundleRef", "name"}, pending.BundleRef},
		{[]string{"spec", "source", "bundleRef", "digest"}, pending.BundleDigest},
	} {
		value, _, err := unstructured.NestedString(obj.Object, field.path...)
		if err != nil || value != field.want {
			return outcome, fmt.Errorf("reserved RepositoryCommit %q does not match the recorded intent", name)
		}
	}
	if err := r.Files.BindPendingCommitName(ctx, scope, pending.RequestID, name); err != nil && !errors.Is(err, appsworkspace.ErrPendingCommitChanged) {
		return outcome, fmt.Errorf("bind recovered RepositoryCommit %q: %w", name, err)
	}
	return outcome, nil
}

// readRepositoryCommit reads one RepositoryCommit by name through the
// manager's client for the request's cluster: the export claims the kind,
// get, list and watch, for every workspace that accepted it.
func readRepositoryCommit(ctx context.Context, c client.Client, name string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(repositoryCommitGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: name}, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

// patchProjectAnnotation sets (or, with an empty value, removes) one
// annotation with a merge patch rather than an Update of the whole object.
//
// This is not a style preference. The working-copy ledger is written to the
// same Project's status, so `p` in hand goes stale the moment a
// dirty path or a pending commit is recorded — an Update carrying the
// resourceVersion this pass started with would lose that race every time. A
// merge patch names only the key it changes and takes no version with it, and
// the client writes the fresh object back into p.
func patchProjectAnnotation(ctx context.Context, c client.Client, p *appsv1alpha1.Project, key, value string) error {
	var annotation any = value
	if value == "" {
		annotation = nil
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{key: annotation}},
	})
	if err != nil {
		return err
	}
	if err := c.Patch(ctx, p, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return err
	}
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	if value == "" {
		delete(p.Annotations, key)
	} else {
		p.Annotations[key] = value
	}
	return nil
}

// clearPendingCommit forgets a pending commit: the pointer and the record are
// one member of the Project's status.
func (r *Reconciler) clearPendingCommit(ctx context.Context, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) (bool, error) {
	return r.Files.ClearPendingCommit(ctx, scope, pending.RequestID, pending.Name)
}

type pendingCommitBindingError struct {
	reason  string
	message string
}

func (e *pendingCommitBindingError) Error() string {
	return e.message
}

func permanentCommitReplayFailure(err error) (reason, message string, permanent bool) {
	var bindingErr *pendingCommitBindingError
	if errors.As(err, &bindingErr) {
		return bindingErr.reason, bindingErr.message, true
	}
	return codecommit.ClassifyPermanentCommitReplayFailure(err)
}

func pendingCommitRetryToken(p *appsv1alpha1.Project, pending appsworkspace.PendingCommit) string {
	if p == nil || pending.RequestID == "" {
		return ""
	}
	value := strings.TrimSpace(p.Annotations[retryPendingCommitAnnotation])
	requestID, token, ok := strings.Cut(value, ":")
	if !ok || strings.TrimSpace(requestID) != pending.RequestID {
		return ""
	}
	token = strings.TrimSpace(token)
	if len(token) == 0 || len(token) > 160 {
		return ""
	}
	return token
}

// blockPendingCommitReplay keeps a permanent refusal attached to the same
// keyed request. Named requests are fenced by their exact RepositoryCommit so
// a late refusal cannot block another request's watch slot.
func (r *Reconciler) blockPendingCommitReplay(ctx context.Context, scope appsworkspace.Scope, pending appsworkspace.PendingCommit, replayErr error) (bool, error) {
	if pending.RequestID == "" {
		return false, nil
	}
	reason, message, permanent := permanentCommitReplayFailure(replayErr)
	if !permanent {
		return false, nil
	}
	var blocked bool
	var err error
	if pending.Name == "" {
		blocked, err = r.Files.BlockPendingCommit(ctx, scope, pending.RequestID, reason, message)
	} else {
		blocked, err = r.Files.BlockNamedPendingCommit(ctx, scope, pending.RequestID, pending.Name, reason, message)
	}
	if err != nil {
		return true, fmt.Errorf("record permanent pending commit failure: %w", err)
	}
	if blocked {
		klog.FromContext(ctx).Info("Pending working-copy commit is blocked", "project", scope.ProjectName, "request", pending.RequestID, "commit", pending.Name, "reason", reason, "message", message)
	}
	// A false result can mean a concurrent settlement or name bind won; let the
	// watch drive progress rather than hot-retrying against a stale snapshot.
	return true, nil
}

func (r *Reconciler) failedPendingCommitCooldown(ctx context.Context, c client.Client, p *appsv1alpha1.Project, repo *unstructured.Unstructured, scope appsworkspace.Scope, expected appsworkspace.PendingCommit) (commitOutcome, error) {
	pending, ok, err := r.Files.PendingCommit(ctx, scope)
	if err != nil {
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("read failed RepositoryCommit cooldown: %w", err)
	}
	if !ok || pending.RequestID != expected.RequestID || pending.Name != expected.Name {
		return commitOutcome{dirty: true}, nil
	}
	if pending.BlockedReason != repositoryCommitFailedReason || pending.Name == "" {
		return commitOutcome{dirty: true}, nil
	}
	if expected.BlockedReason == repositoryCommitFailedReason && expected.BlockedAt != nil &&
		(pending.BlockedAt == nil || !pending.BlockedAt.Equal(*expected.BlockedAt)) {
		return commitOutcome{dirty: true}, nil
	}
	if pending.BlockedAt == nil {
		if _, err := r.Files.BlockNamedPendingCommit(ctx, scope, pending.RequestID, pending.Name, repositoryCommitFailedReason, repositoryCommitFailedMessage); err != nil {
			return commitOutcome{dirty: true, retry: true}, fmt.Errorf("repair failed RepositoryCommit cooldown: %w", err)
		}
		pending, ok, err = r.Files.PendingCommit(ctx, scope)
		if err != nil {
			return commitOutcome{dirty: true, retry: true}, fmt.Errorf("read repaired RepositoryCommit cooldown: %w", err)
		}
		if !ok || pending.RequestID != expected.RequestID || pending.Name != expected.Name ||
			pending.BlockedReason != repositoryCommitFailedReason || pending.BlockedAt == nil {
			return commitOutcome{dirty: true}, nil
		}
	}
	if c != nil {
		obj, readErr := readRepositoryCommit(ctx, c, pending.Name)
		switch {
		case apierrors.IsNotFound(readErr):
			// The failed object can be deleted before its bundle is cleaned up.
			// Its durable BlockedAt still controls release below.
		case readErr != nil:
			return commitOutcome{dirty: true, retry: true}, fmt.Errorf("read failed RepositoryCommit during cooldown: %w", readErr)
		default:
			phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
			sha, _, _ := unstructured.NestedString(obj.Object, "status", "commitSHA")
			if phase == commitPhaseFailed {
				break
			}
			if phase == commitPhaseSucceeded && strings.TrimSpace(sha) != "" {
				resolved, err := r.resolvePendingCommit(ctx, c, p, repo, scope, pending)
				if err != nil {
					return commitOutcome{dirty: true, retry: true}, err
				}
				if resolved {
					return commitOutcome{dirty: true, retry: true}, nil
				}
				return commitOutcome{dirty: true}, nil
			}
			cleared, err := r.Files.ClearNamedPendingCommitBlock(ctx, scope, pending.RequestID, pending.Name, repositoryCommitFailedReason, pending.BlockedAt)
			if err != nil {
				return commitOutcome{dirty: true, retry: true}, fmt.Errorf("clear failed cooldown for reappeared RepositoryCommit: %w", err)
			}
			if cleared {
				// The named object is present but nonterminal. Return to its normal
				// watch-driven state; never release or replay it as a fresh request.
				return commitOutcome{dirty: true}, nil
			}
			return commitOutcome{dirty: true}, nil
		}
	}
	token := pendingCommitRetryToken(p, pending)
	if token != "" && token != pending.RetryToken {
		return r.releaseFailedPendingCommit(ctx, scope, pending)
	}
	remaining := time.Until(pending.BlockedAt.Add(repositoryCommitFailedRetryDelay))
	if remaining > 0 {
		return commitOutcome{dirty: true, retryAfter: remaining}, nil
	}
	return r.releaseFailedPendingCommit(ctx, scope, pending)
}

func (r *Reconciler) releaseFailedPendingCommit(ctx context.Context, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) (commitOutcome, error) {
	released, err := r.Files.FailBlockedPendingCommit(ctx, scope, pending.RequestID, pending.Name, repositoryCommitFailedReason, pending.BlockedAt)
	if err != nil {
		return commitOutcome{dirty: true, retry: true}, fmt.Errorf("release failed pending RepositoryCommit: %w", err)
	}
	if !released {
		return commitOutcome{dirty: true}, nil
	}
	// Release now but leave staging for the next pass. This keeps a watch event
	// from turning the failed-status reconcile into an immediate second commit.
	return commitOutcome{dirty: true, retry: true}, nil
}

// blockPendingRepositoryBindingChange runs before ensureRepository so a
// permanent change to the Project's repository reference cannot fail outside
// the commit loop and leave the immutable request silently retrying forever.
func (r *Reconciler) blockPendingRepositoryBindingChange(ctx context.Context, scope appsworkspace.Scope, p *appsv1alpha1.Project) error {
	if r.Files == nil || p == nil {
		return nil
	}
	pending, hasPending, err := r.Files.PendingCommit(ctx, scope)
	if err != nil {
		return fmt.Errorf("read pending commit: %w", err)
	}
	if !hasPending || pending.RequestID == "" || pending.BlockedReason == repositoryCommitFailedReason {
		return nil
	}
	currentRef := ""
	if p.Spec.Repository != nil {
		currentRef = strings.TrimSpace(p.Spec.Repository.RepositoryRef)
	}
	if currentRef == pending.RepositoryRef {
		return nil
	}
	message := "The Project repository binding changed after this commit was saved. Restore the original binding or review the saved request before retrying."
	if pending.Name == "" {
		_, err = r.Files.BlockPendingCommit(ctx, scope, pending.RequestID, "RepositoryBindingChanged", message)
	} else {
		_, err = r.Files.BlockNamedPendingCommit(ctx, scope, pending.RequestID, pending.Name, "RepositoryBindingChanged", message)
	}
	if err != nil {
		return fmt.Errorf("block pending commit for repository binding change: %w", err)
	}
	return nil
}

func validatePendingCommitBinding(p *appsv1alpha1.Project, repo *unstructured.Unstructured, pending appsworkspace.PendingCommit) error {
	if pending.RequestID == "" {
		return nil // pre-request-ID ledger entries are followed up by their recorded name
	}
	if p == nil || p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) != pending.RepositoryRef {
		return &pendingCommitBindingError{
			reason:  "RepositoryBindingChanged",
			message: "The Project repository binding changed after this commit was saved. Restore the original binding or review the saved request before retrying.",
		}
	}
	if repo == nil || strings.TrimSpace(string(repo.GetUID())) == "" || string(repo.GetUID()) != pending.RepositoryUID {
		return &pendingCommitBindingError{
			reason:  "RepositoryUIDMismatch",
			message: "The Repository identity changed after this commit was saved. Restore the original Repository or review the saved request before retrying.",
		}
	}
	return nil
}

// requestPendingCommit replays exactly the durable request stored on the
// Project. Its staged content and request ID stay constant even if the local
// workspace has changed since reservation.
func (r *Reconciler) ensurePendingCommit(ctx context.Context, p *appsv1alpha1.Project, repo *unstructured.Unstructured, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) error {
	if pending.Name != "" {
		return nil
	}
	return r.requestPendingCommit(ctx, p, repo, scope, pending)
}

func (r *Reconciler) requestPendingCommit(ctx context.Context, p *appsv1alpha1.Project, repo *unstructured.Unstructured, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) error {
	if err := validatePendingCommitBinding(p, repo, pending); err != nil {
		return err
	}
	created, err := r.code().Commit(ctx, codecommit.Request{
		Cluster:       scope.Cluster,
		RepositoryRef: pending.RepositoryRef,
		RepositoryUID: pending.RepositoryUID,
		RequestID:     pending.RequestID,
		BundleRef:     pending.BundleRef,
		BundleDigest:  pending.BundleDigest,
		Message:       pending.Message,
		Branch:        pending.Branch,
	})
	if err != nil {
		return err
	}
	return r.Files.BindPendingCommitName(ctx, scope, pending.RequestID, created.Name)
}

// resolvePendingCommit reads a pending RepositoryCommit and reports whether
// it is resolved: Succeeded (settled and announced) or Failed/gone (cleared,
// so a fresh commit may be sent). A still-running commit stays recorded and
// is re-read when its watch event arrives.
//
// c is the manager's client over the add-on's export virtual workspace: the
// commit arrives on the same client the Project does.
//
// A workspace that has not accepted the claim answers with a RESTMapper miss,
// not a 404, so it is NOT mistaken for "the commit is gone": the pending
// record survives, the failure is returned, and the controller retries.
func (r *Reconciler) resolvePendingCommit(ctx context.Context, c client.Client, p *appsv1alpha1.Project, repo *unstructured.Unstructured, scope appsworkspace.Scope, pending appsworkspace.PendingCommit) (bool, error) {
	if c == nil {
		return false, nil
	}
	obj, err := readRepositoryCommit(ctx, c, pending.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			if pending.RequestID != "" {
				if !pending.ExplicitDeletionsVerified {
					return r.clearPendingCommit(ctx, scope, pending)
				}
				if pending.BlockedReason != "" {
					return false, nil // a named block watches the CR but does not replay its bundle
				}
				if err := validatePendingCommitBinding(p, repo, pending); err != nil {
					return false, err
				}
				if err := r.requestPendingCommit(ctx, p, repo, scope, pending); err != nil {
					return false, fmt.Errorf("replay missing RepositoryCommit %s: %w", pending.Name, err)
				}
				return false, nil
			}
			klog.FromContext(ctx).Info("Pending RepositoryCommit without a request is gone; a fresh commit will be sent", "project", scope.ProjectName, "commit", pending.Name)
			return r.clearPendingCommit(ctx, scope, pending)
		}
		return false, fmt.Errorf("read pending RepositoryCommit %q: %w", pending.Name, err)
	}
	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	sha, _, _ := unstructured.NestedString(obj.Object, "status", "commitSHA")
	var bindingErr error
	if pending.RequestID != "" {
		bindingErr = validatePendingCommitBinding(p, repo, pending)
	}
	switch {
	case phase == commitPhaseSucceeded && strings.TrimSpace(sha) != "":
		if bindingErr != nil {
			cleared, err := r.clearPendingCommit(ctx, scope, pending)
			if err != nil || !cleared {
				return false, err
			}
			klog.FromContext(ctx).Info("Completed RepositoryCommit targets a previous repository binding; its paths stay uncommitted for the current one", "project", scope.ProjectName, "commit", pending.Name)
			return true, nil
		}
		if err := r.settleCommit(ctx, scope, pending); err != nil {
			if errors.Is(err, appsworkspace.ErrPendingCommitChanged) {
				return false, nil // a newer request owns the ledger now
			}
			return false, err
		}
		cleared, err := r.clearPendingCommit(ctx, scope, pending)
		if err != nil {
			return false, err
		}
		if !cleared {
			return false, nil // a newer request owns the ledger now
		}
		klog.FromContext(ctx).Info("Pending RepositoryCommit landed", "project", scope.ProjectName, "commit", pending.Name, "sha", shortSHA(sha))
		return true, nil
	case phase == commitPhaseFailed:
		klog.FromContext(ctx).Info("Pending RepositoryCommit failed; keeping it through the retry cooldown", "project", scope.ProjectName, "commit", pending.Name)
		if _, err := r.Files.BlockNamedPendingCommit(ctx, scope, pending.RequestID, pending.Name, repositoryCommitFailedReason, repositoryCommitFailedMessage); err != nil {
			return false, fmt.Errorf("record failed RepositoryCommit cooldown: %w", err)
		}
		return false, errPendingRepositoryCommitFailed
	default:
		if bindingErr != nil {
			return false, bindingErr
		}
		// Still running: the record is already on the project, so there is
		// nothing to mirror. Wait for the watch.
		return false, nil
	}
}

// RepositoryCommit phases the reconciler acts on.
const (
	commitPhaseSucceeded = "Succeeded"
	commitPhaseFailed    = "Failed"
)

const (
	// repositoryCommitMessageMaxLength is RepositoryCommit spec.message's
	// hard API limit (512 characters).
	repositoryCommitMessageMaxLength = 512
	// commitMessageMaxLength keeps generated messages under
	// repositoryCommitMessageMaxLength with headroom.
	commitMessageMaxLength = 480
	// commitSubjectMaxLength bounds the subject so the body always has room
	// for at least the "… and N more" line.
	commitSubjectMaxLength = 200
	commitMessageMaxListed = 20
)

// commitMessage builds a human-readable message describing what actually
// changed, so the git history reads like real work instead of an opaque
// "sync workspace (N files)". Subject names the file for a single change or
// summarizes the count + top-level areas for many; the body lists the paths
// until the message would exceed commitMessageMaxLength characters.
func commitMessage(writePaths, deletePaths []string) string {
	total := len(writePaths) + len(deletePaths)
	var subject string
	switch {
	case total == 1 && len(writePaths) == 1:
		subject = "Update " + writePaths[0]
	case total == 1 && len(deletePaths) == 1:
		subject = "Delete " + deletePaths[0]
	default:
		var parts []string
		if len(writePaths) > 0 {
			parts = append(parts, fmt.Sprintf("update %d %s", len(writePaths), pluralFiles(len(writePaths))))
		}
		if len(deletePaths) > 0 {
			parts = append(parts, fmt.Sprintf("delete %d %s", len(deletePaths), pluralFiles(len(deletePaths))))
		}
		subject = capitalizeFirst(strings.Join(parts, ", "))
		if areas := topLevelAreas(writePaths, deletePaths); areas != "" {
			subject += " in " + areas
		}
	}

	subject = truncateRunes(subject, commitSubjectMaxLength)

	lines := make([]string, 0, len(writePaths)+len(deletePaths))
	for _, p := range writePaths {
		lines = append(lines, "\n- "+p)
	}
	for _, p := range deletePaths {
		lines = append(lines, "\n- delete "+p)
	}
	more := func(n int) string {
		if n <= 0 {
			return ""
		}
		return fmt.Sprintf("\n- … and %d more", n)
	}
	message := subject + "\n"
	length := utf8.RuneCountInString(message)
	listed := 0
	for _, line := range lines {
		if listed >= commitMessageMaxListed {
			break
		}
		// Keep room for the trailer that would follow this line.
		next := length + utf8.RuneCountInString(line) + utf8.RuneCountInString(more(total-listed-1))
		if next > commitMessageMaxLength {
			break
		}
		message += line
		length += utf8.RuneCountInString(line)
		listed++
	}
	return message + more(total-listed)
}

// shouldSkipCICommits reports whether p opted into appending [skip ci] to its
// automatic workspace commits.
func shouldSkipCICommits(p *appsv1alpha1.Project) bool {
	return p != nil && strings.EqualFold(strings.TrimSpace(p.Annotations[skipCICommitsAnnotation]), "true")
}

// appendSkipCI places "[skip ci]" on the commit subject line while keeping
// the message within RepositoryCommit's 512-character spec.message limit.
func appendSkipCI(message string) string {
	if strings.Contains(strings.ToLower(message), skipCIToken) {
		return message
	}
	subject, body, hasBody := strings.Cut(message, "\n")
	suffix := " " + skipCIToken
	subject = truncateRunes(subject, commitSubjectMaxLength-utf8.RuneCountInString(suffix)) + suffix
	if !hasBody {
		return subject
	}
	out := subject + "\n" + body
	if utf8.RuneCountInString(out) <= repositoryCommitMessageMaxLength {
		return out
	}
	room := repositoryCommitMessageMaxLength - utf8.RuneCountInString(subject) - 1
	if room <= 0 {
		return subject
	}
	return subject + "\n" + truncateRunes(body, room)
}

// truncateRunes shortens s to at most n characters, marking the cut.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-1]) + "…"
}

func pluralFiles(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// topLevelAreas lists the distinct top-level directories touched (e.g.
// "web, api"), so a multi-file commit says where the work happened. Returns
// "" when there are none, too many to be useful, or only root-level files.
func topLevelAreas(writePaths, deletePaths []string) string {
	seen := map[string]bool{}
	var areas []string
	for _, p := range append(append([]string{}, writePaths...), deletePaths...) {
		if i := strings.Index(p, "/"); i > 0 {
			dir := p[:i]
			if !seen[dir] {
				seen[dir] = true
				areas = append(areas, dir)
			}
		}
	}
	if len(areas) == 0 || len(areas) > 3 {
		return ""
	}
	return strings.Join(areas, ", ")
}
