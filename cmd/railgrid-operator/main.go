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

// Package main is the entrypoint for the railgrid operator.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/operator"
)

func main() {
	opts := operator.NewOptions()

	cmd := &cobra.Command{
		Use:          "railgrid-operator",
		Short:        "Railgrid operator - installs and runs Railgrid on a Kubernetes cluster",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()

			return operator.Run(ctx, opts)
		},
	}

	cmd.Flags().StringVar(&opts.MetricsListenAddr, "metrics-listen-addr", opts.MetricsListenAddr, "Address of the plain-HTTP Prometheus /metrics listener (controller-runtime reconcile and client metrics, Go runtime); empty disables it")
	cmd.Flags().StringVar(&opts.HealthListenAddr, "health-listen-addr", opts.HealthListenAddr, "Address /healthz and /readyz are served on for the kubelet's probes; empty disables it")
	cmd.Flags().BoolVar(&opts.LeaderElect, "leader-elect", opts.LeaderElect, "Elect a leader among the operator's replicas, so that only one reconciles. Turn it off only to run a single process outside a cluster")
	cmd.Flags().StringVar(&opts.LeaderElectionNamespace, "leader-election-namespace", "", "Namespace of the leader election Lease (default: the namespace the operator's pod runs in)")
	cmd.Flags().StringVar(&opts.DefaultVersion, "default-version", "", "Release a Platform without spec.version runs: the operator's own (the chart passes its appVersion)")
	cmd.Flags().StringVar(&opts.WatchNamespace, "watch-namespace", "", "Reconcile the Platforms, PlatformAddons and RuntimeClusters of this namespace only (default: every namespace)")

	// Add klog flags (provides -v for log verbosity). --kubeconfig comes
	// with them from controller-runtime, for running outside a cluster.
	goFlags := flag.NewFlagSet("", flag.ContinueOnError)
	klog.InitFlags(goFlags)
	if f := flag.CommandLine.Lookup("kubeconfig"); f != nil {
		goFlags.Var(f.Value, f.Name, f.Usage)
	}
	cmd.Flags().AddGoFlagSet(goFlags)

	if err := cmd.Execute(); err != nil {
		klog.Fatal(err)
		os.Exit(1)
	}
}
