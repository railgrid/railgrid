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

package preview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Playwright MCP exposes the page as an accessibility snapshot, so the
// assertions are evaluated here, over it: role and name counting and text
// containment against the names the snapshot reports. It approximates
// getByText and getByRole; that is the trade of the shared, standard browser
// for a bespoke worker.

// Screenshot statuses.
const (
	ScreenshotNotRequested       = "not_requested"
	ScreenshotCaptured           = "captured"
	ScreenshotBrowserUnreachable = "browser_unreachable"
	ScreenshotCaptureFailed      = "capture_failed"
	// ScreenshotArtifactUnavailable is a picture taken but not stored.
	ScreenshotArtifactUnavailable = "artifact_unavailable"
)

const (
	maxAssertions = 12
	maxSteps      = 20
)

// Assertion is one rendered-state check.
type Assertion struct {
	Kind  string `json:"kind"`
	Text  string `json:"text,omitempty"`
	Exact bool   `json:"exact,omitempty"`
	Role  string `json:"role,omitempty"`
	Name  string `json:"name,omitempty"`
	Min   *int   `json:"min,omitempty"`
	Max   *int   `json:"max,omitempty"`
}

// AssertionResult is how an assertion held.
type AssertionResult struct {
	Assertion
	Passed      bool   `json:"passed"`
	ActualCount *int   `json:"actualCount,omitempty"`
	Message     string `json:"message,omitempty"`
}

// ConsoleEvent is one console line.
type ConsoleEvent struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// NetworkEvent is one failed request.
type NetworkEvent struct {
	URL     string `json:"url"`
	Method  string `json:"method,omitempty"`
	Failure string `json:"failure"`
}

// Screenshot is a captured viewport as the model sees it: where it was
// stored and what it is, never its pixels.
type Screenshot struct {
	AttachmentID string `json:"attachmentID,omitempty"`
	MIMEType     string `json:"mimeType"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	SHA256       string `json:"sha256"`
	Bytes        int    `json:"bytes,omitempty"`
}

// Result is inspect_development_preview's result.
type Result struct {
	Status              string            `json:"status"`
	FailureKind         string            `json:"failureKind,omitempty"`
	Summary             string            `json:"summary,omitempty"`
	EvidenceScope       string            `json:"evidenceScope,omitempty"`
	InteractionEvidence bool              `json:"interactionEvidence"`
	Limitations         []string          `json:"limitations,omitempty"`
	FinalURL            string            `json:"finalURL,omitempty"`
	Title               string            `json:"title,omitempty"`
	Snapshot            string            `json:"snapshot,omitempty"`
	Assertions          []AssertionResult `json:"assertions,omitempty"`
	Console             []ConsoleEvent    `json:"console,omitempty"`
	Network             []NetworkEvent    `json:"network,omitempty"`
	ScreenshotStatus    string            `json:"screenshotStatus,omitempty"`
	Screenshot          *Screenshot       `json:"screenshot,omitempty"`
}

// Step is one action of an interaction.
type Step struct {
	// Action is click, type, fill, press, select or hover.
	Action string `json:"action"`
	// Role and Name pick the element from the snapshot, the vocabulary of
	// the assertions. press ignores them.
	Role  string `json:"role,omitempty"`
	Name  string `json:"name,omitempty"`
	Exact bool   `json:"exact,omitempty"`
	// Value is typed (type, fill), Key pressed (press), Values selected.
	Value  string   `json:"value,omitempty"`
	Key    string   `json:"key,omitempty"`
	Values []string `json:"values,omitempty"`
	// Submit presses Enter after typing.
	Submit bool `json:"submit,omitempty"`
}

// StepResult is how a step went.
type StepResult struct {
	Step
	Applied bool   `json:"applied"`
	Message string `json:"message,omitempty"`
}

// InteractionResult is interact_development_preview's result: the state
// after the steps, and each step's outcome.
type InteractionResult struct {
	Result
	Steps []StepResult `json:"steps,omitempty"`
}

// targetURL resolves a project-relative path against the preview, never
// leaving its origin.
func targetURL(baseURL, path string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", errors.New("development preview URL is invalid")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/"
	}
	ref, err := url.Parse(path)
	if err != nil || ref.IsAbs() || ref.Host != "" || !strings.HasPrefix(ref.Path, "/") || strings.HasPrefix(path, "//") {
		return "", errors.New("preview path must be an absolute project-relative path")
	}
	ref.Fragment = ""
	target := base.ResolveReference(ref)
	if !strings.EqualFold(target.Scheme, base.Scheme) || !strings.EqualFold(target.Host, base.Host) {
		return "", errors.New("preview path cannot change the preview origin")
	}
	return target.String(), nil
}

// parseAssertions validates the assertions argument.
func parseAssertions(raw json.RawMessage) ([]Assertion, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var assertions []Assertion
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&assertions); err != nil {
		return nil, errors.New("preview assertions are invalid")
	}
	if len(assertions) > maxAssertions {
		return nil, fmt.Errorf("preview inspection accepts at most %d assertions", maxAssertions)
	}
	for i := range assertions {
		a := &assertions[i]
		a.Kind, a.Text, a.Role, a.Name = strings.TrimSpace(a.Kind), strings.TrimSpace(a.Text), strings.TrimSpace(a.Role), strings.TrimSpace(a.Name)
		switch a.Kind {
		case "text_present":
			if a.Text == "" || a.Role != "" || a.Name != "" || a.Min != nil || a.Max != nil {
				return nil, fmt.Errorf("preview assertion %d: text_present requires only text and optional exact", i+1)
			}
		case "role_present", "role_count":
			if a.Role == "" {
				return nil, fmt.Errorf("preview assertion %d: %s requires role", i+1, a.Kind)
			}
			// Models call the accessible-name filter "text"; that spelling
			// is unambiguous here.
			if a.Name == "" && a.Text != "" {
				a.Name, a.Text = a.Text, ""
			}
			if a.Text != "" {
				return nil, fmt.Errorf("preview assertion %d: use name, not text, to filter a role", i+1)
			}
			if a.Kind == "role_present" && (a.Min != nil || a.Max != nil) {
				return nil, fmt.Errorf("preview assertion %d: role_present does not accept min or max", i+1)
			}
			if a.Min != nil && a.Max != nil && *a.Min > *a.Max {
				return nil, fmt.Errorf("preview assertion %d: min cannot exceed max", i+1)
			}
		default:
			return nil, fmt.Errorf("preview assertion %d: unsupported kind %q", i+1, a.Kind)
		}
	}
	return assertions, nil
}

// parseSteps validates the steps argument.
func parseSteps(raw json.RawMessage) ([]Step, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, errors.New("interaction requires at least one step")
	}
	var steps []Step
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&steps); err != nil {
		return nil, errors.New("interaction steps are invalid")
	}
	if len(steps) == 0 {
		return nil, errors.New("interaction requires at least one step")
	}
	if len(steps) > maxSteps {
		return nil, fmt.Errorf("interaction accepts at most %d steps", maxSteps)
	}
	for i := range steps {
		s := &steps[i]
		s.Action, s.Role, s.Name = strings.ToLower(strings.TrimSpace(s.Action)), strings.TrimSpace(s.Role), strings.TrimSpace(s.Name)
		switch s.Action {
		case "click", "hover", "type", "fill":
			if s.Role == "" && s.Name == "" {
				return nil, fmt.Errorf("step %d: %s requires role and/or name", i+1, s.Action)
			}
		case "select":
			if s.Role == "" && s.Name == "" {
				return nil, fmt.Errorf("step %d: select requires role and/or name", i+1)
			}
			if len(s.Values) == 0 {
				return nil, fmt.Errorf("step %d: select requires values", i+1)
			}
		case "press":
			if strings.TrimSpace(s.Key) == "" {
				return nil, fmt.Errorf("step %d: press requires key", i+1)
			}
		default:
			return nil, fmt.Errorf("step %d: unsupported action %q", i+1, s.Action)
		}
	}
	return steps, nil
}

// parseField reads a "Label: value" line; Playwright MCP prefixes its
// snapshot with "Page URL:" and "Page Title:".
func parseField(text, label, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
		if value, ok := strings.CutPrefix(line, label+":"); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return fallback
}

// snapshotTree is the YAML accessibility tree a snapshot fences, or the
// whole text when it has no fence.
func snapshotTree(text string) string {
	for _, fence := range []string{"```yaml", "```"} {
		if start := strings.Index(text, fence); start >= 0 {
			rest := text[start+len(fence):]
			if end := strings.Index(rest, "```"); end >= 0 {
				return strings.TrimSpace(rest[:end])
			}
		}
	}
	return strings.TrimSpace(text)
}

var consoleLine = regexp.MustCompile(`^\[(?P<level>[A-Za-z]+)\]\s?(?P<msg>.*)$`)

func parseConsole(text string) []ConsoleEvent {
	var events []ConsoleEvent
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		level, message := "log", line
		if m := consoleLine.FindStringSubmatch(line); m != nil {
			level, message = strings.ToLower(m[1]), strings.TrimSpace(m[2])
		}
		events = append(events, ConsoleEvent{Level: level, Message: message})
		if len(events) >= 100 {
			break
		}
	}
	return events
}

// node is one accessibility-tree entry, from a line such as
// `- button "Add to cart" [ref=e7]`.
type node struct {
	role, name, ref string
}

var (
	nodeLine = regexp.MustCompile(`^-\s+(?P<role>[A-Za-z0-9_]+)(?:\s+"(?P<name>(?:[^"\\]|\\.)*)")?`)
	nodeRef  = regexp.MustCompile(`\[ref=([^\]]+)\]`)
)

func parseNodes(snapshot string) []node {
	var nodes []node
	for _, line := range strings.Split(snapshot, "\n") {
		trimmed := strings.TrimSpace(line)
		m := nodeLine.FindStringSubmatch(trimmed)
		if m == nil {
			continue
		}
		n := node{role: strings.ToLower(m[1]), name: strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2])}
		if ref := nodeRef.FindStringSubmatch(trimmed); ref != nil {
			n.ref = ref[1]
		}
		nodes = append(nodes, n)
	}
	return nodes
}

func textMatches(have, want string, exact bool) bool {
	if want == "" {
		return true
	}
	if exact {
		return strings.EqualFold(strings.TrimSpace(have), strings.TrimSpace(want))
	}
	return strings.Contains(strings.ToLower(have), strings.ToLower(want))
}

func evaluate(a Assertion, snapshot string, nodes []node) AssertionResult {
	out := AssertionResult{Assertion: a}
	count := 0
	switch a.Kind {
	case "text_present":
		for _, n := range nodes {
			if textMatches(n.name, a.Text, a.Exact) {
				count++
			}
		}
		// Static copy outside an accessible name still counts, as
		// getByText would find it.
		if count == 0 && !a.Exact && strings.Contains(strings.ToLower(snapshot), strings.ToLower(a.Text)) {
			count = 1
		}
	case "role_present", "role_count":
		for _, n := range nodes {
			if n.role == strings.ToLower(a.Role) && (a.Name == "" || textMatches(n.name, a.Name, a.Exact)) {
				count++
			}
		}
	}
	actual := count
	out.ActualCount = &actual
	lo, hi := 1, -1
	if a.Kind == "role_count" {
		lo = 0
		if a.Min != nil {
			lo = *a.Min
		}
		if a.Max != nil {
			hi = *a.Max
		}
	}
	out.Passed = count >= lo && (hi < 0 || count <= hi)
	if !out.Passed {
		switch a.Kind {
		case "text_present":
			out.Message = fmt.Sprintf("text %q not found in the preview", a.Text)
		case "role_present":
			out.Message = fmt.Sprintf("no %q found", a.Role)
			if a.Name != "" {
				out.Message = fmt.Sprintf("no %q with name %q found", a.Role, a.Name)
			}
		default:
			bound := fmt.Sprintf("at least %d", lo)
			if hi >= 0 {
				bound = fmt.Sprintf("between %d and %d", lo, hi)
			}
			out.Message = fmt.Sprintf("found %d %q, expected %s", count, a.Role, bound)
		}
	}
	return out
}

// navigationSummary is a bounded, substantive line of a failed navigation:
// Playwright MCP's Markdown headings are scaffolding, not evidence.
func navigationSummary(text, fallback string) string {
	var first, substantive string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimLeft(strings.TrimSpace(raw), "-* \t")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			continue
		}
		lower := strings.ToLower(line)
		switch strings.TrimSuffix(strings.TrimSpace(lower), ":") {
		case "result", "error", "navigation", "navigation failed", "call log", "page url", "page title", "page snapshot":
			continue
		}
		if strings.HasPrefix(lower, "page url:") || strings.HasPrefix(lower, "page title:") || strings.HasPrefix(lower, "page snapshot:") {
			continue
		}
		if first == "" {
			first = line
		}
		if strings.HasPrefix(lower, "error:") || strings.Contains(lower, "net::") || strings.Contains(lower, "err_") ||
			strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout") || strings.Contains(lower, "failed") || strings.Contains(lower, "refused") {
			substantive = line
			break
		}
	}
	if substantive == "" {
		substantive = first
	}
	if substantive == "" {
		return fallback
	}
	if runes := []rune(substantive); len(runes) > 240 {
		substantive = strings.TrimSpace(string(runes[:237])) + "..."
	}
	return substantive
}

// firstLine is text's first non-empty line, or fallback.
func firstLine(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

// findTarget is the first node with a ref that matches the step's role and
// name.
func findTarget(tree string, step Step) (node, bool) {
	role := strings.ToLower(strings.TrimSpace(step.Role))
	for _, n := range parseNodes(tree) {
		if n.ref == "" || (role != "" && n.role != role) || (step.Name != "" && !textMatches(n.name, step.Name, step.Exact)) {
			continue
		}
		return n, true
	}
	return node{}, false
}

func describeNode(n node) string {
	if n.name != "" {
		return fmt.Sprintf("%s %q", n.role, n.name)
	}
	return n.role
}

func describeMissing(step Step) string {
	switch {
	case step.Role != "" && step.Name != "":
		return fmt.Sprintf("no %q with name %q found to %s", step.Role, step.Name, step.Action)
	case step.Role != "":
		return fmt.Sprintf("no %q found to %s", step.Role, step.Action)
	case step.Name != "":
		return fmt.Sprintf("no element named %q found to %s", step.Name, step.Action)
	}
	return "the step did not name a target (role or name)"
}
