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
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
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

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var connectionGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Connection"}

const (
	retryRequeueDelay = 30 * time.Second
	convergeAttempts  = 3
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

	clusters virtualworkspace.Clusters
}

// SetupWithManager registers the SourceWorkspace controller with mgr.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-sourceworkspace").
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: 4}).
		For(&appsv1alpha1.SourceWorkspace{}, mcbuilder.WithPredicates(sourceWorkspaceWatchPredicate())).
		Watches(&appsv1alpha1.Project{}, mchandler.EnqueueRequestsFromMapFunc(sourceWorkspacesOfProject))
	if !r.SkipCodeWatch {
		repo := &unstructured.Unstructured{}
		repo.SetGroupVersionKind(bindings.RepositoryGVK)
		b = b.Watches(repo, sourceWorkspacesOfRepository)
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

func sourceWorkspacesOfProject(_ context.Context, obj client.Object) []reconcile.Request {
	p, ok := obj.(*appsv1alpha1.Project)
	if !ok {
		return nil
	}
	ref := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if ref == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: ref}}}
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
	return &HTTPCodeClient{
		Configs: func(ctx context.Context, clusterName string) (*rest.Config, error) {
			cl, err := r.clusters.GetCluster(ctx, multicluster.ClusterName(clusterName))
			if err != nil {
				return nil, err
			}
			return cl.GetConfig(), nil
		},
	}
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
		return ctrl.Result{}, nil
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
				return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
					s.AttachedProjects = attached
					s.Phase = appsv1alpha1.SourceWorkspacePhaseError
					s.LastSyncError = err.Error()
					s.LastSyncTime = &now
					s.ObservedGeneration = sws.Generation
					s.UpdatedAt = &now
					setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CheckoutFailed", err.Error(), sws.Generation)
				})
			}
			headSHA = st.HeadCommitSHA
			dirty = st.DirtyPaths
		}
		return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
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
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionTrue, "Unattached", "Local git workspace ready; waiting for repository binding", sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionTrue, "Unattached", "No remote attached", sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSyncConflict, metav1.ConditionFalse, "NoConflict", "No sync conflicts", sws.Generation)
		})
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
		if err := c.Get(ctx, types.NamespacedName{Name: connRef}, gotConn); err == nil {
			conn = gotConn
		}
	}
	id := repoIdentityFrom(string(req.ClusterName), repo, conn)
	code := r.codeClient()

	creds, err := code.MintCloneToken(ctx, id)
	if err != nil {
		log.Info("Failed to mint clone token; retrying", "err", err)
		return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CloneTokenUnavailable", err.Error(), sws.Generation)
		})
	}

	co, err := r.Git.EnsureCheckout(ctx, scope, appsworkspace.CheckoutOptions{
		Branch:      branch,
		Credentials: &creds,
	})
	if err != nil {
		log.Info("Failed to ensure checkout; retrying", "err", err)
		return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "CheckoutFailed", err.Error(), sws.Generation)
		})
	}

	// Fetch and auto-rebase when clean; detect SyncConflict without overwriting.
	syncRes, err := r.Git.SyncRemote(ctx, scope, creds, branch)
	if err != nil {
		log.Info("Remote sync failed; retrying", "err", err)
		return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
			s.AttachedProjects = attached
			s.Phase = appsv1alpha1.SourceWorkspacePhaseError
			s.HeadCommitSHA = co.HeadCommitSHA
			s.LastSyncError = err.Error()
			s.LastSyncTime = &now
			s.ObservedGeneration = sws.Generation
			s.UpdatedAt = &now
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionReady, metav1.ConditionFalse, "SyncFailed", err.Error(), sws.Generation)
			setCondition(s, appsv1alpha1.SourceWorkspaceConditionSynced, metav1.ConditionFalse, "SyncFailed", err.Error(), sws.Generation)
		})
	}
	if syncRes.Conflict {
		msg := fmt.Sprintf("Sync conflict on %d path(s): %s", len(syncRes.ConflictPaths), strings.Join(syncRes.ConflictPaths, ", "))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return ctrl.Result{}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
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
		})
	}

	st, err := r.Git.Status(ctx, scope)
	if err != nil {
		return ctrl.Result{RequeueAfter: retryRequeueDelay}, err
	}

	prRef, prURL := sws.Status.PullRequestRef, sws.Status.PullRequestURL
	headSHA := st.HeadCommitSHA
	upstreamSHA := syncRes.UpstreamCommitSHA
	if upstreamSHA == "" {
		upstreamSHA = st.UpstreamCommitSHA
	}
	publishMode := strings.TrimSpace(sws.Spec.PublishMode)
	if publishMode == "" {
		publishMode = appsv1alpha1.SourcePublishModeDirect
	}

	// Publish dirty/ahead commits when not in conflict.
	if len(st.DirtyPaths) > 0 || (headSHA != "" && upstreamSHA != "" && headSHA != upstreamSHA) {
		pub, err := r.Git.CommitLocal(ctx, scope, appsworkspace.PublishOptions{
			Message:      commitSubject(st.DirtyPaths),
			Branch:       branch,
			ExpectedHead: upstreamSHA,
			PublishMode:  publishMode,
			BaseBranch:   sws.Spec.BaseBranch,
		})
		if err != nil {
			return ctrl.Result{RequeueAfter: retryRequeueDelay}, err
		}
		if len(pub.Bundle) > 0 {
			targetBranch := branch
			expectedHead := upstreamSHA
			skipPublish := false
			if publishMode == appsv1alpha1.SourcePublishModePullRequest {
				targetBranch = "railgrid/" + sws.Name
				expectedHead = ""
				if remoteHead, herr := code.BranchHead(ctx, id, targetBranch); herr == nil {
					expectedHead = remoteHead
				}
				if expectedHead != "" && expectedHead == pub.CommitSHA {
					headSHA = pub.CommitSHA
					skipPublish = true
					if prURL == "" {
						base := strings.TrimSpace(sws.Spec.BaseBranch)
						if base == "" {
							base = branch
						}
						pr, prErr := code.FindOrCreatePullRequest(ctx, id, targetBranch, base, pub.CommitSHA, "Railgrid sync: "+sws.Name, "Automated changes published from SourceWorkspace `"+sws.Name+"`.")
						if prErr != nil {
							log.Info("PullRequest creation failed; retrying", "err", prErr)
							return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, prErr)
						}
						prRef = fmt.Sprintf("#%d", pr.Number)
						prURL = pr.URL
					}
				}
			}
			if !skipPublish {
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
					return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, err)
				}
				err = code.PublishSnapshot(ctx, id, bundleRef, targetBranch, expectedHead)
				if errors.Is(err, ErrPushRejected) {
					// Remote advanced concurrently; mark SyncConflict / requeue to re-fetch.
					msg := "Upstream branch advanced during publish; retrying sync"
					return ctrl.Result{RequeueAfter: 5 * time.Second}, r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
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
					})
				}
				if err != nil {
					return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.recordSyncError(ctx, c, &sws, attached, pub.CommitSHA, upstreamSHA, now, err)
				}
				headSHA = pub.CommitSHA
				if publishMode == appsv1alpha1.SourcePublishModePullRequest {
					base := strings.TrimSpace(sws.Spec.BaseBranch)
					if base == "" {
						base = branch
					}
					pr, prErr := code.FindOrCreatePullRequest(ctx, id, targetBranch, base, pub.CommitSHA, "Railgrid sync: "+sws.Name, "Automated changes published from SourceWorkspace `"+sws.Name+"`.")
					if prErr != nil {
						log.Info("PullRequest creation failed; retrying", "err", prErr)
						return ctrl.Result{RequeueAfter: retryRequeueDelay}, r.recordSyncError(ctx, c, &sws, attached, headSHA, upstreamSHA, now, prErr)
					}
					prRef = fmt.Sprintf("#%d", pr.Number)
					prURL = pr.URL
				} else {
					upstreamSHA = pub.CommitSHA
				}
			}
		}
		// Refresh dirty list after commit.
		if refreshed, rerr := r.Git.Status(ctx, scope); rerr == nil {
			st = refreshed
		}
	}

	var newRev int64
	err = r.updateStatus(ctx, c, &sws, func(s *appsv1alpha1.SourceWorkspaceStatus) {
		s.AttachedProjects = attached
		s.Phase = appsv1alpha1.SourceWorkspacePhaseReady
		s.HeadCommitSHA = headSHA
		s.UpstreamCommitSHA = upstreamSHA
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
		if equality.Semantic.DeepEqual(*before, current.Status) {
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
	if len(message) > 1024 {
		message = message[:1024]
	}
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
