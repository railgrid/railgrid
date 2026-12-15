// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package operators runs the add-on's reconcilers: the Template controller
// on the add-on's own workspace, where the catalog lives, and the Instance
// controller across every workspace that bound the export, which turns an
// Instance into the runtime objects that run it on the kro runtime cluster.
package operators

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators/instance"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators/secretgen"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators/template"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/stub"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/networkpolicy"
	infrascheme "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on. The Instance reconciler owns state on the runtime cluster, so a
// rolling update must never run two.
const leaseName = "infrastructure-controllers"

// CodingSandboxEnabled reports whether the platform's universal coding
// sandbox Template is offered (RAILGRID_CODING_SANDBOX_ENABLED). Off, it is
// neither seeded nor reconciled, even when someone applies it by hand.
func CodingSandboxEnabled() bool {
	enabled, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("RAILGRID_CODING_SANDBOX_ENABLED")))
	return enabled
}

// Start runs the reconcilers under leader election until ctx ends. The
// manager is rebuilt for each term: a stopped controller-runtime manager
// cannot be started again. ready reports, for the length of each term,
// whether the workspaces are actually being watched.
//
// With a kro runtime cluster (KRO_KUBECONFIG, else the pod's own cluster)
// both reconcilers run. Without one only the Template reconciler does, with
// the stub backend: the catalog is published and validated, and Instances
// wait for a runtime to run on.
func Start(ctx context.Context, config *rest.Config, ready *vwhealth.Readiness) error {
	ctrl.SetLogger(klog.NewKlogr())
	logger := klog.Background().WithName("controllers")

	backends := backend.NewRegistry()
	if err := backends.Register(stub.New()); err != nil {
		return fmt.Errorf("register stub backend: %w", err)
	}
	runtimeClient, runtimeConfig, runtimeSource, runtimeErr := RuntimeCluster()
	if runtimeErr == nil {
		if err := backends.Register(krobackend.New(runtimeClient)); err != nil {
			return fmt.Errorf("register kro backend: %w", err)
		}
		logger.Info("kro runtime cluster", "source", runtimeSource)
	} else {
		logger.Info("No kro runtime cluster; Templates reconcile with the stub backend and Instances are not run", "reason", runtimeErr.Error())
	}

	// Ingress isolation of each tenant's runtime namespace (off unless
	// RAILGRID_TENANT_NETWORK_POLICY_ENABLED=true). The exposure Gateway's
	// namespace is always admitted, resolved the way the kro backend resolves
	// ${railgrid.gatewayNamespace}.
	gatewayNamespace := os.Getenv("RAILGRID_GATEWAY_NAMESPACE")
	if gatewayNamespace == "" {
		gatewayNamespace = krobackend.DefaultGatewayNamespace
	}
	netpol, err := networkpolicy.FromEnv(gatewayNamespace)
	// The Gateway kcp reaches add-ons through dials them too.
	if addonNamespace := krobackend.AddonGatewayNamespace(); err == nil && addonNamespace != "" &&
		addonNamespace != netpol.GatewayNamespace && !slices.Contains(netpol.AllowedNamespaces, addonNamespace) {
		netpol.AllowedNamespaces = append(netpol.AllowedNamespaces, addonNamespace)
	}
	if err == nil {
		err = netpol.Validate()
	}
	if err != nil {
		return fmt.Errorf("tenant network policy: %w", err)
	}

	endpointCA, kcpClientCA, err := addonEndpointTrust()
	if err != nil {
		return err
	}

	instanceConfig := instance.Config{
		ProviderConfig:       config,
		APIExportName:        infrav1alpha1.APIExportName,
		BaseDomain:           os.Getenv("RAILGRID_APP_BASE_DOMAIN"),
		AddonBaseDomain:      strings.TrimSpace(os.Getenv("RAILGRID_ADDON_BASE_DOMAIN")),
		Runtime:              runtimeClient,
		RuntimeConfig:        runtimeConfig,
		CodingSandboxEnabled: CodingSandboxEnabled(),
		NetworkPolicy:        netpol,
		PrivateAccess:        krobackend.PrivateAccessConfigured(),
		AddonEndpointCA:      endpointCA,
		KCPClientCA:          kcpClientCA,
	}
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			var err error
			if runtimeErr == nil {
				err = run(term, backends, instanceConfig, ready)
			} else {
				err = runTemplates(term, config, backends)
			}
			if err != nil {
				logger.Error(err, "the controller manager exited")
			}
		})
		if err != nil {
			logger.Error(err, "leader election failed; the reconcilers are not running")
		}
	}()
	return nil
}

// run builds the Instance controller's multicluster manager, puts the
// Template controller on its local manager (the add-on workspace) and blocks
// until the term ends.
func run(ctx context.Context, backends *backend.Registry, cfg instance.Config, ready *vwhealth.Readiness) error {
	c, err := instance.New(cfg)
	if err != nil {
		return fmt.Errorf("instance controller: %w", err)
	}
	if ready != nil {
		defer ready.Attach("controllers", c)()
	}
	// The Template controller watches Templates in the add-on workspace and
	// the RGDs the kro backend writes on the runtime cluster, whose cache the
	// Instance controller already runs: one manager, one lease.
	if err := (&template.Reconciler{
		Client:               c.LocalManager().GetClient(),
		Backends:             backends,
		CodingSandboxEnabled: cfg.CodingSandboxEnabled,
		RuntimeCache:         c.RuntimeCache(),
	}).SetupWithManager(c.LocalManager()); err != nil {
		return fmt.Errorf("template controller: %w", err)
	}
	// Template Secrets with generated keys (database passwords, cookie
	// secrets, the development control token) are filled in on the runtime
	// cluster by this controller, not by a Job in each instance's graph.
	if err := secretgen.SetupWithManager(c.LocalManager(), cfg.RuntimeConfig); err != nil {
		return fmt.Errorf("generated secrets controller: %w", err)
	}
	if err := setupUsage(c.Manager(), cfg.ProviderConfig); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	return c.Start(ctx)
}

// runTemplates runs the Template controller alone, on a plain manager over
// the add-on workspace: there is no runtime cluster for Instances to run on.
func runTemplates(ctx context.Context, config *rest.Config, backends *backend.Registry) error {
	skipNameValidation := true
	mgr, err := manager.New(config, manager.Options{
		Scheme:  infrascheme.NewScheme(),
		Metrics: metricsserver.Options{BindAddress: "0"},
		// Controller names register process-wide; the manager of a later
		// term must skip that check.
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
	})
	if err != nil {
		return fmt.Errorf("creating the controller manager: %w", err)
	}
	if err := (&template.Reconciler{
		Client:               mgr.GetClient(),
		Backends:             backends,
		CodingSandboxEnabled: CodingSandboxEnabled(),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("template controller: %w", err)
	}
	return mgr.Start(ctx)
}

// addonEndpointTrust is what an Instance that serves an add-on to kcp is
// given: its serving certificate is issued from the add-on endpoint CA
// (RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE and _KEY_FILE), which kcp must trust
// for add-on endpoints, and it believes kcp by the CA of kcp's client
// certificate, the one this add-on's own server believes kcp by
// (RAILGRID_INFRASTRUCTURE_KCP_CLIENT_CA_FILE). Unset, no such Instance can
// run, and each says so; set but unreadable is an error.
func addonEndpointTrust() (*instance.AddonEndpointCA, []byte, error) {
	certFile := strings.TrimSpace(os.Getenv("RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE"))
	var ca *instance.AddonEndpointCA
	if certFile != "" || keyFile != "" {
		var err error
		if ca, err = instance.LoadAddonEndpointCA(certFile, keyFile); err != nil {
			return nil, nil, err
		}
	}
	var clientCA []byte
	if path := strings.TrimSpace(os.Getenv("RAILGRID_INFRASTRUCTURE_KCP_CLIENT_CA_FILE")); path != "" {
		var err error
		if clientCA, err = os.ReadFile(path); err != nil {
			return nil, nil, fmt.Errorf("the CA of kcp's client certificate: %w", err)
		}
	}
	return ca, clientCA, nil
}

// RuntimeCluster is the kro runtime cluster: KRO_KUBECONFIG, else the cluster
// the pod runs in. Neither is an error, which keeps the Instance controller
// off rather than pointed at the wrong cluster.
func RuntimeCluster() (dynamic.Interface, *rest.Config, string, error) {
	var config *rest.Config
	var source string
	if path := os.Getenv("KRO_KUBECONFIG"); path != "" {
		c, err := clientcmd.BuildConfigFromFlags("", path)
		if err != nil {
			return nil, nil, "", fmt.Errorf("loading KRO_KUBECONFIG: %w", err)
		}
		config, source = c, "KRO_KUBECONFIG="+path
	} else if c, err := rest.InClusterConfig(); err == nil {
		config, source = c, "in-cluster"
	} else {
		return nil, nil, "", fmt.Errorf("KRO_KUBECONFIG is unset and the add-on does not run in a pod")
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, nil, "", fmt.Errorf("runtime dynamic client: %w", err)
	}
	return client, config, source, nil
}
