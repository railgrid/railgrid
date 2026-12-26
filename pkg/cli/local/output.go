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

package local

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// What railgrid local prints, kept apart from the commands it runs: every
// function here takes what was read from the cluster and a writer.

// object is what the output reads of a Platform, a RuntimeCluster or a
// PlatformAddon.
type object struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name       string `json:"name"`
		Generation int64  `json:"generation"`
	} `json:"metadata"`
	Status struct {
		Conditions []metav1.Condition `json:"conditions"`
	} `json:"status"`
}

// parseObjects reads the list `kubectl get -o json` prints.
func parseObjects(data []byte) ([]object, error) {
	var list struct {
		Items []object `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("reading the state of the Platform: %w", err)
	}
	return list.Items, nil
}

// condition is the object's condition of a type as the operator set it for
// the object's current generation. One of an older generation says nothing
// of what was just applied, so it counts as not reported.
func (o *object) condition(conditionType string) *metav1.Condition {
	if o == nil {
		return nil
	}
	c := meta.FindStatusCondition(o.Status.Conditions, conditionType)
	if c == nil || c.ObservedGeneration != o.Metadata.Generation {
		return nil
	}
	return c
}

func findObject(objects []object, kind, name string) *object {
	for i := range objects {
		if objects[i].Kind == kind && (name == "" || objects[i].Metadata.Name == name) {
			return &objects[i]
		}
	}
	return nil
}

// The states of a row.
const (
	stateReady = "ready"
	// stateWaiting: the operator reported what the row waits for.
	stateWaiting = "waiting"
	// statePending: the operator reported nothing for the row yet.
	statePending = "pending"
)

// row is one line of what railgrid is made of: a part of the Platform, the
// runtime cluster, or an add-on.
type row struct {
	name, state string
	// detail is the reason and message of the condition a waiting row is
	// blocked on.
	detail string
}

func rowOf(name string, c *metav1.Condition) row {
	switch {
	case c == nil:
		return row{name: name, state: statePending}
	case c.Status == metav1.ConditionTrue:
		return row{name: name, state: stateReady}
	}
	detail := c.Reason
	// A message may be a Job's or a rollout's, with line breaks.
	if message := strings.Join(strings.Fields(c.Message), " "); message != "" {
		detail += ": " + message
	}
	return row{name: name, state: stateWaiting, detail: detail}
}

// platformParts are the Platform's conditions that get a row each, in the
// order the operator works through them.
var platformParts = []struct{ condition, name string }{
	{operatorv1alpha1.PlatformConditionIdentityReady, "identity"},
	{operatorv1alpha1.PlatformConditionKCPReady, "kcp"},
	{operatorv1alpha1.PlatformConditionDatabaseReady, "database"},
	{operatorv1alpha1.PlatformConditionHubReady, "hub"},
}

// The conditions of a RuntimeCluster and of a PlatformAddon below their
// Ready, in the order the operator works through them: the first that is not
// True is what the row waits for.
var (
	runtimeClusterConditions = []string{
		operatorv1alpha1.RuntimeClusterConditionReachable,
		operatorv1alpha1.RuntimeClusterConditionKroReady,
		operatorv1alpha1.RuntimeClusterConditionGatewayReady,
	}
	addonConditions = []string{
		operatorv1alpha1.PlatformAddonConditionRequirementsReady,
		operatorv1alpha1.PlatformAddonConditionDatabaseReady,
		operatorv1alpha1.PlatformAddonConditionInitialized,
		operatorv1alpha1.PlatformAddonConditionAvailable,
	}
)

// rows are the rows of the objects read from the cluster: the Platform's
// parts, the runtime cluster when there is or has to be one, the add-ons
// named, and after them any other add-on the cluster has.
func rows(objects []object, addons []string, runtimeCluster bool) []row {
	out := platformRows(findObject(objects, "Platform", platformName))
	if cluster := findObject(objects, "RuntimeCluster", ""); cluster != nil || runtimeCluster {
		out = append(out, objectRow("runtime cluster", cluster, runtimeClusterConditions))
	}
	for _, name := range addons {
		out = append(out, objectRow(name, findObject(objects, "PlatformAddon", name), addonConditions))
	}
	for i := range objects {
		if o := &objects[i]; o.Kind == "PlatformAddon" && !slices.Contains(addons, o.Metadata.Name) {
			out = append(out, objectRow(o.Metadata.Name, o, addonConditions))
		}
	}
	return out
}

func platformRows(platform *object) []row {
	out := make([]row, 0, len(platformParts)+1)
	for _, part := range platformParts {
		out = append(out, rowOf(part.name, platform.condition(part.condition)))
	}
	if platform == nil {
		return out
	}
	// A condition without a row of its own (metering) is shown only while
	// it holds the Platform back.
	for i := range platform.Status.Conditions {
		c := platform.condition(platform.Status.Conditions[i].Type)
		if c == nil || c.Type == operatorv1alpha1.ConditionReady || c.Status == metav1.ConditionTrue ||
			slices.ContainsFunc(platformParts, func(p struct{ condition, name string }) bool { return p.condition == c.Type }) {
			continue
		}
		out = append(out, rowOf(strings.ToLower(strings.TrimSuffix(c.Type, "Ready")), c))
	}
	// The Platform is Ready by its own condition, not by its parts'. When
	// it is not and no part says why, the condition itself does (a Platform
	// without a version has no other).
	ready := platform.condition(operatorv1alpha1.ConditionReady)
	if ready != nil && ready.Status == metav1.ConditionTrue {
		return out
	}
	waiting := slices.ContainsFunc(out, func(r row) bool { return r.state == stateWaiting })
	if !waiting && (ready != nil || allReady(out)) {
		out = append(out, rowOf("platform", ready))
	}
	return out
}

// objectRow is the one row of a RuntimeCluster or a PlatformAddon.
func objectRow(name string, o *object, conditions []string) row {
	ready := o.condition(operatorv1alpha1.ConditionReady)
	if ready != nil && ready.Status == metav1.ConditionTrue {
		return row{name: name, state: stateReady}
	}
	for _, conditionType := range conditions {
		if c := o.condition(conditionType); c != nil && c.Status != metav1.ConditionTrue {
			return rowOf(name, c)
		}
	}
	return rowOf(name, ready)
}

func allReady(rows []row) bool {
	return !slices.ContainsFunc(rows, func(r row) bool { return r.state != stateReady })
}

func notReady(rows []row) []row {
	var out []row
	for _, r := range rows {
		if r.state != stateReady {
			out = append(out, r)
		}
	}
	return out
}

func rowNames(rows []row) string {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.name)
	}
	return strings.Join(names, ", ")
}

// rowLines are the rows as lines, their names in one column.
func rowLines(rows []row) []string {
	width := 0
	for _, r := range rows {
		width = max(width, len(r.name))
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, strings.TrimRight(fmt.Sprintf("  %-*s  %-*s  %s", width, r.name, len(stateWaiting), r.state, r.detail), " "))
	}
	return lines
}

func writeRows(w io.Writer, rows []row) {
	for _, line := range rowLines(rows) {
		_, _ = fmt.Fprintln(w, line)
	}
}

// progress shows the rows while local up waits for them. On a terminal it
// is one block, redrawn in place with the time waited so far. Anywhere else
// (a pipe, a CI log) nothing can be redrawn, so a row is written once each
// time its state or the reason of it changes, and never while it is pending.
type progress struct {
	out io.Writer
	// header is the step's line, above the rows.
	header string
	wait   time.Duration
	tty    bool
	// width is the terminal's: a line that wraps would break the redraw.
	width int
	// lines is how many lines the last block drew on a terminal; off one,
	// whether the header was written.
	lines int
	// said is what was last written of each row, off a terminal.
	said map[string]string
	// readyAt is when each row was first seen ready, for --timings.
	readyAt map[string]time.Duration
	order   []string
}

func newProgress(out io.Writer, header string, wait time.Duration) *progress {
	p := &progress{out: out, header: header, wait: wait, tty: isTerminal(out), width: 80,
		said: map[string]string{}, readyAt: map[string]time.Duration{}}
	if f, ok := out.(*os.File); ok && p.tty {
		if width, _, err := term.GetSize(int(f.Fd())); err == nil && width > 0 {
			p.width = width
		}
	}
	return p
}

func (p *progress) show(elapsed time.Duration, rows []row) {
	for _, r := range rows {
		if _, seen := p.readyAt[r.name]; !seen && r.state == stateReady {
			p.readyAt[r.name] = elapsed
			p.order = append(p.order, r.name)
		}
	}
	header := fmt.Sprintf("%s, up to %s", p.header, short(p.wait))
	lines := rowLines(rows)
	if p.tty {
		var b strings.Builder
		if p.lines > 0 {
			fmt.Fprintf(&b, "\x1b[%dA", p.lines)
		}
		block := append([]string{fmt.Sprintf("%s (%s so far)", header, short(elapsed)), ""}, lines...)
		for _, line := range block {
			b.WriteString("\r\x1b[2K" + truncate(line, p.width-1) + "\n")
		}
		// Whatever an earlier, longer block left below.
		b.WriteString("\x1b[J")
		_, _ = io.WriteString(p.out, b.String())
		p.lines = len(block)
		return
	}
	if p.lines == 0 {
		_, _ = fmt.Fprintf(p.out, "%s\n\n", header)
		p.lines = 1
	}
	for i, r := range rows {
		// The reason, not the message: a message may count replicas or
		// attempts, and would write a line for each.
		state := r.state
		if reason, _, _ := strings.Cut(r.detail, ":"); reason != "" {
			state += " " + reason
		}
		if previous, ok := p.said[r.name]; state == previous || (!ok && r.state == statePending) {
			continue
		}
		p.said[r.name] = state
		_, _ = fmt.Fprintln(p.out, lines[i])
	}
}

// timings are when each row became ready, from the start of the wait.
func (p *progress) timings() []timing {
	out := make([]timing, 0, len(p.order))
	for _, name := range p.order {
		out = append(out, timing{name: "  " + name + " ready after", took: p.readyAt[name]})
	}
	return out
}

func truncate(line string, width int) string {
	if r := []rune(line); width > 3 && len(r) > width {
		return string(r[:width-3]) + "..."
	}
	return line
}

// short is d to the second, without the zero units Duration prints (20m0s).
func short(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// writeNotReady says what local up gave up waiting for: each row that is not
// ready, with the whole reason and message of what it waits for.
func writeNotReady(w io.Writer, waited time.Duration, rows []row, kubeconfig string) {
	_, _ = fmt.Fprintf(w, "\nRailgrid did not finish starting within %s. Still starting:\n\n", short(waited))
	writeRows(w, notReady(rows))
	_, _ = fmt.Fprintf(w, "\nIt may only need more time: it keeps starting, and `railgrid local status` shows how far it is.\n")
	_, _ = fmt.Fprintf(w, "To look at the cluster with kubectl:\n\n  %s\n\n", kubeconfig)
}

// access is where a local railgrid is and how it is reached.
type access struct {
	// console is the URL that opens the console, api the API's.
	console, api string
	// kubeconfig is the command that points kubectl at the cluster.
	kubeconfig string
	cluster    string
	// trusted says this computer trusts the local CA; opened that the
	// console was opened in the browser.
	trusted, opened bool
}

// writeAccess writes where Railgrid is, how to sign in, what to do next, and
// while the computer does not trust the local CA, how to make it.
func writeAccess(w io.Writer, a access) {
	open := a.console
	if a.opened {
		open += "   (opened in your browser)"
	}
	cmd := func(c string) string {
		if a.cluster != defaultCluster {
			c += " --name " + a.cluster
		}
		return c
	}
	for _, line := range [][2]string{
		{"Open", open},
		{"Sign in", "automatic, as the local administrator: there is no password"},
		{"", ""},
		{"Status", cmd("railgrid local status")},
		{"Stop", cmd("railgrid local stop") + "   (frees memory, keeps everything)"},
		{"Delete", cmd("railgrid local down")},
	} {
		_, _ = fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("  %-8s  %s", line[0], line[1]), " "))
	}
	_, _ = fmt.Fprintf(w, "\nFor developers:\n  %-8s  %s\n  %-8s  %s\n", "CLI", "railgrid login --server "+a.api, "kubectl", a.kubeconfig)
	if a.trusted {
		return
	}
	_, _ = fmt.Fprintf(w, "\nOne more step: this computer does not trust your local Railgrid yet, so the\n"+
		"browser would warn that the connection is not private. Run this once:\n\n  railgrid local trust\n")
}
