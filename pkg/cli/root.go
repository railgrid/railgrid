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

package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/railgrid/railgrid/pkg/version"
)

// KubeTarget is something inside a workspace kubectl can be pointed into: a
// Kubernetes API an add-on serves there, like the cluster behind an edge.
type KubeTarget struct {
	// Name is what the user calls it.
	Name string
	// Kind says what it is, for listings: "Kubernetes edge".
	Kind string
	// Status is its state in a word, for listings.
	Status string
	// Path is where its API is served, below the workspace's cluster:
	// apis/<group>/<version>/<resource>/<name>/<verb>.
	Path string
}

// Options is what the add-ons built into the command line bring to it.
type Options struct {
	// Commands are the add-ons' own commands.
	Commands []func(*Session) *cobra.Command
	// KubeTargets lists what kubectl can be pointed into in a workspace.
	// An add-on that is not bound there has nothing to list.
	KubeTargets []func(ctx context.Context, workspace *Workspace) ([]KubeTarget, error)
}

// NewRoot builds the railgrid command.
func NewRoot(opts Options) *cobra.Command {
	session := &Session{}
	root := &cobra.Command{
		Use:   "railgrid",
		Short: "Sign in to railgrid and reach your workspaces and edges",
		Long: `railgrid signs you in and chooses what kubectl and the commands below talk to.

  railgrid login --server https://railgrid.example.com
  railgrid use                 your workspaces, and what is in the current one
  railgrid use <workspace>     switch workspace
  kubectl get ...              the workspace, as you

The session is kept in your kubeconfig, as the context "railgrid".`,
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&session.Kubeconfig, "kubeconfig", "", "kubeconfig file to use (default: $KUBECONFIG, else ~/.kube/config)")
	root.AddCommand(newLoginCommand(session), newUseCommand(session, opts), newGetTokenCommand(), newSkillsCommand())
	for _, command := range opts.Commands {
		root.AddCommand(command(session))
	}
	return root
}
