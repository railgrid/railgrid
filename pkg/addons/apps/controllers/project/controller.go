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

// Package project reconciles Projects, in every workspace that bound the
// add-on, as the add-on, through its export's virtual workspace:
//
//   - every providerResource binding of every environment is an Instance of
//     the infrastructure add-on the project owns: created when missing,
//     brought back to the binding's values on drift, deleted with the
//     project (teardown.go), and its state mirrored into
//     status.environments;
//   - the Repository the project names is a code Repository it creates
//     (unless it adopted one) and releases, or deletes, with the project
//     (repository.go);
//   - a production Instance's registry credential is handed to
//     infrastructure and renewed before it expires (pullcredential.go);
//   - an add-on project's production Instance is given the kubeconfig the
//     hub writes for its production add-on, once it has (addon.go);
//   - the working copy's uncommitted paths are committed to the Repository,
//     and the commit followed to settlement (commit.go).
//
// Instances and Repositories are kinds of other add-ons that the export
// claims. kcp serves them in the add-on's virtual workspace for every
// workspace that accepted the claim, which binding the add-on does, so they
// are read, written and watched on the same client as the Project. A change
// to one wakes the project it belongs to; nothing is polled. The only clock
// is the registry credential's expiry, a system outside kcp.
//
// What a binding's object looks like and how its status is read is
// utils/bindings, shared with the verbs that write bindings.
package project

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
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
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/util/metering"
)

// InstanceGVK is the infrastructure add-on's Instance: what a binding's
// object is, and what the reconciler watches.
var InstanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}

// convergeAttempts bounds how often an Instance is read and written again
// after a conflict in one pass: the serving add-on stamping a computed value
// between the read and the write is absorbed; anything more is the
// controller's backoff's.
const convergeAttempts = 2

// seedBound bounds the seeding of a pass (a scaffold fetch, a repository
// checkout): one that does not finish is retried with backoff.
const seedBound = 2 * time.Minute

// Reconciler converges the Instances, the Repository, the pull credentials
// and the working copy's commits of every Project.
type Reconciler struct {
	// Files is the projects' working copies. Nil commits nothing and leaves
	// the working copy of a deleted project in place.
	Files *appsworkspace.FileStore
	// History resolves path-scoped git commit history for builds when
	// SourceWorkspaceOwnsPublishing is enabled.
	History appsworkspace.HistoryReader
	// APIReader provides uncached List reads before destructive teardown deletes.
	// Nil falls back to the cluster's GetAPIReader() (when available) or client.
	APIReader client.Reader
	// SourceWorkspaceOwnsPublishing disables the legacy RepositoryCommit loop
	// for Projects referencing a SourceWorkspace CR so the SourceWorkspace
	// controller is the single git publisher (preserving SyncConflict and PR mode).
	SourceWorkspaceOwnsPublishing bool
	// Store is what the add-on keeps outside kcp; a deleted project's rows
	// are deleted with it. Nil deletes none.
	Store store.Store
	// Tokens mints the actions token a project with an approved action
	// hands its development sandbox (actionstoken.go). Nil hands none.
	Tokens Minter
	// ActionsExternalURL is where the application reaches kcp
	// (RAILGRID_ACTIONS_EXTERNAL_URL): its actions' address is told the
	// development sandbox. Empty tells none.
	ActionsExternalURL string
	// ActionsCABundle is the PEM bundle the application trusts kcp's
	// certificate with at that address (integrations.CABundle); empty adds
	// none to the system roots.
	ActionsCABundle string
	// Now is the clock the token is renewed by; nil is time.Now.
	Now func() time.Time
	// Fetch fetches a Template's scaffold a new project is seeded with
	// (seed.go); nil is scaffold.Fetch.
	Fetch seed.Fetch
	// Checkout reads an imported Repository's tree; nil calls the code
	// add-on's checkout verb as the add-on (utils/codecommit).
	Checkout func(ctx context.Context, req codecommit.CheckoutRequest) (codecommit.Checkout, error)

	// SkipInfraWatch and SkipCodeWatch omit watches on optional add-on kinds
	// (infrastructure.railgrid.ai / code.railgrid.ai) when those add-ons are
	// not installed on the platform.
	SkipInfraWatch bool
	SkipCodeWatch  bool

	clusters virtualworkspace.Clusters

	// skipNotices is the last notice of files left uncommitted, per
	// project, so an unchanged one is logged once.
	noticeMu    sync.Mutex
	skipNotices map[string]string
}

// SetupWithManager registers the reconciler: a Project, and the Instances,
// Repositories, RepositoryCommits, RepositoryBuildStatuses, pull
// credentials and AddonRequests that belong to one, wake it.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(InstanceGVK)
	repository := &unstructured.Unstructured{}
	repository.SetGroupVersionKind(bindings.RepositoryGVK)
	commit := &unstructured.Unstructured{}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	build := &unstructured.Unstructured{}
	build.SetGroupVersionKind(repositoryBuildStatusGVK)
	secret := &unstructured.Unstructured{}
	secret.SetGroupVersionKind(secretGVK)
	addonRequest := &unstructured.Unstructured{}
	addonRequest.SetGroupVersionKind(addonRequestGVK)
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-project").
		// 8 projects are reconciled at once: a slow scaffold fetch or checkout holds one worker, never all.
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: 8}).
		For(&appsv1alpha1.Project{}).
		// Fan out SourceWorkspace status/conflict changes to every attached Project.
		Watches(&appsv1alpha1.SourceWorkspace{}, projectsOfSourceWorkspace, mcbuilder.WithPredicates(sourceWorkspaceForProjectPredicate())).
		// A project's AddonRequests, labelled for it: the hub writing the
		// production add-on's kubeconfig is what its production Instance
		// waits for (addon.go). The export claims them read only.
		Watches(addonRequest, mchandler.EnqueueRequestsFromMapFunc(projectOfInstance)).
		// The source Secret of a pull credential (pullcredential.go): one
		// deleted or changed by hand is handed over again at once. The
		// claim shows the add-on only the Secrets labelled for it.
		Watches(secret, mchandler.EnqueueRequestsFromMapFunc(projectOwning))
	if !r.SkipInfraWatch {
		b = b.Watches(instance, mchandler.EnqueueRequestsFromMapFunc(projectOfInstance))
	}
	if !r.SkipCodeWatch {
		b = b.Watches(repository, projectsOfRepository, mcbuilder.WithPredicates(repositoryForProjectPredicate())).
			Watches(commit, projectsOfRepositoryCommit).
			Watches(build, mchandler.EnqueueRequestsFromMapFunc(projectOfInstance))
	}
	return b.Complete(r)
}

func sourceWorkspaceForProjectPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldSW, okOld := e.ObjectOld.(*appsv1alpha1.SourceWorkspace)
			newSW, okNew := e.ObjectNew.(*appsv1alpha1.SourceWorkspace)
			if !okOld || !okNew {
				return true
			}
			if oldSW.Status.Phase != newSW.Status.Phase ||
				oldSW.Status.SourceRevision != newSW.Status.SourceRevision ||
				oldSW.Status.HeadCommitSHA != newSW.Status.HeadCommitSHA ||
				oldSW.Status.UpstreamCommitSHA != newSW.Status.UpstreamCommitSHA ||
				oldSW.Status.PublishedCommitSHA != newSW.Status.PublishedCommitSHA ||
				len(oldSW.Status.UncommittedPaths) != len(newSW.Status.UncommittedPaths) {
				return true
			}
			return !equality.Semantic.DeepEqual(oldSW.Status.Conditions, newSW.Status.Conditions)
		},
	}
}

func repositoryForProjectPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldR, okOld := e.ObjectOld.(*unstructured.Unstructured)
			newR, okNew := e.ObjectNew.(*unstructured.Unstructured)
			if !okOld || !okNew {
				return true
			}
			if repositoryReady(oldR) != repositoryReady(newR) {
				return true
			}
			for _, p := range [][]string{
				{"status", "defaultBranch"},
				{"status", "repoID"},
				{"spec", "connectionRef"},
			} {
				ov, _, _ := unstructured.NestedString(oldR.Object, p...)
				nv, _, _ := unstructured.NestedString(newR.Object, p...)
				if ov != nv {
					return true
				}
			}
			og, _, _ := unstructured.NestedInt64(oldR.Object, "status", "observedGeneration")
			ng, _, _ := unstructured.NestedInt64(newR.Object, "status", "observedGeneration")
			return og != ng
		},
	}
}

// projectOwning is the Project an object names as its owner.
func projectOwning(_ context.Context, obj client.Object) []reconcile.Request {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "Project" && ref.APIVersion == appsv1alpha1.SchemeGroupVersion.String() {
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: ref.Name}}}
		}
	}
	return nil
}

// updateStatus applies mutate to the Project's status as it is now, and
// writes it when that changed anything, under the version read. p becomes
// the Project as written.
func (r *Reconciler) updateStatus(ctx context.Context, c client.Client, p *appsv1alpha1.Project, mutate func(*appsv1alpha1.ProjectStatus)) error {
	for attempt := 1; ; attempt++ {
		current := &appsv1alpha1.Project{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), current); err != nil {
			return client.IgnoreNotFound(err)
		}
		if current.UID != p.UID {
			return nil
		}
		before := current.Status.DeepCopy()
		mutate(&current.Status)
		if equality.Semantic.DeepEqual(*before, current.Status) {
			*p = *current
			return nil
		}
		err := c.Status().Update(ctx, current)
		if err == nil {
			*p = *current
			return nil
		}
		if !apierrors.IsConflict(err) || attempt >= convergeAttempts {
			return err
		}
	}
}

// projectOfInstance is the Project an object is labelled for: an Instance, a
// RepositoryBuildStatus, an AddonRequest.
func projectOfInstance(_ context.Context, obj client.Object) []reconcile.Request {
	if owner := obj.GetLabels()[bindings.ProjectLabel]; owner != "" {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: owner}}}
	}
	return nil
}

// projectsOfRepository fans out Repository events to every Project in the
// workspace referencing that Repository (N:1). Never short-circuits on a
// legacy 1:1 ProjectLabel.
func projectsOfRepository(name multicluster.ClusterName, cl cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	return mchandler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return projectsNaming(ctx, cl, obj.GetName())
	})(name, cl)
}

// projectsOfSourceWorkspace fans out SourceWorkspace events to every Project
// attached to that SourceWorkspace, or whose EffectiveSourceWorkspaceName (or
// UnattachedSourceWorkspaceName when repo-less) matches obj (waking Projects
// waiting in SourceWorkspacePending during migration).
func projectsOfSourceWorkspace(name multicluster.ClusterName, cl cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	return mchandler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		var projects appsv1alpha1.ProjectList
		if err := cl.GetClient().List(ctx, &projects); err != nil {
			klog.FromContext(ctx).Error(err, "listing Projects for SourceWorkspace", "sourceWorkspace", obj.GetName())
			return nil
		}
		sws, _ := obj.(*appsv1alpha1.SourceWorkspace)
		var repo *unstructured.Unstructured
		if sws != nil && strings.TrimSpace(sws.Spec.RepositoryRef) != "" {
			got := &unstructured.Unstructured{}
			got.SetGroupVersionKind(bindings.RepositoryGVK)
			if err := cl.GetClient().Get(ctx, types.NamespacedName{Name: strings.TrimSpace(sws.Spec.RepositoryRef)}, got); err == nil {
				repo = got
			}
		}
		var out []reconcile.Request
		for i := range projects.Items {
			p := &projects.Items[i]
			if strings.TrimSpace(p.Spec.SourceWorkspaceRef) == obj.GetName() {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
				continue
			}
			var effRepo *unstructured.Unstructured
			if repo != nil && p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) == repo.GetName() {
				effRepo = repo
			}
			if bindings.EffectiveSourceWorkspaceName(p, effRepo) == obj.GetName() {
				out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
			}
		}
		return out
	})(name, cl)
}

// projectsOfRepositoryCommit is every Project of the workspace whose
// Repository a RepositoryCommit is of: a commit names its Repository only.
func projectsOfRepositoryCommit(name multicluster.ClusterName, cl cluster.Cluster) handler.TypedEventHandler[client.Object, mcreconcile.Request] {
	return mchandler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok {
			return nil
		}
		ref, _, _ := unstructured.NestedString(u.Object, "spec", "repositoryRef")
		return projectsNaming(ctx, cl, strings.TrimSpace(ref))
	})(name, cl)
}

// projectsNaming is every Project of the workspace whose Repository is ref.
func projectsNaming(ctx context.Context, cl cluster.Cluster, ref string) []reconcile.Request {
	if ref == "" {
		return nil
	}
	var projects appsv1alpha1.ProjectList
	if err := cl.GetClient().List(ctx, &projects); err != nil {
		klog.FromContext(ctx).Error(err, "listing the Projects a Repository may belong to", "repository", ref)
		return nil
	}
	var out []reconcile.Request
	for _, p := range projects.Items {
		if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) == ref {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
		}
	}
	return out
}

// Reconcile brings one Project's objects to its spec and its status to what
// they are.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := klog.FromContext(ctx).WithValues("cluster", req.ClusterName, "project", req.Name)
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()

	var p appsv1alpha1.Project
	if err := c.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	scope := bindings.ResolveProjectScope(ctx, c, string(req.ClusterName), &p)
	// The working copy's ledger is the Project's status, written through
	// the same client.
	ctx = appsworkspace.ContextWithLedger(ctx, projectledger.FromControllerClient(c))
	if !p.DeletionTimestamp.IsZero() {
		apiReader := r.APIReader
		if apiReader == nil {
			apiReader = cl.GetAPIReader()
		}
		return ctrl.Result{}, r.finalizeWithReader(ctx, c, apiReader, scope, &p)
	}
	if err := r.blockPendingRepositoryBindingChange(ctx, scope, &p); err != nil {
		return ctrl.Result{}, fmt.Errorf("check pending commit repository binding: %w", err)
	}

	// The finalizer comes before anything is created, so there is never an
	// object nobody will tear down. Every project has one: even a project
	// with no binding and no repository gets a working copy, stored rows and
	// conversations, whoever created it.
	if !controllerutil.ContainsFinalizer(&p, appsv1alpha1.ProjectFinalizer) {
		controllerutil.AddFinalizer(&p, appsv1alpha1.ProjectFinalizer)
		if err := c.Update(ctx, &p); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	bound := providerBindings(&p)

	// Every binding's Instance, folded per environment. A binding that cannot
	// converge now is reported Pending and retried; it does not hold up the
	// others, or the repository.
	retry := false
	quotaBlocked := false
	var refreshIn time.Duration
	live := make([]appsv1alpha1.ProjectEnvironmentStatus, 0, len(bound))
	actions := r.actionsOverlay(string(req.ClusterName), &p)
	token := &projectToken{minter: r.Tokens, cluster: string(req.ClusterName), project: &p}
	// The production add-on of an add-on project (addon.go): its kubeconfig
	// is what the production Instance waits for.
	addon := observeProductionAddon(ctx, c, &p)
	for _, env := range bound {
		statuses := make([]appsv1alpha1.ProjectProviderBindingStatus, 0, len(env.bindings))
		for _, binding := range env.bindings {
			effective, err := effectiveBinding(&p, env.spec.Name, binding)
			if err == nil {
				effective, err = bindings.WithActions(&p, env.spec.Name, effective, actions)
			}
			if err != nil {
				statuses = append(statuses, bindings.InvalidStatus(binding, err))
				continue
			}
			if addon.status != nil && bindings.IsProduction(env.spec.Name, binding) {
				name := ""
				if binding.ResourceRef != nil {
					name = binding.ResourceRef.Name
				}
				if addon.kubeconfig == "" {
					// The request changing wakes the project once the hub
					// has written the kubeconfig.
					addon.configured(name, false)
					statuses = append(statuses, bindings.StatusOf(binding, nil))
					continue
				}
				if effective, err = withKubeconfig(effective, addon.kubeconfig); err != nil {
					statuses = append(statuses, bindings.InvalidStatus(binding, err))
					continue
				}
			}
			obj, err := ensureInstance(ctx, c, &p, effective, bindings.IsDevelopment(env.spec.Name, binding))
			switch {
			case isMeteringDenial(err):
				quotaBlocked = true
				statuses = append(statuses, bindings.ErrorStatus(binding, reasonQuotaExceeded, err))
				continue
			case kindUnavailable(err):
				statuses = append(statuses, bindings.InvalidStatus(binding, fmt.Errorf("infrastructure add-on is not enabled in this workspace")))
				continue
			case apierrors.IsInvalid(err) || bindings.IsInvalid(err) || isForeign(err):
				// The spec is wrong, not the world: only a spec change (or the
				// foreign object going, which wakes the project) helps.
				statuses = append(statuses, bindings.InvalidStatus(binding, err))
				continue
			case errors.Is(err, errReplacing):
				// The old Instance's deletion wakes the project; the next pass
				// creates the new one.
				log.Info("Development Instance replaced for a new template", "binding", binding.Name)
				statuses = append(statuses, bindings.StatusOf(binding, nil))
				continue
			case err != nil:
				// Most often a conflict with the infrastructure add-on writing
				// the Instance at the same time.
				log.Info("Instance not converged; retrying", "binding", binding.Name, "err", err.Error())
				retry = true
				statuses = append(statuses, bindings.StatusOf(binding, nil))
				continue
			}
			status := bindings.StatusOf(binding, obj)
			if addon.status != nil && bindings.IsProduction(env.spec.Name, binding) {
				addon.configured(obj.GetName(), true)
			}
			pull := ensurePullCredential(ctx, cl, &p, binding, obj)
			if pull.problem != "" {
				log.Info("Pull credential not handed over", "binding", binding.Name, "problem", pull.problem)
				if status.Outputs == nil {
					status.Outputs = map[string]string{}
				}
				status.Outputs[pullCredentialOutput] = pull.problem
			}
			retry = retry || pull.retry
			if pull.refreshIn > 0 && (refreshIn == 0 || pull.refreshIn < refreshIn) {
				refreshIn = pull.refreshIn
			}
			// The actions token, into the development sandbox, on its own
			// clock (actionstoken.go).
			handed := r.ensureActionsToken(ctx, cl, token, actions != nil && bindings.IsDevelopment(env.spec.Name, binding), obj)
			if handed.problem != "" {
				log.Info("Actions token not handed over", "binding", binding.Name, "problem", handed.problem)
			}
			retry = retry || handed.retry
			if handed.refreshIn > 0 && (refreshIn == 0 || handed.refreshIn < refreshIn) {
				refreshIn = handed.refreshIn
			}
			statuses = append(statuses, status)
		}
		live = append(live, bindings.FoldEnvironment(env.spec, statuses))
	}

	// What no binding asks for any more goes: an Instance of a binding
	// removed or renamed, and a pull credential no binding names.
	if keep, ok := bindingObjectNames(&p); ok {
		if err := pruneInstances(ctx, c, &p, keep); err != nil && !kindUnavailable(err) {
			log.Info("Stale Instances not pruned; retrying", "err", err.Error())
			retry = true
		}
	}
	if err := prunePullCredentials(ctx, c, &p); err != nil {
		log.Info("Stale pull credentials not pruned; retrying", "err", err.Error())
		retry = true
	}

	// Status, in one write: the environments, and the generation it saw.
	// UpdatedAt orders the project list, so it follows a spec change by
	// anyone (the console, kubectl, the assistant): kcp bumps the generation
	// on every one.
	before := p.Status.DeepCopy()
	p.Status.Environments = bindings.MergeEnvironmentStatuses(p.Status.Environments, live)
	if addon.status != nil {
		p.Status.ProductionAddon = addon.status
	}
	if p.Status.ObservedGeneration != p.Generation || p.Status.Phase == "" || p.Status.UpdatedAt == nil {
		now := metav1.Now()
		p.Status.ObservedGeneration = p.Generation
		p.Status.UpdatedAt = &now
		p.Status.Phase = appsv1alpha1.ProjectPhaseReady
	}
	if !equality.Semantic.DeepEqual(*before, p.Status) {
		if err := c.Status().Update(ctx, &p); err != nil {
			return ctrl.Result{}, err
		}
	}

	// The Repository: created, or (an import) claimed. A claim that cannot
	// be had is a condition, and the Repository changing wakes the project.
	claimed, err := ensureRepository(ctx, c, &p)
	if err != nil {
		switch {
		case isMeteringDenial(err):
			quotaBlocked = true
			claimed = unclaimed(reasonQuotaExceeded, err.Error())
		case kindUnavailable(err):
			claimed = unclaimed("CodeUnavailable", "The code add-on is not enabled in this workspace")
		default:
			return ctrl.Result{}, fmt.Errorf("repository: %w", err)
		}
	}
	repo, err := projectRepository(ctx, c, &p)
	if err != nil {
		if !kindUnavailable(err) {
			return ctrl.Result{}, fmt.Errorf("repository: %w", err)
		}
		repo = nil
	}

	// Resolve/create the shared (repositoryRef, branch) SourceWorkspace (or
	// unattached local one), enforcing non-overlapping spec.repository.path and
	// migrating any legacy or previous working-tree files before switching ref.
	swsRes, err := r.ensureSourceWorkspace(ctx, c, string(req.ClusterName), &p, repo)
	if err != nil {
		log.Info("SourceWorkspace not converged; retrying", "err", err.Error())
		retry = true
	}
	// Recompute scope after ensureSourceWorkspace so brand-new Projects seed
	// into their shared SourceWorkspace directory instead of the orphan
	// per-Project directory.
	scope = bindings.ResolveProjectScope(ctx, c, string(req.ClusterName), &p)

	// Gate seed() until SourceWorkspace.Status.Phase is Ready (attached) or
	// Unattached (repo-less) — never "", Pending, Conflict, or Error — so
	// cloneShallowLocked (os.RemoveAll) can never wipe a freshly seeded scaffold.
	var seeded seedResult
	swsScopeReady := true
	swRefForSeed := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if r.SourceWorkspaceOwnsPublishing {
		if swsRes.condition != nil && swsRes.condition.Reason == "SourceWorkspacePending" {
			swsScopeReady = false
		} else if swRefForSeed != "" {
			swsScopeReady = false
			if scope.SourceWorkspaceUID != "" {
				var sw appsv1alpha1.SourceWorkspace
				if gerr := c.Get(ctx, types.NamespacedName{Name: swRefForSeed}, &sw); gerr == nil {
					swsScopeReady = sw.Status.Phase == appsv1alpha1.SourceWorkspacePhaseReady ||
						sw.Status.Phase == appsv1alpha1.SourceWorkspacePhaseUnattached
				}
			}
		}
	}
	pathBlocked := swsRes.condition != nil && (swsRes.condition.Reason == "PathOverlap" || swsRes.condition.Reason == "InvalidPath" || swsRes.condition.Reason == "InvalidIncludePath" || swsRes.condition.Reason == "PublishModeConflict")
	if err == nil && swsScopeReady && !pathBlocked {
		seedCtx, cancelSeed := context.WithTimeout(ctx, seedBound)
		seeded, err = r.seed(seedCtx, c, string(req.ClusterName), scope, &p, repo, claimed)
		cancelSeed()
		if err != nil {
			log.Info("Working copy not seeded; retrying", "err", err.Error())
			retry = true
		}
	} else if !swsScopeReady && !pathBlocked {
		retry = true
	}

	// The CI run of the current commit, for promotion.
	build, err := r.reconcileBuildInCluster(ctx, c, string(req.ClusterName), &p)
	if err != nil {
		if !kindUnavailable(err) {
			log.Info("Build status not observed; retrying", "err", err.Error())
			retry = true
		} else {
			build = buildResult{set: true}
		}
	}
	if err := r.updateStatus(ctx, c, &p, func(status *appsv1alpha1.ProjectStatus) {
		claimed.apply(status, p.Generation)
		swsRes.apply(status, p.Generation)
		seeded.apply(status, p.Generation)
		build.apply(status)
	}); err != nil {
		return ctrl.Result{}, err
	}

	// Git in step with the working copy. A failed commit is retried with
	// backoff; it holds nothing else up. Skip committing when path overlaps a
	// sibling Project or repository binding is invalid.
	var commit commitOutcome
	swRef := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if r.SourceWorkspaceOwnsPublishing && swRef != "" {
		// SourceWorkspace controller owns git publishing (direct CAS push,
		// rebase, SyncConflict, and pullRequest mode). Clear stale dirty lists
		// on the Project only once SourceWorkspace confirms a clean, pushed
		// tree at or past Project's SourceRevision.
		var sw appsv1alpha1.SourceWorkspace
		if getErr := c.Get(ctx, types.NamespacedName{Name: swRef}, &sw); getErr == nil &&
			sw.Status.Phase == appsv1alpha1.SourceWorkspacePhaseReady &&
			len(sw.Status.UncommittedPaths) == 0 &&
			p.Status.Workspace != nil &&
			sw.Status.SourceRevision >= p.Status.Workspace.SourceRevision &&
			sourceWorkspacePublished(&sw) &&
			(len(p.Status.Workspace.UncommittedPaths) > 0 || len(p.Status.Workspace.SourceDeletions) > 0 || len(p.Status.Workspace.SourcePathAttributions) > 0 || p.Status.Workspace.PendingCommit != nil) {
			_ = r.updateStatus(ctx, c, &p, func(status *appsv1alpha1.ProjectStatus) {
				if status.Workspace == nil {
					return
				}
				// Re-check against fresh status.Workspace.SourceRevision inside
				// the mutate callback to avoid TOCTOU-wiping newer mutations.
				if sw.Status.SourceRevision < status.Workspace.SourceRevision {
					return
				}
				status.Workspace.UncommittedPaths = nil
				status.Workspace.SourcePathAttributions = nil
				status.Workspace.PendingCommit = nil
				hasDevTemplate := p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != ""
				if hasDevTemplate {
					var checkpointRev int64
					if status.Workspace.LastPreviewCheckpoint != nil {
						checkpointRev = status.Workspace.LastPreviewCheckpoint.SourceRevision
					}
					var keep []appsv1alpha1.ProjectSourceDeletion
					for _, del := range status.Workspace.SourceDeletions {
						if del.SourceRevision > checkpointRev {
							keep = append(keep, del)
						}
					}
					status.Workspace.SourceDeletions = keep
				} else {
					status.Workspace.SourceDeletions = nil
				}
			})
		}
	} else if claimed.ok() && !pathBlocked {
		commit, err = r.commitWorkspace(ctx, c, scope, &p, repo)
		if err != nil {
			log.Info("Working copy not committed; retrying", "err", err.Error())
			commit.retry = true
		}
	}

	// What is still pending arrives as an event: an Instance, a Repository
	// or a RepositoryCommit changing, or a write to the working copy (the
	// Project's status), wakes this project. Only what this pass could not
	// finish is requeued, with the controller's backoff; the credential is
	// renewed on its own clock, and a failed commit retried after its
	// cooldown.
	if retry || commit.retry {
		return ctrl.Result{}, errRetry
	}
	if quotaBlocked && (refreshIn == 0 || quotaRetryInterval < refreshIn) {
		refreshIn = quotaRetryInterval
	}
	requeueAfter := commit.retryAfter
	for _, after := range []time.Duration{refreshIn, build.pollIn} {
		if after > 0 && (requeueAfter == 0 || after < requeueAfter) {
			requeueAfter = after
		}
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

const (
	reasonQuotaExceeded = "QuotaExceeded"
	// quotaRetryInterval slowly re-checks a Project blocked by a metering
	// plan limit so it recovers automatically once quota frees up or the plan
	// upgrades, without hammering kcp.
	quotaRetryInterval = 2 * time.Minute
)

// isMeteringDenial reports whether err is a 403 Forbidden from the metering
// admission webhook refusing a create over a plan limit, rather than an RBAC
// denial for an unbound add-on kind.
func isMeteringDenial(err error) bool {
	if !apierrors.IsForbidden(err) {
		return false
	}
	return metering.IsQuotaDenial(err.Error())
}

// kindUnavailable reports whether an error indicates an optional add-on's kind
// is not served or accessible in the workspace (e.g. infrastructure or code
// is not bound there). Metering admission denials are 403s on bound kinds, so
// they are never treated as unavailable.
func kindUnavailable(err error) bool {
	if apierrors.IsForbidden(err) {
		msg := err.Error()
		if strings.Contains(msg, metering.WebhookName) || metering.IsQuotaDenial(msg) {
			return false
		}
		return true
	}
	return apimeta.IsNoMatchError(err)
}

// projectRepository is the project's Repository, or nil when it names none
// or it is not there yet.
func projectRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) (*unstructured.Unstructured, error) {
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) == "" {
		return nil, nil
	}
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	err := c.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(p.Spec.Repository.RepositoryRef)}, repo)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return repo, nil
}

// repositoryReady is a Repository whose Ready condition is True.
func repositoryReady(repo *unstructured.Unstructured) bool {
	status, ok := bindings.ConditionStatus(repo, "Ready")
	return repo != nil && ok && strings.EqualFold(status, "True")
}

// sourceWorkspacePublished reports whether sw's local HEAD matches the remote
// published tip for its publish mode (PublishedCommitSHA in pullRequest mode,
// UpstreamCommitSHA in direct mode).
func sourceWorkspacePublished(sw *appsv1alpha1.SourceWorkspace) bool {
	if sw == nil || sw.Status.HeadCommitSHA == "" {
		return false
	}
	if strings.TrimSpace(sw.Spec.PublishMode) == appsv1alpha1.SourcePublishModePullRequest {
		return sw.Status.PublishedCommitSHA != "" && sw.Status.HeadCommitSHA == sw.Status.PublishedCommitSHA
	}
	return sw.Status.UpstreamCommitSHA != "" && sw.Status.HeadCommitSHA == sw.Status.UpstreamCommitSHA
}

// errRetry hands a pass that could not finish to the controller's backoff.
var errRetry = errors.New("some of the project's objects did not converge; retrying")

// effectiveBinding is a binding as its object is asked for: the development
// sandbox's carries the preview policy, production's the publishing policy
// once one is set, and the add-on's own bindings carry the project's sign-in
// settings. A Template without the access input drops it (ensureInstance).
func effectiveBinding(p *appsv1alpha1.Project, environment string, binding appsv1alpha1.ProjectProviderBindingSpec) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	var err error
	if bindings.IsDevelopment(environment, binding) {
		if binding, err = bindings.WithAccess(binding, bindings.PreviewAccess(p)); err != nil {
			return binding, err
		}
	}
	if access, ok := bindings.PublishingAccess(p); ok && bindings.IsProduction(environment, binding) {
		if binding, err = bindings.WithAccess(binding, access); err != nil {
			return binding, err
		}
	}
	return bindings.WithAuthentication(p, environment, binding)
}

// ensureInstance creates a binding's Instance, or brings the one there to
// the binding: its values over the ones the infrastructure add-on computed,
// its labels and its owner.
//
// An object of the binding's name that is not this project's (foreignError)
// is never adopted. The development Instance of another Template than the
// project's is deleted (errReplacing), and the next pass creates the new
// one: infrastructure does not change an Instance's Template in place.
// Production keeps the Template it was promoted with until it is promoted
// again.
func ensureInstance(ctx context.Context, c client.Client, p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec, development bool) (*unstructured.Unstructured, error) {
	want, _, err := bindings.Desired(p, binding)
	if err != nil {
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		// A fresh read every time: the infrastructure add-on stamps values
		// between a read and a write, and a stale object would erase them.
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(want.GroupVersionKind())
		err := c.Get(ctx, types.NamespacedName{Name: want.GetName()}, got)
		if apierrors.IsNotFound(err) {
			created := want.DeepCopy()
			err = c.Create(ctx, created)
			if err == nil {
				return created, nil
			}
			if apierrors.IsAlreadyExists(err) && attempt < convergeAttempts {
				continue
			}
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		if !ownedBy(got, p) {
			return nil, &foreignError{kind: got.GetKind(), name: got.GetName()}
		}
		observedTemplate, _, _ := unstructured.NestedString(got.Object, "spec", "template")
		wantTemplate, _, _ := unstructured.NestedString(want.Object, "spec", "template")
		if development && observedTemplate != "" && observedTemplate != wantTemplate {
			if got.GetDeletionTimestamp() == nil {
				if err := deleteObject(ctx, c, got); err != nil {
					return nil, err
				}
			}
			return nil, errReplacing
		}

		next := got.DeepCopy()
		observed, _, _ := unstructured.NestedMap(got.Object, "spec", "values")
		desired, _, _ := unstructured.NestedMap(want.Object, "spec", "values")
		bindings.DropUnsupportedAccess(observed, desired)
		bindings.ClearStaleActions(observed, desired)
		template, _, _ := unstructured.NestedString(got.Object, "spec", "template")
		if template == "" {
			template, _, _ = unstructured.NestedString(want.Object, "spec", "template")
		}
		spec := map[string]any{"template": template, "values": bindings.MergeValues(observed, desired)}
		// The pull-secret reference is the hand-over's to write: kept while
		// the binding asks for a credential, dropped when it no longer does,
		// so the Instance never names a Secret nobody keeps.
		if ref := binding.ImagePullSecretRef; ref != nil && strings.TrimSpace(ref.Name) != "" {
			if observedRef, found, _ := unstructured.NestedMap(got.Object, "spec", "imagePullSecretRef"); found {
				spec["imagePullSecretRef"] = observedRef
			}
		}
		next.Object["spec"] = spec
		labels := next.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[bindings.ProjectLabel] = p.Name
		next.SetLabels(labels)
		next.SetOwnerReferences(want.GetOwnerReferences())
		if equality.Semantic.DeepEqual(got.Object["spec"], next.Object["spec"]) &&
			equality.Semantic.DeepEqual(got.GetLabels(), next.GetLabels()) &&
			equality.Semantic.DeepEqual(got.GetOwnerReferences(), next.GetOwnerReferences()) {
			return got, nil
		}
		err = c.Update(ctx, next)
		if err == nil {
			return next, nil
		}
		if !apierrors.IsConflict(err) || attempt >= convergeAttempts {
			return nil, err
		}
	}
}

// boundEnv is an environment and its providerResource bindings.
type boundEnv struct {
	spec     appsv1alpha1.ProjectEnvironmentSpec
	bindings []appsv1alpha1.ProjectProviderBindingSpec
}

// providerBindings are the bindings whose objects the project owns, in every
// environment: development and production alike. Promotion appends the
// production binding to the spec, and converging it here is what provisions
// production.
func providerBindings(p *appsv1alpha1.Project) []boundEnv {
	var out []boundEnv
	for _, env := range p.Spec.Environments {
		var owned []appsv1alpha1.ProjectProviderBindingSpec
		for _, binding := range env.Bindings {
			if binding.Kind == appsv1alpha1.ProjectBindingKindProviderResource && binding.ResourceRef != nil {
				owned = append(owned, binding)
			}
		}
		if len(owned) > 0 {
			out = append(out, boundEnv{spec: env, bindings: owned})
		}
	}
	return out
}
