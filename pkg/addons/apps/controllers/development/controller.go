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

// Package development keeps every Project's development sandbox running its
// working copy.
//
// A write to a working copy advances the Project's ledger revision
// (status.workspace.sourceRevision); the sandbox is the project's
// development Instance. Either changing wakes the Project here, and a
// sandbox that does not run the current revision, or is another incarnation
// than the one last synced, is synced through the development package's
// Syncer. What the sync left behind is the Project's status.development (the
// revision synced, the agents' revision offsets, the last failure) and the
// DevelopmentSynced condition: this reconciler is their only writer. A
// sandbox still being provisioned is waited for on its Instance's events,
// and asked again after syncBackoff; a sync refused for what was sent waits
// for the next change.
package development

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/project"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	devsandbox "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// syncBackoff paces asking a sandbox still being provisioned again: its
	// components accepting traffic is not an event.
	syncBackoff = 15 * time.Second
	// syncBound bounds one sync in a reconcile: one component sync's own
	// bound (a dependency reload can take that long). A slow sandbox holds
	// one of the controller's workers, never all of them.
	syncBound = 5 * time.Minute
	// workers is how many projects are synced at once.
	workers = 16
	// maxSyncError bounds status.development.lastSyncError.
	maxSyncError = 2048
)

// The DevelopmentSynced reasons.
const (
	reasonSynced       = "Synced"
	reasonNoSandbox    = "NoSandbox"
	reasonProvisioning = "WaitingForSandbox"
	reasonRefused      = "SyncRefused"
	reasonFailed       = "SyncFailed"
)

// Syncer syncs a working copy into a sandbox (development.Syncer).
type Syncer interface {
	Sync(ctx context.Context, cluster string, c client.Client, config *rest.Config, p *appsv1alpha1.Project) (devsandbox.Synced, error)
}

// Reconciler syncs every Project's working copy into its sandbox.
type Reconciler struct {
	Syncer Syncer
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// SkipInfraWatch omits the watch on infrastructure Instances when the
	// infrastructure add-on is not installed on the platform.
	SkipInfraWatch bool

	clusters virtualworkspace.Clusters
}

// developmentSpecDigest returns a canonical SHA-256 hex digest of all Project
// spec fields that affect development sandbox syncing or runtime config.
func developmentSpecDigest(p *appsv1alpha1.Project) string {
	payload := struct {
		SourceWorkspaceRef string   `json:"sourceWorkspaceRef,omitempty"`
		RepositoryRef      string   `json:"repositoryRef,omitempty"`
		Branch             string   `json:"branch,omitempty"`
		Path               string   `json:"path,omitempty"`
		IncludePaths       []string `json:"includePaths,omitempty"`
		WorkflowFile       string   `json:"workflowFile,omitempty"`
		InstallCommand     string   `json:"installCommand,omitempty"`
		StartCommand       string   `json:"startCommand,omitempty"`
		WatchPaths         []string `json:"watchPaths,omitempty"`
	}{}
	if p != nil {
		payload.SourceWorkspaceRef = strings.TrimSpace(p.Spec.SourceWorkspaceRef)
		if r := p.Spec.Repository; r != nil {
			payload.RepositoryRef = strings.TrimSpace(r.RepositoryRef)
			payload.Branch = strings.TrimSpace(r.Branch)
			payload.Path = strings.TrimSpace(r.Path)
			payload.IncludePaths = slices.Clone(r.IncludePaths)
			slices.Sort(payload.IncludePaths)
			payload.WorkflowFile = strings.TrimSpace(r.WorkflowFile)
		}
		if d := p.Spec.Development; d != nil {
			payload.InstallCommand = strings.TrimSpace(d.InstallCommand)
			payload.StartCommand = strings.TrimSpace(d.StartCommand)
			payload.WatchPaths = slices.Clone(d.WatchPaths)
			slices.Sort(payload.WatchPaths)
		}
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SetupWithManager registers the reconciler: a Project (its ledger revision
// is in its status) and its Instances wake it.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(project.InstanceGVK)
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-development").
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: workers}).
		For(&appsv1alpha1.Project{}).
		Watches(&appsv1alpha1.SourceWorkspace{}, projectsOfSourceWorkspace, mcbuilder.WithPredicates(sourceWorkspacePredicate()))
	if !r.SkipInfraWatch {
		b = b.Watches(instance, mchandler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
			if owner := obj.GetLabels()[bindings.ProjectLabel]; owner != "" {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: owner}}}
			}
			return nil
		}))
	}
	return b.Complete(r)
}

// projectsOfSourceWorkspace maps a SourceWorkspace change to every Project
// attached to it whose closure matches status.lastChangedPaths (or all
// attached Projects when lastChangedPaths is empty). This guarantees shared
// includePath / root-lockfile edits automatically re-sync every affected
// Project's dev sandbox.
func projectsOfSourceWorkspace(name multicluster.ClusterName, cl cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	return mchandler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		sw, ok := obj.(*appsv1alpha1.SourceWorkspace)
		if !ok {
			return nil
		}
		return projectsAffectedBySourceWorkspace(ctx, cl.GetClient(), sw)
	})(name, cl)
}

// sourceWorkspacePredicate filters out status-only timestamp/condition ticks
// that cannot affect which Projects need a development sandbox re-sync.
func sourceWorkspacePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			sw, ok := e.Object.(*appsv1alpha1.SourceWorkspace)
			return !ok || sw.Status.SourceRevision > 0 || len(sw.Status.LastChangedPaths) > 0
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldSW, okOld := e.ObjectOld.(*appsv1alpha1.SourceWorkspace)
			newSW, okNew := e.ObjectNew.(*appsv1alpha1.SourceWorkspace)
			if !okOld || !okNew {
				return true
			}
			return oldSW.Generation != newSW.Generation ||
				oldSW.Status.SourceRevision != newSW.Status.SourceRevision ||
				!slices.Equal(oldSW.Status.AttachedProjects, newSW.Status.AttachedProjects) ||
				!slices.Equal(oldSW.Status.LastChangedPaths, newSW.Status.LastChangedPaths)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return true },
	}
}

func projectsAffectedBySourceWorkspace(ctx context.Context, c client.Reader, sw *appsv1alpha1.SourceWorkspace) []reconcile.Request {
	if sw == nil || sw.Name == "" {
		return nil
	}
	var repo *unstructured.Unstructured
	if repoRef := strings.TrimSpace(sw.Spec.RepositoryRef); repoRef != "" {
		candidate := &unstructured.Unstructured{}
		candidate.SetGroupVersionKind(bindings.RepositoryGVK)
		if err := c.Get(ctx, types.NamespacedName{Name: repoRef}, candidate); err == nil {
			repo = candidate
		}
	}
	var projects appsv1alpha1.ProjectList
	if err := c.List(ctx, &projects); err != nil {
		klog.FromContext(ctx).Error(err, "listing Projects for SourceWorkspace", "sourceWorkspace", sw.Name)
		return nil
	}
	attached := make(map[string]bool, len(sw.Status.AttachedProjects))
	for _, name := range sw.Status.AttachedProjects {
		attached[strings.TrimSpace(name)] = true
	}
	var out []reconcile.Request
	for i := range projects.Items {
		p := &projects.Items[i]
		if !p.DeletionTimestamp.IsZero() || p.Spec.Template == nil || p.Spec.Template.Name == "" {
			continue
		}
		if !projectMatchesSourceWorkspace(p, sw, attached, repo) {
			continue
		}
		skipFilter := len(sw.Status.LastChangedPaths) == 0 ||
			p.Status.Development == nil ||
			sw.Status.SourceRevision > p.Status.Development.SyncedRevision+1
		if !skipFilter {
			cfg := devsandbox.ProjectClosureConfig(p)
			if !devsandbox.IsClosureAffectedByChanges(sw.Status.LastChangedPaths, cfg, nil) {
				continue
			}
		}
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
	}
	return out
}

func projectMatchesSourceWorkspace(p *appsv1alpha1.Project, sw *appsv1alpha1.SourceWorkspace, attached map[string]bool, repo *unstructured.Unstructured) bool {
	if swRef := strings.TrimSpace(p.Spec.SourceWorkspaceRef); swRef != "" {
		return swRef == sw.Name
	}
	if attached[p.Name] {
		return true
	}
	if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) != "" {
		var matchRepo *unstructured.Unstructured
		if repo != nil && repo.GetName() == strings.TrimSpace(p.Spec.Repository.RepositoryRef) {
			matchRepo = repo
		}
		if bindings.EffectiveSourceWorkspaceName(p, matchRepo) == sw.Name {
			return true
		}
	}
	return false
}

// Reconcile syncs one Project's working copy into its sandbox when it does
// not run it.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := klog.FromContext(ctx).WithValues("cluster", req.ClusterName, "project", req.Name)
	if r.Syncer == nil {
		return ctrl.Result{}, nil
	}
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()
	p := &appsv1alpha1.Project{}
	if err := c.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !p.DeletionTimestamp.IsZero() || p.Spec.Template == nil || p.Spec.Template.Name == "" {
		return ctrl.Result{}, nil
	}
	revision := int64(0)
	if p.Status.Workspace != nil {
		revision = p.Status.Workspace.SourceRevision
	}
	if swRef := strings.TrimSpace(p.Spec.SourceWorkspaceRef); swRef != "" {
		sw := &appsv1alpha1.SourceWorkspace{}
		if err := c.Get(ctx, types.NamespacedName{Name: swRef}, sw); err == nil {
			if sw.Status.SourceRevision > revision {
				revision = sw.Status.SourceRevision
			}
		} else if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("reading SourceWorkspace %s: %w", swRef, err)
		}
	}
	if revision == 0 {
		// A working copy never written has nothing to sync.
		return ctrl.Result{}, nil
	}

	ctx = appsworkspace.ContextWithLedger(ctx, projectledger.FromControllerClient(c))
	dev := p.Status.Development
	if dev == nil {
		dev = &appsv1alpha1.ProjectDevelopmentStatus{}
	}
	// A sync someone asked for (sync-development) is run even when the
	// sandbox runs the current revision, and answered in status.
	request := p.Annotations[appsv1alpha1.ProjectSyncRequestAnnotation]
	requested := request != "" && request != dev.ObservedSyncRequest
	answer := func(status *appsv1alpha1.ProjectStatus) {
		if requested {
			if status.Development == nil {
				status.Development = &appsv1alpha1.ProjectDevelopmentStatus{}
			}
			status.Development.ObservedSyncRequest = request
		}
	}

	name, uid, found, err := devsandbox.Sandbox(ctx, c, p)
	if err != nil {
		var invalid *devsandbox.TargetError
		if !errors.As(err, &invalid) {
			// A read that failed is retried.
			return ctrl.Result{}, fmt.Errorf("reading the development sandbox: %w", err)
		}
		// The project names no sandbox it can have (no development binding,
		// a Template that is not there): a spec change wakes it.
		return ctrl.Result{}, r.update(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
			setCondition(status, p.Generation, metav1.ConditionFalse, reasonNoSandbox, err.Error())
			answer(status)
			if requested {
				status.Development.LastSyncError = bounded(err.Error())
			}
		})
	}
	if !found {
		// Its Instance being created wakes the project.
		message := fmt.Sprintf("Waiting for the development Instance %s", name)
		return ctrl.Result{}, r.update(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
			setCondition(status, p.Generation, metav1.ConditionFalse, reasonProvisioning, message)
			answer(status)
			if requested {
				status.Development.LastSyncError = message
			}
		})
	}
	specDigest := developmentSpecDigest(p)
	syncedCond := apimeta.FindStatusCondition(p.Status.Conditions, appsv1alpha1.ProjectConditionDevelopmentSynced)
	specChanged := (dev.ObservedSpecDigest != "" && dev.ObservedSpecDigest != specDigest) ||
		(dev.ObservedSpecDigest == "" && (dev.SyncedRevision > 0 || dev.RefusedRevision > 0) && syncedCond != nil && syncedCond.ObservedGeneration > 0 && syncedCond.ObservedGeneration < p.Generation)
	if !requested && dev.InstanceUID == uid {
		switch {
		case !specChanged && dev.SyncedRevision >= revision && dev.LastSyncError == "":
			return ctrl.Result{}, r.update(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
				if status.Development == nil {
					status.Development = &appsv1alpha1.ProjectDevelopmentStatus{}
				}
				status.Development.ObservedSpecDigest = specDigest
				setCondition(status, p.Generation, metav1.ConditionTrue, reasonSynced, fmt.Sprintf("The sandbox runs revision %d", dev.SyncedRevision))
			})
		case dev.RefusedRevision == revision && (dev.ObservedSpecDigest == "" || dev.ObservedSpecDigest == specDigest) && !specChanged:
			// Refused for what was sent: the next change, spec edit, or a
			// request sends it again.
			return ctrl.Result{}, nil
		}
	}

	syncCtx, cancel := context.WithTimeout(ctx, syncBound)
	synced, syncErr := r.Syncer.Sync(syncCtx, string(req.ClusterName), c, cl.GetConfig(), p)
	cancel()
	if errors.Is(syncErr, devsandbox.ErrRevisionChanged) {
		// Transient mid-sync revision race: preserve any offsets/instance
		// identity recorded by components that already succeeded, do not
		// pollute LastSyncError, and let controller-runtime retry with backoff.
		if synced.InstanceUID != "" || len(synced.Offsets) > 0 {
			if updateErr := r.update(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
				next := status.Development
				if next == nil {
					next = &appsv1alpha1.ProjectDevelopmentStatus{}
				}
				if synced.InstanceUID != "" && next.InstanceUID != synced.InstanceUID {
					next = &appsv1alpha1.ProjectDevelopmentStatus{ObservedSyncRequest: next.ObservedSyncRequest}
				}
				if synced.InstanceUID != "" {
					next.Instance, next.InstanceUID = synced.Instance, synced.InstanceUID
				}
				next.Components = mergeOffsets(next.Components, synced.Offsets)
				status.Development = next
			}); updateErr != nil {
				log.V(1).Info("Unable to persist partial sync offsets before retry", "err", updateErr.Error())
			}
		}
		log.V(1).Info("Working copy changed during sync; retrying with backoff", "err", syncErr.Error())
		return ctrl.Result{}, fmt.Errorf("syncing the development sandbox: %w", syncErr)
	}
	now := metav1.NewTime(r.now())
	err = r.update(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
		next := status.Development
		if next == nil {
			next = &appsv1alpha1.ProjectDevelopmentStatus{}
		}
		if synced.InstanceUID != "" && next.InstanceUID != synced.InstanceUID {
			// Another sandbox: nothing of the last one's sync holds.
			next = &appsv1alpha1.ProjectDevelopmentStatus{ObservedSyncRequest: next.ObservedSyncRequest}
		}
		if synced.InstanceUID != "" {
			next.Instance, next.InstanceUID = synced.Instance, synced.InstanceUID
		}
		next.LastSyncTime = &now
		next.Components = mergeOffsets(next.Components, synced.Offsets)
		if syncErr == nil {
			next.SyncedRevision, next.LastSyncError, next.RefusedRevision, next.ObservedSpecDigest = int64(synced.Revision), "", 0, specDigest
			setCondition(status, p.Generation, metav1.ConditionTrue, reasonSynced, fmt.Sprintf("The sandbox runs revision %d", synced.Revision))
		} else {
			next.LastSyncError = bounded(syncErr.Error())
			reason := reasonFailed
			switch {
			case devsandbox.Provisioning(syncErr):
				reason = reasonProvisioning
			case devsandbox.Permanent(syncErr):
				reason = reasonRefused
				next.RefusedRevision = revision
				next.ObservedSpecDigest = specDigest
			}
			setCondition(status, p.Generation, metav1.ConditionFalse, reason, next.LastSyncError)
		}
		status.Development = next
		answer(status)
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case syncErr == nil:
		return ctrl.Result{}, nil
	case devsandbox.Provisioning(syncErr):
		log.V(1).Info("Sandbox not ready for a sync; asking again", "err", syncErr.Error())
		return ctrl.Result{RequeueAfter: syncBackoff}, nil
	case devsandbox.Permanent(syncErr):
		log.Info("Sync refused; the next change retries it", "err", syncErr.Error())
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, fmt.Errorf("syncing the development sandbox: %w", syncErr)
}

// update applies mutate to the Project's status as it is now and writes it
// when that changed anything, under the version read.
func (r *Reconciler) update(ctx context.Context, c client.Client, p *appsv1alpha1.Project, mutate func(*appsv1alpha1.ProjectStatus)) error {
	current := &appsv1alpha1.Project{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(p), current); err != nil {
		return client.IgnoreNotFound(err)
	}
	if current.UID != p.UID {
		return nil
	}
	before := current.Status.DeepCopy()
	mutate(&current.Status)
	if equalStatus(*before, current.Status) {
		return nil
	}
	return c.Status().Update(ctx, current)
}

// equalStatus compares statuses ignoring a sync's time, so a pass that
// changes nothing writes nothing.
func equalStatus(a, b appsv1alpha1.ProjectStatus) bool {
	a, b = *a.DeepCopy(), *b.DeepCopy()
	if a.Development != nil && b.Development != nil {
		a.Development.LastSyncTime, b.Development.LastSyncTime = nil, nil
	}
	return equality.Semantic.DeepEqual(a, b)
}

func setCondition(status *appsv1alpha1.ProjectStatus, generation int64, s metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: appsv1alpha1.ProjectConditionDevelopmentSynced, Status: s, Reason: reason, Message: bounded(message), ObservedGeneration: generation,
	})
}

// mergeOffsets raises the recorded offsets to the sync's, and never lowers
// one.
func mergeOffsets(recorded []appsv1alpha1.ProjectDevelopmentComponentStatus, offsets map[string]uint64) []appsv1alpha1.ProjectDevelopmentComponentStatus {
	merged := map[string]int64{}
	for _, c := range recorded {
		merged[c.Name] = c.RevisionOffset
	}
	for name, offset := range offsets {
		if int64(offset) > merged[name] {
			merged[name] = int64(offset)
		}
	}
	out := make([]appsv1alpha1.ProjectDevelopmentComponentStatus, 0, len(merged))
	for name, offset := range merged {
		if offset > 0 {
			out = append(out, appsv1alpha1.ProjectDevelopmentComponentStatus{Name: name, RevisionOffset: offset})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) == 0 {
		return nil
	}
	return out
}

func bounded(message string) string {
	if len(message) > maxSyncError {
		return message[:maxSyncError-3] + "..."
	}
	return message
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
