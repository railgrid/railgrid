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

// Package projectledger is the control-plane implementation of the project
// working-copy ledger (workspace.Ledger): the dirty-path set, the source
// revision, the commit in flight and the settlement receipt, held in
// `Project.status.workspace` instead of in files beside the tree, so it
// survives the replica that wrote it.
//
// Writes are merge patches on the status subresource carrying the
// resourceVersion they read, so they are compare-and-swap: two replicas
// editing one project retry against each other's result instead of one
// silently overwriting the other. The retry is the ledger's own, not the
// caller's — workspace.Ledger.Update promises callers an atomic
// read-modify-write and this is where that promise is kept.
//
// The same ledger serves both writers, the verbs and the Project reconciler,
// each over its own controller-runtime client (FromControllerClient), both
// acting as the add-on through its export's virtual workspace.
package projectledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// MaxUncommittedPaths mirrors the CRD's MaxItems on
// status.workspace.uncommittedPaths. It is not an arbitrary number: a project
// tree is capped at 500 files, so the largest single transition is a
// whole-tree replacement — up to 500 writes plus up to 500 deletions — and
// this leaves headroom above that. Exceeding it is a bug in a bound
// somewhere, so it is reported rather than silently truncated: a path dropped
// here would be a file that never reaches git.
const MaxUncommittedPaths = 1024

const (
	// MaxPendingCommitPaths mirrors ProjectPendingCommit.Paths' MaxItems and
	// bounds the immutable snapshot carried through a commit retry.
	MaxPendingCommitPaths = 1024
	// MaxPendingCommitAttributions mirrors the CRD's MaxItems. The aggregate
	// serialized-size limit below also accounts for every group's path list.
	MaxPendingCommitAttributions = 1024
	// MaxWorkspaceStatusBytes bounds the complete workspace status merge patch,
	// including duplicated paths in attributions and the request envelope. It
	// leaves substantial room under the API server's object-size ceiling for
	// the rest of Project status and metadata.
	MaxWorkspaceStatusBytes = 512 << 10
)

// updateAttempts bounds the compare-and-swap retry. Contention is between a
// handler and the reconciler on one project, so a handful of rounds is
// generous; past that the caller gets the conflict and retries at its own
// cadence rather than spinning here.
const updateAttempts = 6

// ErrProjectGone means the Project the scope names is no longer there, or has
// been recreated under a new UID. Callers treat it the way they treat a
// deleted project: there is nothing left to record.
var ErrProjectGone = errors.New("project is gone; its working-copy ledger went with it")

// Projects is the slice of a control-plane client the ledger needs; a
// controller-runtime client satisfies it through the adapter below.
type Projects interface {
	// Get reads one Project by name.
	Get(ctx context.Context, name string) (*appsv1alpha1.Project, error)
	// PatchStatus applies a JSON merge patch to the Project's status
	// subresource. The patch carries metadata.resourceVersion, so the API
	// server answers a stale write with Conflict.
	PatchStatus(ctx context.Context, name string, patch []byte) error
}

// Ledger implements workspace.Ledger over a Project's status subresource.
type Ledger struct {
	projects Projects
	// now is the clock the timestamps come from; tests replace it.
	now func() time.Time
}

// New returns a ledger backed by projects.
func New(projects Projects) *Ledger {
	if projects == nil {
		return nil
	}
	return &Ledger{projects: projects, now: time.Now}
}

var _ workspace.Ledger = (*Ledger)(nil)

// Read implements workspace.Ledger.
func (l *Ledger) Read(ctx context.Context, scope workspace.Scope) (workspace.LedgerRecord, error) {
	if l == nil || l.projects == nil {
		return workspace.LedgerRecord{}, workspace.ErrNoLedger
	}
	project, err := l.project(ctx, scope)
	if err != nil {
		return workspace.LedgerRecord{}, err
	}
	record := recordFromProject(project)
	l.overlaySourceWorkspaceRevision(ctx, scope, &record)
	return record, nil
}

// Update implements workspace.Ledger: read, apply, compare-and-swap, retry.
func (l *Ledger) Update(ctx context.Context, scope workspace.Scope, mutate func(*workspace.LedgerRecord) (bool, error)) (workspace.LedgerRecord, error) {
	if l == nil || l.projects == nil {
		return workspace.LedgerRecord{}, workspace.ErrNoLedger
	}
	var lastConflict error
	for attempt := 0; attempt < updateAttempts; attempt++ {
		project, err := l.project(ctx, scope)
		if err != nil {
			return workspace.LedgerRecord{}, err
		}
		current := recordFromProject(project)
		l.overlaySourceWorkspaceRevision(ctx, scope, &current)
		next := current.DeepCopy()
		changed, err := mutate(&next)
		if err != nil {
			return workspace.LedgerRecord{}, err
		}
		if !changed {
			return current, nil
		}
		workspace.NormalizeLedgerRecord(&next)
		if len(next.UncommittedPaths) > MaxUncommittedPaths {
			return workspace.LedgerRecord{}, fmt.Errorf(
				"%w: project %s has %d uncommitted paths, more than the %d the ledger can record",
				workspace.ErrLedgerCapacity,
				scope.ProjectName, len(next.UncommittedPaths), MaxUncommittedPaths)
		}
		if len(next.SourcePathAttributions) > MaxUncommittedPaths {
			return workspace.LedgerRecord{}, fmt.Errorf(
				"%w: project %s has %d source path attributions, more than the %d the ledger can record",
				workspace.ErrLedgerCapacity,
				scope.ProjectName, len(next.SourcePathAttributions), MaxUncommittedPaths)
		}
		if len(next.SourceDeletions) > MaxUncommittedPaths {
			return workspace.LedgerRecord{}, fmt.Errorf("%w: project %s has more than %d source deletions", workspace.ErrLedgerCapacity, scope.ProjectName, MaxUncommittedPaths)
		}
		status := statusFrom(next, project.Status.Workspace, l.clock())
		if err := validateWorkspaceStatusCounts(status); err != nil {
			return workspace.LedgerRecord{}, err
		}
		patch, err := statusPatch(project.ResourceVersion, status)
		if err != nil {
			return workspace.LedgerRecord{}, err
		}
		if len(patch) > MaxWorkspaceStatusBytes {
			return workspace.LedgerRecord{}, fmt.Errorf(
				"%w: project %s workspace status patch is %d bytes, above the %d-byte limit",
				workspace.ErrLedgerCapacity, scope.ProjectName, len(patch), MaxWorkspaceStatusBytes)
		}
		err = l.projects.PatchStatus(ctx, scope.ProjectName, patch)
		if err == nil {
			if merr := l.mirrorSourceWorkspace(ctx, scope, current, next); merr != nil {
				// Project.status.workspace is already committed. Returning an
				// error here would skip tagLocalTree and permanently wedge
				// tree-revision.json with stale 409 conflicts.
				klog.FromContext(ctx).Error(merr, "mirror SourceWorkspace status after ledger commit (non-fatal)",
					"project", scope.ProjectName, "sourceWorkspace", scope.SourceWorkspaceName)
			}
			return next, nil
		}
		if apierrors.IsNotFound(err) {
			return workspace.LedgerRecord{}, fmt.Errorf("%w: %s", ErrProjectGone, scope.ProjectName)
		}
		if !apierrors.IsConflict(err) {
			return workspace.LedgerRecord{}, fmt.Errorf("record project %s working-copy ledger: %w", scope.ProjectName, err)
		}
		lastConflict = err
	}
	return workspace.LedgerRecord{}, fmt.Errorf(
		"record project %s working-copy ledger: gave up after %d conflicting attempts: %w",
		scope.ProjectName, updateAttempts, lastConflict)
}

func validateWorkspaceStatusCounts(status *appsv1alpha1.ProjectWorkspaceStatus) error {
	if status == nil {
		return nil
	}
	if pending := status.PendingCommit; pending != nil {
		if len(pending.BlockedReason) > 64 || len(pending.BlockedMessage) > 512 || len(pending.RetryToken) > 160 {
			return fmt.Errorf("%w: pending commit block metadata exceeds its schema limit",
				workspace.ErrLedgerCapacity)
		}
		if len(pending.Paths) > MaxPendingCommitPaths {
			return fmt.Errorf("%w: pending commit has %d paths, above the %d-path limit",
				workspace.ErrLedgerCapacity, len(pending.Paths), MaxPendingCommitPaths)
		}
		if len(pending.Attributions) > MaxPendingCommitAttributions {
			return fmt.Errorf("%w: pending commit has %d attribution groups, above the %d-group limit",
				workspace.ErrLedgerCapacity, len(pending.Attributions), MaxPendingCommitAttributions)
		}
		attributedPaths := 0
		for _, attribution := range pending.Attributions {
			if len(attribution.Paths) > MaxPendingCommitPaths {
				return fmt.Errorf("%w: pending commit attribution has %d paths, above the %d-path limit",
					workspace.ErrLedgerCapacity, len(attribution.Paths), MaxPendingCommitPaths)
			}
			attributedPaths += len(attribution.Paths)
		}
		if attributedPaths > MaxPendingCommitPaths {
			return fmt.Errorf("%w: pending commit has %d attributed paths, above the %d-path limit",
				workspace.ErrLedgerCapacity, attributedPaths, MaxPendingCommitPaths)
		}
	}
	if settlement := status.Settlement; settlement != nil && len(settlement.Paths) > MaxUncommittedPaths {
		return fmt.Errorf("%w: commit settlement has %d paths, above the %d-path limit",
			workspace.ErrLedgerCapacity, len(settlement.Paths), MaxUncommittedPaths)
	}
	return nil
}

func (l *Ledger) clock() time.Time {
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}

// project reads the Project the scope names and refuses one that has been
// recreated: a new UID is a new working copy, and inheriting the deleted
// project's dirty set would commit files that are not its own.
func (l *Ledger) project(ctx context.Context, scope workspace.Scope) (*appsv1alpha1.Project, error) {
	name := strings.TrimSpace(scope.ProjectName)
	if name == "" {
		return nil, errors.New("working-copy ledger: scope carries no project name")
	}
	project, err := l.projects.Get(ctx, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrProjectGone, name)
		}
		return nil, fmt.Errorf("read project %s working-copy ledger: %w", name, err)
	}
	if uid := strings.TrimSpace(scope.ProjectUID); uid != "" && string(project.UID) != uid {
		return nil, fmt.Errorf("%w: %s was recreated (%s, not %s)", ErrProjectGone, name, project.UID, uid)
	}
	return project, nil
}

// recordFrom converts the CR's ledger into the workspace package's.
func recordFromProject(project *appsv1alpha1.Project) workspace.LedgerRecord {
	record := recordFrom(project.Status.Workspace)
	record.SourceConsumersKnown = true
	record.HasRepository = project.Spec.Repository != nil && strings.TrimSpace(project.Spec.Repository.RepositoryRef) != ""
	// A blank project has a development environment placeholder. Sync has
	// a target only after a development template is selected.
	record.HasDevelopmentSandbox = project.Spec.Template != nil && strings.TrimSpace(project.Spec.Template.Name) != ""
	return record
}

func recordFrom(status *appsv1alpha1.ProjectWorkspaceStatus) workspace.LedgerRecord {
	if status == nil {
		return workspace.LedgerRecord{}
	}
	record := workspace.LedgerRecord{SourceMutationID: status.SourceMutationID}
	if source := status.LastSourceChange; source != nil {
		record.LastSourceChange = &workspace.SourceChange{ThreadID: source.ThreadID, RunID: source.RunID, SourceRevision: uint64(source.SourceRevision)}
	}
	if source := status.LastPreviewCheckpoint; source != nil {
		record.LastPreviewCheckpoint = &workspace.SourceChange{ThreadID: source.ThreadID, RunID: source.RunID, SourceRevision: uint64(source.SourceRevision)}
	}
	if status.SourceRevision > 0 {
		record.SourceRevision = uint64(status.SourceRevision)
	}
	if len(status.UncommittedPaths) > 0 {
		record.UncommittedPaths = append([]string(nil), status.UncommittedPaths...)
	}
	for _, deletion := range status.SourceDeletions {
		if deletion.SourceRevision > 0 {
			record.SourceDeletions = append(record.SourceDeletions, workspace.SourceDeletion{Path: deletion.Path, Revision: uint64(deletion.SourceRevision)})
		}
	}
	if len(status.SourcePathAttributions) > 0 {
		record.SourcePathAttributions = make([]workspace.SourcePathAttribution, 0, len(status.SourcePathAttributions))
		for _, attribution := range status.SourcePathAttributions {
			record.SourcePathAttributions = append(record.SourcePathAttributions, workspace.SourcePathAttribution{
				Path:           attribution.Path,
				ThreadID:       attribution.ThreadID,
				RunID:          attribution.RunID,
				SourceRevision: uint64(attribution.SourceRevision),
			})
		}
	}
	if pending := status.PendingCommit; pending != nil {
		record.PendingCommit = &workspace.PendingCommit{
			Name:                      pending.Name,
			RepositoryRef:             pending.RepositoryRef,
			RequestID:                 pending.RequestID,
			RepositoryUID:             pending.RepositoryUID,
			BundleRef:                 pending.BundleRef,
			BundleDigest:              pending.BundleDigest,
			ExplicitDeletionsVerified: pending.ExplicitDeletionsVerified,
			Message:                   pending.Message,
			Branch:                    pending.Branch,
			WorkspaceDigest:           pending.WorkspaceDigest,
			Paths:                     append([]string(nil), pending.Paths...),
			SourceRevision:            uint64(pending.SourceRevision),
			BlockedReason:             pending.BlockedReason,
			BlockedMessage:            pending.BlockedMessage,
			RetryToken:                pending.RetryToken,
		}
		if pending.BlockedAt != nil {
			blockedAt := pending.BlockedAt.Time
			record.PendingCommit.BlockedAt = &blockedAt
		}
		for _, attribution := range pending.Attributions {
			record.PendingCommit.Attributions = append(record.PendingCommit.Attributions, workspace.SourceAttribution{
				ThreadID: attribution.ThreadID,
				RunID:    attribution.RunID,
				Paths:    append([]string(nil), attribution.Paths...),
			})
		}
	}
	if settlement := status.Settlement; settlement != nil {
		record.Settlement = &workspace.CommitSettlement{
			WorkspaceDigest: settlement.WorkspaceDigest,
			Paths:           append([]string(nil), settlement.Paths...),
		}
	}
	return record
}

// statusFrom converts a record back, carrying forward the timestamps of
// sub-records that did not change so a re-recorded pending commit keeps the
// moment it was actually requested.
func statusFrom(record workspace.LedgerRecord, previous *appsv1alpha1.ProjectWorkspaceStatus, now time.Time) *appsv1alpha1.ProjectWorkspaceStatus {
	status := &appsv1alpha1.ProjectWorkspaceStatus{
		SourceMutationID:       record.SourceMutationID,
		SourceRevision:         int64(record.SourceRevision), //nolint:gosec // bounded by the revision counter, not by input
		UncommittedPaths:       record.UncommittedPaths,
		SourcePathAttributions: make([]appsv1alpha1.ProjectSourcePathAttribution, 0, len(record.SourcePathAttributions)),
	}
	for _, deletion := range record.SourceDeletions {
		status.SourceDeletions = append(status.SourceDeletions, appsv1alpha1.ProjectSourceDeletion{
			Path: deletion.Path, SourceRevision: int64(deletion.Revision), //nolint:gosec // bounded by the revision counter
		})
	}
	for _, attribution := range record.SourcePathAttributions {
		status.SourcePathAttributions = append(status.SourcePathAttributions, appsv1alpha1.ProjectSourcePathAttribution{
			Path:           attribution.Path,
			ThreadID:       attribution.ThreadID,
			RunID:          attribution.RunID,
			SourceRevision: int64(attribution.SourceRevision), //nolint:gosec // bounded by the revision counter, not by input
		})
	}
	if source := record.LastSourceChange; source != nil {
		status.LastSourceChange = &appsv1alpha1.ProjectSourceChange{ThreadID: source.ThreadID, RunID: source.RunID, SourceRevision: int64(source.SourceRevision)}
	}
	if source := record.LastPreviewCheckpoint; source != nil {
		status.LastPreviewCheckpoint = &appsv1alpha1.ProjectSourceChange{ThreadID: source.ThreadID, RunID: source.RunID, SourceRevision: int64(source.SourceRevision)}
	}
	if pending := record.PendingCommit; pending != nil {
		requestedAt := &metav1.Time{Time: now}
		if previous != nil && previous.PendingCommit != nil &&
			((pending.RequestID != "" && previous.PendingCommit.RequestID == pending.RequestID) ||
				(pending.RequestID == "" && previous.PendingCommit.RequestID == "" && previous.PendingCommit.Name == pending.Name)) && previous.PendingCommit.RequestedAt != nil {
			requestedAt = previous.PendingCommit.RequestedAt
		}
		status.PendingCommit = &appsv1alpha1.ProjectPendingCommit{
			Name:                      pending.Name,
			RepositoryRef:             pending.RepositoryRef,
			RequestID:                 pending.RequestID,
			RepositoryUID:             pending.RepositoryUID,
			BundleRef:                 pending.BundleRef,
			BundleDigest:              pending.BundleDigest,
			ExplicitDeletionsVerified: pending.ExplicitDeletionsVerified,
			Message:                   pending.Message,
			Branch:                    pending.Branch,
			WorkspaceDigest:           pending.WorkspaceDigest,
			Paths:                     pending.Paths,
			SourceRevision:            int64(pending.SourceRevision), //nolint:gosec // bounded by the revision counter, not by input
			RequestedAt:               requestedAt,
			BlockedReason:             pending.BlockedReason,
			BlockedMessage:            pending.BlockedMessage,
			RetryToken:                pending.RetryToken,
		}
		if pending.BlockedAt != nil {
			status.PendingCommit.BlockedAt = &metav1.Time{Time: *pending.BlockedAt}
		}
		for _, attribution := range pending.Attributions {
			status.PendingCommit.Attributions = append(status.PendingCommit.Attributions, appsv1alpha1.ProjectCommitAttribution{
				ThreadID: attribution.ThreadID,
				RunID:    attribution.RunID,
				Paths:    append([]string(nil), attribution.Paths...),
			})
		}
	}
	if settlement := record.Settlement; settlement != nil {
		recordedAt := &metav1.Time{Time: now}
		if previous != nil && previous.Settlement != nil &&
			previous.Settlement.WorkspaceDigest == settlement.WorkspaceDigest && previous.Settlement.RecordedAt != nil {
			recordedAt = previous.Settlement.RecordedAt
		}
		status.Settlement = &appsv1alpha1.ProjectCommitSettlement{
			WorkspaceDigest: settlement.WorkspaceDigest,
			Paths:           settlement.Paths,
			RecordedAt:      recordedAt,
		}
	}
	if status.SourceRevision == 0 && status.SourceMutationID == "" && len(status.UncommittedPaths) == 0 && len(status.SourcePathAttributions) == 0 && len(status.SourceDeletions) == 0 &&
		status.LastSourceChange == nil && status.LastPreviewCheckpoint == nil && status.PendingCommit == nil && status.Settlement == nil {
		return nil
	}
	return status
}

// statusPatch builds the merge patch. Empty members are explicit nulls rather
// than omissions: a merge patch that leaves a key out keeps what is there, so
// "no pending commit any more" has to be said out loud.
func statusPatch(resourceVersion string, status *appsv1alpha1.ProjectWorkspaceStatus) ([]byte, error) {
	var body any
	if status == nil {
		body = nil
	} else {
		ledger := map[string]any{
			"sourceRevision":         status.SourceRevision,
			"sourceMutationID":       nullableString(status.SourceMutationID),
			"lastSourceChange":       sourceChangePatch(status.LastSourceChange),
			"lastPreviewCheckpoint":  sourceChangePatch(status.LastPreviewCheckpoint),
			"uncommittedPaths":       nullIfEmpty(status.UncommittedPaths),
			"sourcePathAttributions": nullIfEmpty(status.SourcePathAttributions),
			"sourceDeletions":        nullIfEmpty(status.SourceDeletions),
			"pendingCommit":          nil,
			"settlement":             nil,
		}
		if status.PendingCommit != nil {
			ledger["pendingCommit"] = map[string]any{
				"name":                      nullableString(status.PendingCommit.Name),
				"repositoryRef":             status.PendingCommit.RepositoryRef,
				"requestID":                 stringIfPresent(status.PendingCommit.RequestID),
				"repositoryUID":             nullableString(status.PendingCommit.RepositoryUID),
				"bundleRef":                 nullableString(status.PendingCommit.BundleRef),
				"bundleDigest":              nullableString(status.PendingCommit.BundleDigest),
				"explicitDeletionsVerified": status.PendingCommit.ExplicitDeletionsVerified,
				"message":                   nullableString(status.PendingCommit.Message),
				"branch":                    nullableString(status.PendingCommit.Branch),
				"workspaceDigest":           status.PendingCommit.WorkspaceDigest,
				"paths":                     nullIfEmpty(status.PendingCommit.Paths),
				"sourceRevision":            status.PendingCommit.SourceRevision,
				"attributions":              nullIfEmpty(status.PendingCommit.Attributions),
				"requestedAt":               status.PendingCommit.RequestedAt,
				"blockedReason":             nullableString(status.PendingCommit.BlockedReason),
				"blockedMessage":            nullableString(status.PendingCommit.BlockedMessage),
				"blockedAt":                 status.PendingCommit.BlockedAt,
				"retryToken":                nullableString(status.PendingCommit.RetryToken),
			}
		}
		if status.Settlement != nil {
			ledger["settlement"] = map[string]any{
				"workspaceDigest": status.Settlement.WorkspaceDigest,
				"paths":           nullIfEmpty(status.Settlement.Paths),
				"recordedAt":      status.Settlement.RecordedAt,
			}
		}
		body = ledger
	}
	return json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": resourceVersion},
		"status":   map[string]any{"workspace": body},
	})
}

func sourceChangePatch(source *appsv1alpha1.ProjectSourceChange) any {
	if source == nil {
		return nil
	}
	// This is a merge patch: an omitted producer field would keep the previous
	// assistant's ID when a manual source or preview mutation advances it.
	return map[string]any{
		"threadID":       nullableString(source.ThreadID),
		"runID":          nullableString(source.RunID),
		"sourceRevision": source.SourceRevision,
	}
}

func nullIfEmpty[T any](values []T) any {
	if len(values) == 0 {
		return nil
	}
	return values
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func stringIfPresent(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// controllerProjects is the adapter over a controller-runtime client — the
// verbs' and the Project reconciler's, through the add-on's export virtual
// workspace.
type controllerProjects struct {
	client ctrlclient.Client
}

// FromControllerClient builds a ledger over a controller-runtime client.
func FromControllerClient(c ctrlclient.Client) *Ledger {
	if c == nil {
		return nil
	}
	return New(&controllerProjects{client: c})
}

func (c *controllerProjects) Get(ctx context.Context, name string) (*appsv1alpha1.Project, error) {
	project := &appsv1alpha1.Project{}
	if err := c.client.Get(ctx, ctrlclient.ObjectKey{Name: name}, project); err != nil {
		return nil, err
	}
	return project, nil
}

// sourceWorkspaceMirror is optionally implemented by Projects adapters backed
// by a controller-runtime client so shared SourceWorkspace status stays in
// sync with per-Project mutations (triggering sibling dev-sandbox resyncs).
type sourceWorkspaceMirror interface {
	GetSourceWorkspace(ctx context.Context, name string) (*appsv1alpha1.SourceWorkspace, error)
	PatchSourceWorkspaceStatus(ctx context.Context, name string, patch []byte) error
}

const (
	// MaxSourceWorkspaceUncommittedPaths mirrors the CRD MaxItems on
	// SourceWorkspace.status.uncommittedPaths and lastChangedPaths.
	MaxSourceWorkspaceUncommittedPaths = 4096
	// MaxSourceWorkspaceSourceDeletions mirrors the CRD MaxItems on
	// SourceWorkspace.status.sourceDeletions.
	MaxSourceWorkspaceSourceDeletions = 1024
)

func (l *Ledger) overlaySourceWorkspaceRevision(ctx context.Context, scope workspace.Scope, record *workspace.LedgerRecord) {
	swName := strings.TrimSpace(scope.SourceWorkspaceName)
	if swName == "" || record == nil {
		return
	}
	mirror, ok := l.projects.(sourceWorkspaceMirror)
	if !ok {
		return
	}
	sw, err := mirror.GetSourceWorkspace(ctx, swName)
	if err != nil {
		return
	}
	if swUID := strings.TrimSpace(scope.SourceWorkspaceUID); swUID != "" && string(sw.UID) != swUID {
		return
	}
	// Never regress record.SourceRevision downward if mirroring lagged behind
	// Project.status.workspace (avoids permanently wedging writes with stale 409).
	if sw.Status.SourceRevision > 0 && uint64(sw.Status.SourceRevision) > record.SourceRevision {
		record.SourceRevision = uint64(sw.Status.SourceRevision)
	}
	if sw.Status.LastSourceChange != nil && sw.Status.LastSourceChange.SourceRevision > 0 {
		if record.LastSourceChange == nil || sw.Status.LastSourceChange.SourceRevision >= int64(record.LastSourceChange.SourceRevision) {
			record.LastSourceChange = &workspace.SourceChange{
				ThreadID:       sw.Status.LastSourceChange.ThreadID,
				RunID:          sw.Status.LastSourceChange.RunID,
				SourceRevision: uint64(sw.Status.LastSourceChange.SourceRevision),
			}
		}
	}
	if record.LastSourceChange != nil && record.LastSourceChange.SourceRevision < record.SourceRevision {
		record.LastSourceChange = &workspace.SourceChange{
			ThreadID:       record.LastSourceChange.ThreadID,
			RunID:          record.LastSourceChange.RunID,
			SourceRevision: record.SourceRevision,
		}
	}
	// Merge shared SourceDeletions from sibling Projects so ReadClosureDelta
	// observes untracked deletions on shared includePaths.
	if len(sw.Status.SourceDeletions) > 0 {
		type delKey struct {
			path string
			rev  uint64
		}
		seen := make(map[delKey]struct{}, len(record.SourceDeletions))
		for _, d := range record.SourceDeletions {
			seen[delKey{d.Path, d.Revision}] = struct{}{}
		}
		for _, d := range sw.Status.SourceDeletions {
			if d.Path == "" || d.SourceRevision <= 0 {
				continue
			}
			k := delKey{d.Path, uint64(d.SourceRevision)}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			record.SourceDeletions = append(record.SourceDeletions, workspace.SourceDeletion{
				Path:     d.Path,
				Revision: uint64(d.SourceRevision),
			})
		}
	}
}

func (l *Ledger) mirrorSourceWorkspace(ctx context.Context, scope workspace.Scope, current, next workspace.LedgerRecord) error {
	swName := strings.TrimSpace(scope.SourceWorkspaceName)
	if swName == "" {
		return nil
	}
	mirror, ok := l.projects.(sourceWorkspaceMirror)
	if !ok {
		return nil
	}
	revAdvanced := next.SourceRevision > current.SourceRevision
	// beginSourceMutation reserves a revision with a new non-empty SourceMutationID
	// before changing bytes on disk; defer mirroring uncommitted/changed/deleted
	// paths until completion so failed mutations never leak dirty paths.
	isReservation := revAdvanced && next.SourceMutationID != "" && next.SourceMutationID != current.SourceMutationID
	var changedPaths []string
	var newDeletions []workspace.SourceDeletion
	if !isReservation {
		changedPaths = mutationChangedPaths(current, next)
		newDeletions = mutationNewDeletions(current, next)
	}
	if len(changedPaths) == 0 && len(newDeletions) == 0 && !revAdvanced {
		return nil
	}
	swUID := strings.TrimSpace(scope.SourceWorkspaceUID)
	var lastConflict error
	for attempt := 0; attempt < updateAttempts; attempt++ {
		sw, err := mirror.GetSourceWorkspace(ctx, swName)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("read SourceWorkspace %s to mirror mutation: %w", swName, err)
		}
		if swUID != "" && string(sw.UID) != swUID {
			return nil
		}
		// Never bump sw.Status.SourceRevision past next.SourceRevision: bumping
		// by +1 on a concurrent sibling write causes completeSourceMutationMarking
		// to overlay a higher revision and fail ErrSourceRevisionConflict after
		// disk mutation, permanently wedging tree-revision.json.
		nextRev := sw.Status.SourceRevision
		if int64(next.SourceRevision) > nextRev {
			nextRev = int64(next.SourceRevision)
		}
		now := metav1.NewTime(l.clock())
		statusPatch := map[string]any{
			"sourceRevision": nextRev,
			"updatedAt":      &now,
		}
		if next.LastSourceChange != nil {
			changeRev := int64(next.LastSourceChange.SourceRevision)
			if changeRev < nextRev {
				changeRev = nextRev
			}
			statusPatch["lastSourceChange"] = map[string]any{
				"threadID":       nullableString(next.LastSourceChange.ThreadID),
				"runID":          nullableString(next.LastSourceChange.RunID),
				"sourceRevision": changeRev,
			}
		}
		if len(changedPaths) > 0 {
			if len(changedPaths) > MaxSourceWorkspaceUncommittedPaths {
				changedPaths = changedPaths[:MaxSourceWorkspaceUncommittedPaths]
			}
			uncommitted := mergeUniqueSorted(sw.Status.UncommittedPaths, changedPaths)
			if len(uncommitted) > MaxSourceWorkspaceUncommittedPaths {
				uncommitted = uncommitted[:MaxSourceWorkspaceUncommittedPaths]
			}
			statusPatch["lastChangedPaths"] = changedPaths
			statusPatch["uncommittedPaths"] = nullIfEmpty(uncommitted)
		}
		if len(newDeletions) > 0 {
			mergedDels := mergeSourceDeletions(sw.Status.SourceDeletions, newDeletions)
			statusPatch["sourceDeletions"] = nullIfEmpty(mergedDels)
		}
		patch, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"resourceVersion": sw.ResourceVersion},
			"status":   statusPatch,
		})
		if err != nil {
			return fmt.Errorf("encode SourceWorkspace %s status patch: %w", swName, err)
		}
		err = mirror.PatchSourceWorkspaceStatus(ctx, swName, patch)
		if err == nil || apierrors.IsNotFound(err) {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return fmt.Errorf("patch SourceWorkspace %s status for mutation: %w", swName, err)
		}
		lastConflict = err
	}
	return fmt.Errorf("mirror SourceWorkspace %s status: gave up after %d conflicting attempts: %w", swName, updateAttempts, lastConflict)
}

func mutationNewDeletions(current, next workspace.LedgerRecord) []workspace.SourceDeletion {
	type delKey struct {
		path string
		rev  uint64
	}
	prev := make(map[delKey]struct{}, len(current.SourceDeletions))
	for _, d := range current.SourceDeletions {
		prev[delKey{d.Path, d.Revision}] = struct{}{}
	}
	var out []workspace.SourceDeletion
	for _, d := range next.SourceDeletions {
		if strings.TrimSpace(d.Path) == "" || d.Revision == 0 {
			continue
		}
		if _, ok := prev[delKey{d.Path, d.Revision}]; !ok {
			out = append(out, d)
		}
	}
	return out
}

func mergeSourceDeletions(existing []appsv1alpha1.ProjectSourceDeletion, added []workspace.SourceDeletion) []appsv1alpha1.ProjectSourceDeletion {
	byPath := make(map[string]int64, len(existing)+len(added))
	for _, d := range existing {
		if p := strings.TrimSpace(d.Path); p != "" && d.SourceRevision > byPath[p] {
			byPath[p] = d.SourceRevision
		}
	}
	for _, d := range added {
		if p := strings.TrimSpace(d.Path); p != "" && int64(d.Revision) > byPath[p] {
			byPath[p] = int64(d.Revision)
		}
	}
	out := make([]appsv1alpha1.ProjectSourceDeletion, 0, len(byPath))
	for p, rev := range byPath {
		out = append(out, appsv1alpha1.ProjectSourceDeletion{Path: p, SourceRevision: rev})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceRevision != out[j].SourceRevision {
			return out[i].SourceRevision < out[j].SourceRevision
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > MaxSourceWorkspaceSourceDeletions {
		out = out[len(out)-MaxSourceWorkspaceSourceDeletions:]
	}
	return out
}

func mutationChangedPaths(current, next workspace.LedgerRecord) []string {
	seen := map[string]struct{}{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			seen[p] = struct{}{}
		}
	}
	for _, attr := range next.SourcePathAttributions {
		if attr.SourceRevision == next.SourceRevision {
			add(attr.Path)
		}
	}
	for _, del := range next.SourceDeletions {
		if del.Revision == next.SourceRevision {
			add(del.Path)
		}
	}
	prevDirty := make(map[string]struct{}, len(current.UncommittedPaths))
	for _, p := range current.UncommittedPaths {
		prevDirty[p] = struct{}{}
	}
	for _, p := range next.UncommittedPaths {
		if _, ok := prevDirty[p]; !ok {
			add(p)
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func mergeUniqueSorted(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, p := range a {
		if p = strings.TrimSpace(p); p != "" {
			seen[p] = struct{}{}
		}
	}
	for _, p := range b {
		if p = strings.TrimSpace(p); p != "" {
			seen[p] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (c *controllerProjects) PatchStatus(ctx context.Context, name string, patch []byte) error {
	project := &appsv1alpha1.Project{}
	project.SetName(name)
	return c.client.Status().Patch(ctx, project, ctrlclient.RawPatch(types.MergePatchType, patch))
}

func (c *controllerProjects) GetSourceWorkspace(ctx context.Context, name string) (*appsv1alpha1.SourceWorkspace, error) {
	sw := &appsv1alpha1.SourceWorkspace{}
	if err := c.client.Get(ctx, ctrlclient.ObjectKey{Name: name}, sw); err != nil {
		return nil, err
	}
	return sw, nil
}

func (c *controllerProjects) PatchSourceWorkspaceStatus(ctx context.Context, name string, patch []byte) error {
	sw := &appsv1alpha1.SourceWorkspace{}
	sw.SetName(name)
	return c.client.Status().Patch(ctx, sw, ctrlclient.RawPatch(types.MergePatchType, patch))
}
