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
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/client/clientset/versioned"
)

// pathTenancy is railgrid's tenancy service: the organizations and
// workspaces of whoever asks.
const pathTenancy = "/services/tenancy"

var workspacesResource = tenancyv1alpha1.SchemeGroupVersion.WithResource("workspaces")

func newUseCommand(session *Session, opts Options) *cobra.Command {
	var workspaceFlag, edgeFlag, listFlag bool
	cmd := &cobra.Command{
		Use:   "use [name]",
		Short: "Show or choose what kubectl talks to: a workspace, or an edge inside it",
		Long: `Without a name, choose from your workspaces and what is inside the current
one: arrows to move, type to filter, enter to choose. When nobody is at a
terminal, or with --list, they are printed instead.

With a name, point kubectl at it:

  railgrid use team-a            another workspace (also: <organization>/<workspace>, or its ID)
  railgrid use prod-eu-1         a Kubernetes edge of the current workspace: kubectl
                                 then talks to the cluster behind it
  railgrid use --workspace       back from an edge to the workspace it is in

Pointing kubectl into an edge does not leave the workspace. railgrid's own
commands keep talking to the workspace, "kubectl --context railgrid" still
reaches it, and the edge has a context of its own, "railgrid-edge".

A name that is both a workspace and an edge means the workspace; say which
with --workspace or --edge.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if workspaceFlag && edgeFlag {
				return errors.New("--workspace and --edge are one or the other")
			}
			ws, err := session.Workspace()
			if err != nil {
				return err
			}
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			switch {
			case len(args) == 0 && workspaceFlag:
				if err := session.UseWorkspaceContext(); err != nil {
					return err
				}
				_, _ = fmt.Fprintln(out, "kubectl now talks to the workspace.")
				return nil
			case len(args) == 0 && edgeFlag:
				return errors.New("--edge needs the edge's name")
			case len(args) == 0 && (listFlag || !interactive()):
				return show(ctx, out, ws, opts)
			case len(args) == 0:
				return choose(ctx, out, session, ws, opts)
			}
			return use(ctx, out, session, ws, opts, args[0], workspaceFlag, edgeFlag)
		},
	}
	cmd.Flags().BoolVarP(&workspaceFlag, "workspace", "w", false, "the name is a workspace; without a name, point kubectl back at the current workspace")
	cmd.Flags().BoolVarP(&edgeFlag, "edge", "e", false, "the name is an edge of the current workspace")
	cmd.Flags().BoolVarP(&listFlag, "list", "l", false, "print your workspaces and what is inside the current one, without choosing")
	return cmd
}

// workspaceRow is one workspace the user can be in.
type workspaceRow struct {
	orgName, name string
	id, cluster   string
}

// workspaces lists the team workspaces of every organization the user is in.
// A workspace still being made has no cluster yet and cannot be used.
func workspaces(ctx context.Context, ws *Workspace) ([]workspaceRow, error) {
	tenancy, err := versioned.NewForConfig(ws.At(pathTenancy))
	if err != nil {
		return nil, err
	}
	orgs, err := tenancy.TenantsV1alpha1().Organizations().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing your organizations: %w", err)
	}
	var rows []workspaceRow
	for _, org := range orgs.Items {
		client, err := dynamic.NewForConfig(ws.At(pathTenancy + clustersSegment + org.Name))
		if err != nil {
			return nil, err
		}
		list, err := client.Resource(workspacesResource).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("listing the workspaces of %s: %w", org.Spec.DisplayName, err)
		}
		for _, item := range list.Items {
			if kind, _, _ := unstructured.NestedString(item.Object, "spec", "type"); kind == tenancyv1alpha1.WorkspaceTypeAddon {
				// An add-on's own workspace is its authors' workbench, not
				// somewhere work is done with kubectl day to day.
				continue
			}
			row := workspaceRow{orgName: org.Spec.DisplayName, id: item.GetName()}
			row.name, _, _ = unstructured.NestedString(item.Object, "spec", "displayName")
			row.cluster, _, _ = unstructured.NestedString(item.Object, "status", "clusterName")
			if row.name == "" {
				row.name = row.id
			}
			if row.orgName == "" {
				row.orgName = org.Name
			}
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].orgName != rows[j].orgName {
			return rows[i].orgName < rows[j].orgName
		}
		return rows[i].name < rows[j].name
	})
	return rows, nil
}

// kubeTargets lists what kubectl can be pointed into in the workspace.
func kubeTargets(ctx context.Context, ws *Workspace, opts Options) ([]KubeTarget, error) {
	if ws.Cluster == "" {
		return nil, nil
	}
	var targets []KubeTarget
	for _, list := range opts.KubeTargets {
		found, err := list(ctx, ws)
		if err != nil {
			return nil, err
		}
		targets = append(targets, found...)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Name < targets[j].Name })
	return targets, nil
}

// show prints where the session is and where it could go.
func show(ctx context.Context, out io.Writer, ws *Workspace, opts Options) error {
	rows, err := workspaces(ctx, ws)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(table, "\tORGANIZATION\tWORKSPACE\tID")
	for _, row := range rows {
		mark, id := "", row.id
		if row.cluster != "" && row.cluster == ws.Cluster {
			mark = "*"
		}
		if row.cluster == "" {
			id += "  (still being made)"
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", mark, row.orgName, row.name, id)
	}
	_ = table.Flush()
	if ws.Cluster == "" {
		_, _ = fmt.Fprintln(out, "\nNo workspace is selected. Pick one: railgrid use <workspace>")
		return nil
	}

	targets, err := kubeTargets(ctx, ws, opts)
	if err != nil {
		// The workspaces are still worth showing.
		_, _ = fmt.Fprintf(out, "\nCould not list what is inside this workspace: %v\n", err)
	} else if len(targets) > 0 {
		_, _ = fmt.Fprintln(out, "\nInside this workspace:")
		table = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		_, _ = fmt.Fprintln(table, "\tNAME\tKIND\tSTATUS")
		for _, target := range targets {
			mark := ""
			if target.Name == ws.Target {
				mark = "*"
			}
			_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", mark, target.Name, target.Kind, target.Status)
		}
		_ = table.Flush()
	}

	if ws.Target != "" {
		_, _ = fmt.Fprintf(out, "\nkubectl talks to %s, inside the workspace. Back to the workspace: railgrid use --workspace\n", ws.Target)
	} else {
		_, _ = fmt.Fprintln(out, "\nkubectl talks to the workspace. Switch: railgrid use <name>")
	}
	return nil
}

// use points kubectl at the workspace or the target called name.
func use(ctx context.Context, out io.Writer, session *Session, ws *Workspace, opts Options, name string, onlyWorkspace, onlyTarget bool) error {
	if !onlyTarget {
		rows, err := workspaces(ctx, ws)
		if err != nil {
			return err
		}
		var matches []workspaceRow
		for _, row := range rows {
			if name == row.id || name == row.cluster || strings.EqualFold(name, row.name) || strings.EqualFold(name, row.orgName+"/"+row.name) {
				matches = append(matches, row)
			}
		}
		switch {
		case len(matches) > 1:
			var candidates []string
			for _, row := range matches {
				candidates = append(candidates, fmt.Sprintf("  %s/%s  (%s)", row.orgName, row.name, row.id))
			}
			return fmt.Errorf("%q is more than one workspace; use its ID:\n%s", name, strings.Join(candidates, "\n"))
		case len(matches) == 1 && matches[0].cluster == "":
			return fmt.Errorf("workspace %s/%s is still being made; try again in a moment", matches[0].orgName, matches[0].name)
		case len(matches) == 1:
			return useWorkspace(out, session, matches[0])
		case onlyWorkspace:
			return fmt.Errorf("you have no workspace called %q: 'railgrid use' lists yours", name)
		}
	}

	targets, err := kubeTargets(ctx, ws, opts)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if target.Name != name {
			continue
		}
		return useTarget(out, session, target)
	}
	if onlyTarget {
		return fmt.Errorf("the current workspace has no edge called %q: 'railgrid use' lists what it has", name)
	}
	return fmt.Errorf("%q is neither one of your workspaces nor something inside the current one: 'railgrid use' lists both", name)
}

func useWorkspace(out io.Writer, session *Session, row workspaceRow) error {
	if err := session.UseWorkspace(row.cluster); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "kubectl now talks to workspace %s/%s.\n", row.orgName, row.name)
	return nil
}

func useTarget(out io.Writer, session *Session, target KubeTarget) error {
	if err := session.UseTarget(target.Path); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "kubectl now talks to %s (%s), as context %q.\n", target.Name, target.Kind, TargetContext)
	_, _ = fmt.Fprintf(out, "The workspace is still there: 'kubectl --context %s', or 'railgrid use --workspace' to point kubectl back.\n", WorkspaceContext)
	return nil
}

// choose lets the user pick where kubectl points: one of their workspaces,
// or something inside the current one, listed under it.
func choose(ctx context.Context, out io.Writer, session *Session, ws *Workspace, opts Options) error {
	rows, err := workspaces(ctx, ws)
	if err != nil {
		return err
	}
	targets, err := kubeTargets(ctx, ws, opts)
	if err != nil {
		// The workspaces can still be chosen from.
		_, _ = fmt.Fprintf(out, "Could not list what is inside this workspace: %v\n", err)
	}

	var choices []choice
	var apply []func() error
	for _, row := range rows {
		here := row.cluster != "" && row.cluster == ws.Cluster
		detail := "workspace"
		if row.cluster == "" {
			detail = "workspace · still being made"
		}
		choices = append(choices, choice{title: row.orgName + " / " + row.name, detail: detail, current: here && ws.Target == ""})
		apply = append(apply, func() error {
			switch {
			case row.cluster == "":
				return fmt.Errorf("workspace %s/%s is still being made; try again in a moment", row.orgName, row.name)
			case here:
				// Already in it: only kubectl may be elsewhere, inside it.
				if err := session.UseWorkspaceContext(); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(out, "kubectl now talks to workspace %s/%s.\n", row.orgName, row.name)
				return nil
			}
			return useWorkspace(out, session, row)
		})
		if !here {
			continue
		}
		for _, target := range targets {
			choices = append(choices, choice{title: target.Name, indent: true, detail: target.Kind + " · " + target.Status, current: target.Name == ws.Target})
			apply = append(apply, func() error { return useTarget(out, session, target) })
		}
	}
	if len(choices) == 0 {
		_, _ = fmt.Fprintln(out, "You have no workspaces yet.")
		return nil
	}
	chosen, err := pick("Point kubectl at", choices)
	if errors.Is(err, errCancelled) {
		return nil
	}
	if err != nil {
		return err
	}
	return apply[chosen]()
}
