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
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/duration"

	railgridcli "github.com/railgrid/railgrid/pkg/cli"
)

func newEdgesCommand(session *railgridcli.Session) *cobra.Command {
	return &cobra.Command{
		Use:     "edges",
		Aliases: []string{"edge"},
		Short:   "List the edges of the current workspace",
		Long: `List the Kubernetes clusters, Linux servers and Macs connected to the
current workspace.

  railgrid use <name>      point kubectl into a Kubernetes edge
  railgrid ssh <name>      open a shell on a Linux or Mac edge`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, err := session.Workspace()
			if err != nil {
				return err
			}
			edges, err := list(cmd.Context(), ws, kinds...)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(edges) == 0 {
				_, _ = fmt.Fprintln(out, "This workspace has no edges yet. Connect one in the console, under Edges.")
				return nil
			}
			table := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			_, _ = fmt.Fprintln(table, "NAME\tTYPE\tSTATUS\tHOSTNAME\tAGENT\tAGE")
			for _, e := range edges {
				_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", e.name, e.kind.label, e.status,
					orDash(e.hostname), orDash(e.agent), duration.HumanDuration(time.Since(e.created.Time)))
			}
			return table.Flush()
		},
	}
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
