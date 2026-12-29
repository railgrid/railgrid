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

// Package controllers runs the reconcilers of the agents add-on on one
// multicluster manager over the add-on's APIExportEndpointSlice: the manager
// engages every workspace that binds the export, through the export's
// virtual workspace, and each reconciler resolves the workspace's client from
// req.ClusterName. They write status, so they run on the leader only. The
// verbs, the inbound listener, MCP and the pages keep serving on every
// replica.
package controllers

import (
	"context"
	"fmt"

	"github.com/kcp-dev/logicalcluster/v3"
	mcpcache "github.com/kcp-dev/multicluster-provider/pkg/cache"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/agent"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/channel"
	runcontroller "github.com/railgrid/railgrid/pkg/addons/agents/controllers/run"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/schedule"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/trigger"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/webhook"
	"github.com/railgrid/railgrid/pkg/addons/agents/discord"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	agentprojects "github.com/railgrid/railgrid/pkg/addons/agents/projects"
	agentsscheme "github.com/railgrid/railgrid/pkg/addons/agents/scheme"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on.
const leaseName = "agents-controllers"

// IdentityPrefix starts the name of every Agent's ServiceAccount.
const IdentityPrefix = "agent"

// Options is what the reconcilers work with.
type Options struct {
	// Store is the add-on's own.
	Store store.Store
	// Turns is the assistant store.
	Turns assistantstore.Store
	// Engine starts turns; nil leaves Runs Pending.
	Engine engine.Engine
	// PublicURL and Key mint the URLs of Webhooks and Channels.
	PublicURL string
	Key       []byte
	// Ready reports, for each term, whether the workspaces are watched.
	Ready *vwhealth.Readiness
	// Gateway holds the Discord gateway connections of discord Channels
	// (package discord); nil opens none. They are the leader's, and close
	// when its term ends.
	Gateway *discord.Gateway
	// Repositories settles repository runs; nil fails their results.
	Repositories runcontroller.Repositories
	// Purger deletes what a deleted Agent left in the stores (the engine
	// Adapter). Required: an Agent's finalizer waits for it.
	Purger agent.Purger
	// Grants refreshes and revokes the OAuth grants of Channels
	// (channels/oauth.Flow); nil refreshes and revokes none.
	Grants channel.Grants
	// Lister lists objects across every workspace the manager engages (the
	// APIExport provider's): what a store feed that missed notices resyncs
	// from. run sets it; nil resyncs nothing.
	Lister mcpcache.Lister
	// Projects, when non-nil, registers the folded Project and Studio
	// reconcilers on the same controller manager.
	Projects *agentprojects.ControllerOptions
	// VerbInvoker executes addonVerb Schedule fires against kcp using short-lived
	// scoped ServiceAccount tokens. run builds a default KCPVerbInvoker when nil.
	VerbInvoker schedule.VerbInvoker
}

// Start runs the reconcilers under leader election, until ctx ends. The
// manager is rebuilt for each term: a stopped controller-runtime manager
// cannot be started again.
func Start(ctx context.Context, config *rest.Config, opts Options) {
	ctrl.SetLogger(klog.NewKlogr())
	logger := klog.Background().WithName("controllers")
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			if err := run(term, config, opts); err != nil {
				logger.Error(err, "the controller manager exited")
			}
		})
		if err != nil {
			logger.Error(err, "leader election failed; the reconcilers are not running")
		}
	}()
}

// run builds the leader's manager, registers every reconciler on it and
// blocks until the term ends.
func run(ctx context.Context, config *rest.Config, opts Options) error {
	scheme := agentsscheme.NewScheme()
	provider, err := apiexportprovider.New(config, agentsv1alpha1.APIExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating the APIExport provider: %w", err)
	}
	if opts.Ready != nil {
		defer opts.Ready.Attach("controllers", provider)()
	}
	skipNameValidation := true
	mgr, err := mcmanager.New(config, provider, manager.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		// Controller names register process-wide; the manager of a later
		// term must skip that check.
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
	})
	if err != nil {
		return fmt.Errorf("creating the controller manager: %w", err)
	}
	opts.Lister = provider.Lister()
	if opts.VerbInvoker == nil {
		invoker, err := schedule.NewKCPVerbInvoker(mgr, config)
		if err != nil {
			return fmt.Errorf("creating schedule verb invoker: %w", err)
		}
		opts.VerbInvoker = invoker
	}
	if err := Setup(mgr, opts); err != nil {
		return err
	}
	if opts.Projects != nil {
		hasInfra, hasCode, err := agentprojects.Capabilities(ctx, config, agentsv1alpha1.APIExportName)
		if err != nil {
			klog.Background().WithName("controllers").Error(err, "reading agents APIExport capabilities; assuming infra/code watches enabled")
			hasInfra, hasCode = true, true
		}
		projOpts := *opts.Projects
		projOpts.HasInfra = hasInfra
		projOpts.HasCode = hasCode
		if err := agentprojects.SetupControllers(mgr, projOpts); err != nil {
			return fmt.Errorf("projects: %w", err)
		}
	}
	if err := setupUsage(mgr, config); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	if opts.Gateway != nil {
		// The next leader opens its own.
		defer opts.Gateway.CloseAll()
	}
	return mgr.Start(ctx)
}

// Setup registers every reconciler on mgr.
func Setup(mgr mcmanager.Manager, opts Options) error {
	// Every Agent's ServiceAccount, and its role and binding: `use` on what
	// it names.
	if err := workloadidentity.Setup(mgr, workloadidentity.Options{
		Owner: &agentsv1alpha1.Agent{}, AddonName: agentsv1alpha1.Owner, Prefix: IdentityPrefix, Uses: agent.Uses,
	}); err != nil {
		return fmt.Errorf("workload identity: %w", err)
	}
	verbInvoker := opts.VerbInvoker
	if verbInvoker == nil && mgr != nil && mgr.GetLocalManager() != nil && mgr.GetLocalManager().GetConfig() != nil {
		invoker, err := schedule.NewKCPVerbInvoker(mgr, mgr.GetLocalManager().GetConfig())
		if err != nil {
			return fmt.Errorf("creating schedule verb invoker: %w", err)
		}
		verbInvoker = invoker
	}
	for name, setup := range map[string]func(mcmanager.Manager) error{
		"agent":    (&agent.Reconciler{Permissions: workloadidentity.NewIdentities(mgr, IdentityPrefix), Purger: opts.Purger}).SetupWithManager,
		"schedule": (&schedule.Reconciler{Store: opts.Store, VerbInvoker: verbInvoker}).SetupWithManager,
		"webhook": (&webhook.Reconciler{Store: opts.Store, PublicURL: opts.PublicURL, Key: opts.Key,
			Resync: resync(opts.Lister, &agentsv1alpha1.WebhookList{}, func(client.Object) bool { return true })}).SetupWithManager,
		"trigger": (&trigger.Reconciler{Store: opts.Store,
			Resync: resync(opts.Lister, &agentsv1alpha1.TriggerList{}, func(client.Object) bool { return true })}).SetupWithManager,
		"channel": (&channel.Reconciler{PublicURL: opts.PublicURL, Key: opts.Key, Gateway: gatewayOf(opts),
			Sessions: opts.Store, Grants: opts.Grants}).SetupWithManager,
		"run": (&runcontroller.Reconciler{Store: opts.Store, Turns: opts.Turns, Engine: opts.Engine, Repositories: opts.Repositories,
			Resync: resync(opts.Lister, &agentsv1alpha1.RunList{}, runMoving), Key: opts.Key}).SetupWithManager,
	} {
		if err := setup(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}
	return nil
}

// runMoving is a Run a missed turn change could have moved: one that has
// not ended, or is being deleted.
func runMoving(obj client.Object) bool {
	run, ok := obj.(*agentsv1alpha1.Run)
	return ok && (!agentsv1alpha1.RunFinished(run.Status.Phase) || !run.DeletionTimestamp.IsZero())
}

// resync lists, across every engaged workspace, the objects of list's kind
// that keep says are worth reconciling again: what a store feed that missed
// notices enqueues. A nil lister lists nothing.
func resync[L client.ObjectList](lister mcpcache.Lister, list L, keep func(client.Object) bool) func(context.Context) []mcreconcile.Request {
	if lister == nil {
		return nil
	}
	return func(ctx context.Context) []mcreconcile.Request {
		fresh := list.DeepCopyObject().(L)
		// Read in place, not copied: only the ones kept become requests.
		if err := lister.List(ctx, fresh, client.UnsafeDisableDeepCopy); err != nil {
			klog.FromContext(ctx).Error(err, "listing every workspace's objects to catch up on missed notices")
			return nil
		}
		items, err := apimeta.ExtractList(fresh)
		if err != nil {
			return nil
		}
		var out []mcreconcile.Request
		for _, item := range items {
			obj, ok := item.(client.Object)
			if !ok || !keep(obj) {
				continue
			}
			out = append(out, mcreconcile.Request{
				ClusterName: multicluster.ClusterName(logicalcluster.From(obj).String()),
				Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: obj.GetName()}},
			})
		}
		return out
	}
}

// gatewayOf is the Channel reconciler's Gateway: none without one, rather
// than a nil *discord.Gateway in an interface.
func gatewayOf(opts Options) channel.Gateway {
	if opts.Gateway == nil {
		return nil
	}
	return opts.Gateway
}
