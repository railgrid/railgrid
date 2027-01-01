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

// Package sourceworkspace reconciles SourceWorkspace CRs: managing one
// git-backed local working copy per (repositoryRef, branch) (or unattached
// local git directory for repo-less Projects), tracking attached Projects,
// fetching/auto-rebasing upstream changes, detecting SyncConflicts without
// force-pushing, and publishing changes via direct CAS push or pullRequest mode.
package sourceworkspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"net/url"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var connectionGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Connection"}

const (
	retryRequeueDelay    = 30 * time.Second
	conflictRequeueDelay = 2 * time.Minute
	convergeAttempts     = 3

	maxUncommittedPaths = 4096
	maxConflictPaths    = 1024
	maxAttachedProjects = 512
	maxLastSyncErrorLen = 2048
	maxConditionMsgLen  = 1024
)

// Reconciler reconciles SourceWorkspace objects across all bound workspaces.
type Reconciler struct {
	// Git is the git-backed SourceWorkspace engine.
	Git appsworkspace.GitWorkspace
	// Files keeps the shared SourceWorkspace tree-revision cache tag in sync
	// after git fast-forward/rebase mutations so FileStore writes do not hit
	// stale workspace_conflict errors.
	Files *appsworkspace.FileStore
	// Code invokes code add-on actions; nil defaults to HTTPCodeClient using
	// the manager's per-cluster rest.Config.
	Code CodeClient
	// SkipCodeWatch omits Repository watches when code add-on is not installed.
	SkipCodeWatch bool
	// Now overrides time.Now in tests.
	Now func() time.Time

	clusters      virtualworkspace.Clusters
	codeOnce      sync.Once
	defaultClient *HTTPCodeClient
}

// SetupWithManager registers the SourceWorkspace controller with mgr.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-sourceworkspace").
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: 4}).
		For(&appsv1alpha1.SourceWorkspace{}, mcbuilder.WithPredicates(sourceWorkspaceWatchPredicate())).
		Watches(&appsv1alpha1.Project{}, sourceWorkspacesOfProject)
	if !r.SkipCodeWatch {
		repo := &unstructured.Unstructured{}
		repo.SetGroupVersionKind(bindings.RepositoryGVK)
		b = b.Watches(repo, sourceWorkspacesOfRepository, mcbuilder.WithPredicates(repositoryWatchPredicate()))
	}
	return b.Complete(r)
}

func sourceWorkspaceWatchPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				return true
			}
			if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
				return true
			}
			if e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero() {
				return true
			}
			if !slices.Equal(e.ObjectOld.GetFinalizers(), e.ObjectNew.GetFinalizers()) {
				return true
			}
			if !maps.Equal(e.ObjectOld.GetAnnotations(), e.ObjectNew.GetAnnotations()) {
				return true
			}
			oldSW, okOld := e.ObjectOld.(*appsv1alpha1.SourceWorkspace)
			newSW, okNew := e.ObjectNew.(*appsv1alpha1.SourceWorkspace)
			if !okOld || !okNew {
				return true
			}
			if oldSW.Status.SourceRevision != newSW.Status.SourceRevision {
				return true
			}
			return !slices.Equal(oldSW.Status.UncommittedPaths, newSW.Status.UncommittedPaths)
		},
	}
}

func repositoryWatchPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldRepo, okOld := e.ObjectOld.(*unstructured.Unstructured)
			newRepo, okNew := e.ObjectNew.(*unstructured.Unstructured)
			if !okOld || !okNew {
				return true
			}
			if repositoryReady(oldRepo) != repositoryReady(newRepo) {
				return true
			}
			oldBranch, _, _ := unstructured.NestedString(oldRepo.Object, "status", "defaultBranch")
			newBranch, _, _ := unstructured.NestedString(newRepo.Object, "status", "defaultBranch")
			if oldBranch != newBranch {
				return true
			}
			oldConn, _, _ := unstructured.NestedString(oldRepo.Object, "spec", "connectionRef")
			newConn, _, _ := unstructured.NestedString(newRepo.Object, "spec", "connectionRef")
			return oldConn != newConn
		},
	}
}

func sourceWorkspacesOfProject(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	enqueue := func(q workqueue.TypedRateLimitingInterface[mcreconcile.Request], ref string) {
		if ref = strings.TrimSpace(ref); ref != "" {
			q.Add(mcreconcile.Request{ClusterName: name, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: ref}}})
		}
	}
	return handler.TypedFuncs[client.Object, mcreconcile.Request]{
		CreateFunc: func(_ context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			if p, ok := e.Object.(*appsv1alpha1.Project); ok {
				enqueue(q, p.Spec.SourceWorkspaceRef)
			}
		},
		DeleteFunc: func(_ context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			if p, ok := e.Object.(*appsv1alpha1.Project); ok {
				enqueue(q, p.Spec.SourceWorkspaceRef)
			}
		},
		UpdateFunc: func(_ context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			oldP, okOld := e.ObjectOld.(*appsv1alpha1.Project)
			newP, okNew := e.ObjectNew.(*appsv1alpha1.Project)
			if !okOld || !okNew {
				return
			}
			oldRef := strings.TrimSpace(oldP.Spec.SourceWorkspaceRef)
			newRef := strings.TrimSpace(newP.Spec.SourceWorkspaceRef)
			// Only enqueue when SourceWorkspaceRef changes or deletion starts,
			// avoiding status ping-pong storms.
			if oldRef == newRef && oldP.DeletionTimestamp.IsZero() == newP.DeletionTimestamp.IsZero() {
				return
			}
			enqueue(q, oldRef)
			if newRef != oldRef {
				enqueue(q, newRef)
			}
		},
		GenericFunc: func(_ context.Context, e event.TypedGenericEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			if p, ok := e.Object.(*appsv1alpha1.Project); ok {
				enqueue(q, p.Spec.SourceWorkspaceRef)
			}
		},
	}
}

func sourceWorkspacesOfRepository(name multicluster.ClusterName, cl cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	return mchandler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		var list appsv1alpha1.SourceWorkspaceList
		if err := cl.GetClient().List(ctx, &list); err != nil {
			return nil
		}
		var out []reconcile.Request
		for i := range list.Items {
			if strings.TrimSpace(list.Items[i].Spec.RepositoryRef) == obj.GetName() {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
			}
		}
		return out
	})(name, cl)
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Reconciler) codeClient() CodeClient {
	if r.Code != nil {
		return r.Code
	}
	r.codeOnce.Do(func() {
		r.defaultClient = &HTTPCodeClient{
			Configs: func(ctx context.Context, clusterName string) (*rest.Config, error) {
				cl, err := r.clusters.GetCluster(ctx, multicluster.ClusterName(clusterName))
				if err != nil {
					return nil, err
				}
				return cl.GetConfig(), nil
			},
		}
	})
	return r.defaultClient
}

// Reconcile brings one SourceWorkspace's local git checkout and remote sync
// status into alignment with its spec.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := klog.FromContext(ctx).WithValues("cluster", req.ClusterName, "sourceWorkspace", req.Name)
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()

	var sws appsv1alpha1.SourceWorkspace
	if err := c.Get(ctx, req.NamespacedName, &sws); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	scope := appsworkspace.SourceWorkspaceScope{
		Cluster: string(req.ClusterName),
		Name:    sws.Name,
		UID:     string(sws.UID),
	}

	if !sws.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&sws, appsv1alpha1.SourceWorkspaceFinalizer) {
			return ctrl.Result{}, nil
		}
		if r.Git != nil {
			if err := r.Git.DeleteCheckout(ctx, scope); err != nil {
				return ctrl.Result{}, err
			}
		}
		controllerutil.RemoveFinalizer(&sws, appsv1alpha1.SourceWorkspaceFinalizer)
		return ctrl.Result{}, c.Update(ctx, &sws)
	}

	if !controllerutil.ContainsFinalizer(&sws, appsv1alpha1.SourceWorkspaceFinalizer) {
		controllerutil.AddFinalizer(&sws, appsv1alpha1.SourceWorkspaceFinalizer)
		if err := c.Update(ctx, &sws); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Track attached Projects.
	var projects appsv1alpha1.ProjectList
	if err := c.List(ctx, &projects); err != nil {
		return ctrl.Result{}, err
	}
	attached := attachedProjectNames(projects.Items, sws.Name)

	now := metav1.NewTime(r.now())
	repoRef := strings.TrimSpace(sws.Spec.RepositoryRef)
	branch := strings.TrimSpace(sws.Spec.Branch)

	// Unattached (repo-less Project before set-repository): initialize local git dir.
	if repoRef == "" {
		var headSHA string
		var dirty []string
		if r.Git != nil {
			st, err := r.Git.EnsureCheckout(ctx, scope, appsworkspace.CheckoutOptions{Branch: branch})
			if err != nil {
				return requeueOrErr(retryRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
					s.AttachedProjects = attached
					s.Phase = appsv1alpha1.SourceWorkspacePhaseError
					s.LastSyncError = err.Error()
					s.LastSyncTime = &now
					s.ObservedGeneration = sws.Generation
					s.UpdatedAt = &now
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CheckoutFailed", err.Error(), sws.Generation)
				}))
			}
			headSHA = st.HeadCommitSHA
			dirty = st.DirtyPaths
		}
		var unattachedRev int64
		err = r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseUnattached
			s.HeadCommitSHA = headSHA
			s.UncommittedPaths = dirty
			s.ConflictPaths = nil
			s.LastSyncError = ""
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			if s.SourceRevision == 0 {
				s.SourceRevision = 1
			}
			unattachedRev = s.SourceRevision
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionTrue, "Unattached", "Local git workspace ready; waiting for repository binding", sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionTrue, "Unattached", "No remote attached", sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSyncConflict, metav1.ConditionFalse, "NoConflict", "No sync conflicts", sws.Generation)
		})
		if err == nil && r.Files != nil && unattachedRev > 0 {
			fileScope := appsworkspace.Scope{
				Cluster:             scope.Cluster,
				SourceWorkspaceName: scope.Name,
				SourceWorkspaceUID:  scope.UID,
			}
			if curLocal, lerr := r.Files.LocalTreeRevision(ctx, fileScope); lerr == nil && curLocal == 0 {
				_ = r.Files.SetLocalTreeRevision(ctx, fileScope, uint64(unattachedRev))
			}
		}
		return ctrl.Result{}, err
	}

	// Attached to a code Repository.
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: repoRef}, repo); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
				s.AttachedProjects = attached
				s.Phase = appsv1alpha1.SourceWorkspacePhasePending
				s.LastSyncError = fmt.Sprintf("Repository %q not found", repoRef)
				s.ObservedGeneration = sws.Generation
				s.UpdatedAt = &now
				setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "RepositoryNotFound", s.LastSyncError, sws.Generation)
			})
		}
		return ctrl.Result{}, err
	}
	if !repositoryReady(repo) {
		return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhasePending
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "RepositoryPending", "Waiting for Repository to be Ready", sws.Generation)
		})
	}
	if branch == "" {
		branch = bindings.ResolveRepositoryBranch(nil, repo)
	}
	if r.Git == nil {
		return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseReady
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionTrue, "Ready", "SourceWorkspace active (no local git store configured)", sws.Generation)
		})
	}

	connRef := strings.TrimSpace(sws.Spec.ConnectionRef)
	if connRef == "" {
		connRef, _, _ = unstructured.NestedString(repo.Object, "spec", "connectionRef")
	}
	var conn *unstructured.Unstructured
	if connRef != "" {
		gotConn := &unstructured.Unstructured{}
		gotConn.SetGroupVersionKind(connectionGVK)
		if err := c.Get(ctx, types.NamespacedName{Name: connRef}, gotConn); err != nil {
			if !apierrors.IsNotFound(err) {
				return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, sws.Status.HeadCommitSHA, sws.Status.UpstreamCommitSHA, now, fmt.Errorf("read Connection %q: %w", connRef, err)))
			}
		} else {
			conn = gotConn
		}
	}
	id := repoIdentityFrom(string(req.ClusterName), repo, conn)
	code := r.codeClient()

	creds, err := code.MintCloneToken(ctx, id)
	if err != nil {
		log.Info("Failed to mint clone token; retrying", "err", err)
		return requeueOrErr(retryRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CloneTokenUnavailable", err.Error(), sws.Generation)
		}))
	}

	co, err := r.Git.EnsureCheckout(ctx, scope, appsworkspace.CheckoutOptions{
		Branch:      branch,
		Credentials: &creds,
	})
	if err != nil {
		log.Info("Failed to ensure checkout; retrying", "err", err)
		return requeueOrErr(retryRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CheckoutFailed", err.Error(), sws.Generation)
		}))
	}

	// Fetch and auto-rebase when clean; detect SyncConflict without overwriting.
	syncRes, err := r.Git.SyncRemote(ctx, scope, creds, branch)
	if err != nil {
		log.Info("Remote sync failed; retrying", "err", err)
		return requeueOrErr(retryRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.HeadCommitSHA = co.HeadCommitSHA
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "SyncFailed", err.Error(), sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "SyncFailed", err.Error(), sws.Generation)
		}))
	}
	if syncRes.Conflict {
		msg := truncateUTF8Bytes(fmt.Sprintf("Sync conflict on %d path(s): %s", len(syncRes.ConflictPaths), strings.Join(syncRes.ConflictPaths, ", ")), 512)
		return requeueOrErr(conflictRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseConflict
			s.HeadCommitSHA = syncRes.HeadCommitSHA
			s.UpstreamCommitSHA = syncRes.UpstreamCommitSHA
			s.ConflictPaths = syncRes.ConflictPaths
			s.LastSyncError = msg
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "SyncConflict", msg, sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "SyncConflict", msg, sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSyncConflict, metav1.ConditionTrue, "SyncConflict", msg, sws.Generation)
		}))
	}

	st, err := r.Git.Status(ctx, scope)
	if err != nil {
		return ctrl.Result{}, err
	}

	prRef, prURL := sws.Status.PullRequestRef, sanitizeHTTPURL(sws.Status.PullRequestURL)
	headSHA := st.HeadCommitSHA
	upstreamSHA := syncRes.UpstreamCommitSHA
	if upstreamSHA == "" {
		upstreamSHA = st.UpstreamCommitSHA
	}
	publishedSHA := sws.Status.PublishedCommitSHA
	publishMode := strings.TrimSpace(sws.Spec.PublishMode)
	if publishMode == "" {
		publishMode = appsv1alpha1.SourcePublishModeDirect
	}

	// Determine whether local changes need committing and/or publishing.
	// In PR mode, compare headSHA against PublishedCommitSHA (not base
	// upstreamSHA) so we do not re-commit/re-bundle on every reconcile.
	needPublish := len(st.DirtyPaths) > 0
	if !needPublish && headSHA != "" {
		if publishMode == appsv1alpha1.SourcePublishModePullRequest {
			needPublish = headSHA != publishedSHA || (publishedSHA != "" && prURL == "")
		} else {
			needPublish = upstreamSHA == "" || headSHA != upstreamSHA
		}
	}

	if needPublish {
		targetBranch := branch
		expectedHead := upstreamSHA
		commitBase := upstreamSHA
		if publishMode == appsv1alpha1.SourcePublishModePullRequest {
			targetBranch = "railgrid/" + sws.Name
			remoteHead, herr := code.BranchHead(ctx, id, targetBranch)
			if herr != nil {
				log.Info("Failed to read PR branch head; retrying", "branch", targetBranch, "err", herr)
				return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, herr))
			}
			expectedHead = remoteHead
			if remoteHead != "" {
				// Base the next canonical PR commit directly on the current PR
				// branch head so PublishSnapshot advances it cleanly instead of
				// rejecting a non-fast-forward commit parented on baseBranch.
				commitBase = remoteHead
			}
			// After a fresh clone/restart with no local edits, never overwrite
			// an already-published PR branch back to base upstreamSHA.
			if len(st.DirtyPaths) == 0 && headSHA == upstreamSHA && publishedSHA != "" && remoteHead == publishedSHA {
				headSHA = publishedSHA
				if prURL == "" {
					base := strings.TrimSpace(sws.Spec.BaseBranch)
					if base == "" {
						base = branch
					}
					pr, prErr := code.FindOrCreatePullRequest(ctx, id, targetBranch, base, publishedSHA, "Railgrid sync: "+sws.Name, "Automated changes published from SourceWorkspace `"+sws.Name+"`.")
					if prErr != nil {
						log.Info("PullRequest creation failed; retrying", "err", prErr)
						return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, prErr))
					}
					prRef = fmt.Sprintf("#%d", pr.Number)
					prURL = sanitizeHTTPURL(pr.URL)
				}
				goto updateReady
			}
		}
		hasMore := false
		pub, err := r.Git.CommitLocal(ctx, scope, appsworkspace.PublishOptions{
			Message:      commitSubject(st.DirtyPaths),
			Branch:       branch,
			TargetBranch: targetBranch,
			ExpectedHead: commitBase,
			PublishMode:  publishMode,
			BaseBranch:   sws.Spec.BaseBranch,
			Credentials:  &creds,
		})
		if err != nil {
			return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, err))
		}
		skipPublish := false
		// Check PR-creation recovery BEFORE checking len(pub.Bundle) > 0 so a
		// transient FindOrCreatePullRequest failure retries cleanly even when
		// CommitLocal emits no new bundle (expectedHead == pub.CommitSHA).
		if publishMode == appsv1alpha1.SourcePublishModePullRequest && expectedHead != "" && expectedHead == pub.CommitSHA {
			headSHA = pub.CommitSHA
			publishedSHA = pub.CommitSHA
			skipPublish = true
			if prURL == "" {
				base := strings.TrimSpace(sws.Spec.BaseBranch)
				if base == "" {
					base = branch
				}
				pr, prErr := code.FindOrCreatePullRequest(ctx, id, targetBranch, base, pub.CommitSHA, "Railgrid sync: "+sws.Name, "Automated changes published from SourceWorkspace `"+sws.Name+"`.")
				if prErr != nil {
					log.Info("PullRequest creation failed; retrying", "err", prErr)
					return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, prErr))
				}
				prRef = fmt.Sprintf("#%d", pr.Number)
				prURL = sanitizeHTTPURL(pr.URL)
			}
		}
		if len(pub.Bundle) > 0 && !skipPublish {
			msg := strings.TrimSpace(pub.Message)
			if msg == "" {
				msg = commitSubject(st.DirtyPaths)
			}
			bundleRef, err := code.StageSnapshot(ctx, id, SnapshotPayload{
				BaseCommit: pub.BaseCommitSHA,
				Commit:     pub.CommitSHA,
				Tree:       pub.TreeSHA,
				Message:    msg,
				Bundle:     pub.Bundle,
			})
			if err != nil {
				return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, err))
			}
			err = code.PublishSnapshot(ctx, id, bundleRef, targetBranch, expectedHead)
			if errors.Is(err, ErrPushForbidden) {
				msg := fmt.Sprintf("Push forbidden: %s", err.Error())
				return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
					s.AttachedProjects = attached
					s.Phase = appsv1alpha1.SourceWorkspacePhaseError
					s.HeadCommitSHA = pub.CommitSHA
					s.UpstreamCommitSHA = upstreamSHA
					s.LastSyncError = msg
					s.LastSyncTime = &now
					s.ObservedGeneration = sws.Generation
					s.UpdatedAt = &now
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "PushForbidden", msg, sws.Generation)
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "PushForbidden", msg, sws.Generation)
				})
			}
			if errors.Is(err, ErrPushRejected) {
				msg := fmt.Sprintf("Push rejected (%s); if the target branch is protected, set publishMode: pullRequest", err.Error())
				return requeueOrErr(conflictRequeueDelay, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
					s.AttachedProjects = attached
					s.Phase = appsv1alpha1.SourceWorkspacePhaseConflict
					s.HeadCommitSHA = pub.CommitSHA
					s.UpstreamCommitSHA = upstreamSHA
					s.LastSyncError = msg
					s.LastSyncTime = &now
					s.ObservedGeneration = sws.Generation
					s.UpdatedAt = &now
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "PushRejected", msg, sws.Generation)
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "PushRejected", msg, sws.Generation)
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionSyncConflict, metav1.ConditionTrue, "PushRejected", msg, sws.Generation)
				}))
			}
			if err != nil {
				return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, pub.CommitSHA, upstreamSHA, now, err))
			}
			headSHA = pub.CommitSHA
			publishedSHA = pub.CommitSHA
			hasMore = pub.HasMore
			if publishMode == appsv1alpha1.SourcePublishModePullRequest {
				base := strings.TrimSpace(sws.Spec.BaseBranch)
				if base == "" {
					base = branch
				}
				pr, prErr := code.FindOrCreatePullRequest(ctx, id, targetBranch, base, pub.CommitSHA, "Railgrid sync: "+sws.Name, "Automated changes published from SourceWorkspace `"+sws.Name+"`.")
				if prErr != nil {
					log.Info("PullRequest creation failed; retrying", "err", prErr)
					return requeueOrErr(retryRequeueDelay, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, prErr))
				}
				prRef = fmt.Sprintf("#%d", pr.Number)
				prURL = sanitizeHTTPURL(pr.URL)
			} else {
				upstreamSHA = pub.CommitSHA
			}
		}
		// Refresh dirty list after commit.
		if refreshed, rerr := r.Git.Status(ctx, scope); rerr == nil {
			st = refreshed
		}
		if hasMore {
			// Immediately continue publishing remaining chunks back-to-back.
			if err := r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
				s.AttachedProjects = attached
				s.Phase = appsv1alpha1.SourceWorkspacePhasePending
				s.HeadCommitSHA = headSHA
				s.UpstreamCommitSHA = upstreamSHA
				s.PublishedCommitSHA = publishedSHA
				s.UncommittedPaths = st.DirtyPaths
				s.ConflictPaths = nil
				s.PullRequestRef = prRef
				s.PullRequestURL = prURL
				s.LastSyncError = ""
				s.LastSyncTime = &now
				s.ObservedGeneration = sws.Generation
				s.UpdatedAt = &now
				if s.SourceRevision == 0 {
					s.SourceRevision = 1
				}
			}); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{Requeue: true}, nil
		}
	}

updateReady:

	var newRev int64
	err = r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
		s.AttachedProjects = attached
		s.Phase = appsv1alpha1.SourceWorkspacePhaseReady
		s.HeadCommitSHA = headSHA
		s.UpstreamCommitSHA = upstreamSHA
		s.PublishedCommitSHA = publishedSHA
		s.UncommittedPaths = st.DirtyPaths
		s.ConflictPaths = nil
		s.PullRequestRef = prRef
		s.PullRequestURL = prURL
		s.LastSyncError = ""
		s.LastSyncTime = &now
		s.ObservedGeneration = sws.Generation
		s.UpdatedAt = &now
		if s.SourceRevision == 0 {
			s.SourceRevision = 1
		}
		if syncRes.Updated && len(syncRes.ChangedPaths) > 0 {
			s.SourceRevision++
			s.LastChangedPaths = syncRes.ChangedPaths
		}
		newRev = s.SourceRevision
		setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionTrue, "Ready", "SourceWorkspace synced", sws.Generation)
		setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionTrue, "Synced", "Up to date with upstream", sws.Generation)
		setCondition(s, appsv1alpha1.SourceWorkspaceConditionSyncConflict, metav1.ConditionFalse, "NoConflict", "No sync conflicts", sws.Generation)
	})
	if err == nil && r.Files != nil && newRev > 0 {
		_ = r.Files.SetLocalTreeRevision(ctx, appsworkspace.Scope{
			Cluster:             scope.Cluster,
			SourceWorkspaceName: scope.Name,
			SourceWorkspaceUID:  scope.UID,
		}, uint64(newRev))
	}
	return ctrl.Result{}, err
}

func requeueOrErr(after time.Duration, statusErr error) (ctrl.Result, error) {
	if statusErr != nil {
		return ctrl.Result{}, statusErr
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

func (r *Reconciler) recordSyncError(ctx context.Context, c client.Client, sws *appsv1alpha1.SourceWorkspace, attached []string, headSHA, upstreamSHA string, now metav1.Time, err error) error {
	return r.updateStatus(ctx, c, sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
		s.AttachedProjects = attached
		s.Phase = appsv1alpha1.SourceWorkspacePhaseError
		s.HeadCommitSHA = headSHA
		s.UpstreamCommitSHA = upstreamSHA
		s.LastSyncError = err.Error()
		s.LastSyncTime = &now
		s.ObservedGeneration = sws.Generation
		s.UpdatedAt = &now
		setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "PublishFailed", err.Error(), sws.Generation)
		setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "PublishFailed", err.Error(), sws.Generation)
	})
}

func (r *Reconciler) updateStatus(ctx context.Context, c client.Client, sws *appsv1alpha1.SourceWorkspace, mutate func(*appsv1alpha1.SourceWorkspaceStatus)) error {
	for attempt := 1; ; attempt++ {
		current := &appsv1alpha1.SourceWorkspace{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(sws), current); err != nil {
			return client.IgnoreNotFound(err)
		}
		if current.UID != sws.UID {
			return nil
		}
		before := current.Status.DeepCopy()
		mutate(&current.Status)
		clampSourceWorkspaceStatus(&current.Status)
		// Exclude timestamp-only churn from the equality check so healthy
		// no-op reconciles do not trigger continuous watch storms.
		beforeCmp := before.DeepCopy()
		afterCmp := current.Status.DeepCopy()
		beforeCmp.LastSyncTime, beforeCmp.UpdatedAt = nil, nil
		afterCmp.LastSyncTime, afterCmp.UpdatedAt = nil, nil
		if equality.Semantic.DeepEqual(*beforeCmp, *afterCmp) {
			*sws = *current
			return nil
		}
		err := c.Status().Update(ctx, current)
		if err == nil {
			*sws = *current
			return nil
		}
		if !apierrors.IsConflict(err) || attempt >= convergeAttempts {
			return err
		}
	}
}

func clampSourceWorkspaceStatus(s *appsv1alpha1.SourceWorkspaceStatus) {
	if len(s.UncommittedPaths) > maxUncommittedPaths {
		s.UncommittedPaths = s.UncommittedPaths[:maxUncommittedPaths]
	}
	if len(s.LastChangedPaths) > maxUncommittedPaths {
		s.LastChangedPaths = s.LastChangedPaths[:maxUncommittedPaths]
	}
	if len(s.ConflictPaths) > maxConflictPaths {
		s.ConflictPaths = s.ConflictPaths[:maxConflictPaths]
	}
	if len(s.AttachedProjects) > maxAttachedProjects {
		s.AttachedProjects = s.AttachedProjects[:maxAttachedProjects]
	}
	s.LastSyncError = truncateUTF8Bytes(s.LastSyncError, maxLastSyncErrorLen)
	s.PullRequestURL = sanitizeHTTPURL(s.PullRequestURL)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func sanitizeHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return raw
}

func attachedProjectNames(projects []appsv1alpha1.Project, swsName string) []string {
	var out []string
	for _, p := range projects {
		if p.DeletionTimestamp != nil {
			continue
		}
		if strings.TrimSpace(p.Spec.SourceWorkspaceRef) == swsName {
			out = append(out, p.Name)
		}
	}
	sort.Strings(out)
	return out
}

func repositoryReady(repo *unstructured.Unstructured) bool {
	status, ok := bindings.ConditionStatus(repo, "Ready")
	return repo != nil && ok && strings.EqualFold(status, "True")
}

func setCondition(status *appsv1alpha1.SourceWorkspaceStatus, condType string, condStatus metav1.ConditionStatus, reason, message string, generation int64) {
	message = truncateUTF8Bytes(message, maxConditionMsgLen)
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             condStatus,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
}

func commitSubject(paths []string) string {
	switch len(paths) {
	case 0:
		return "Implementation snapshot"
	case 1:
		return "Update " + paths[0]
	default:
		return fmt.Sprintf("Update %d files", len(paths))
	}
}
