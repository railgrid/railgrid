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

// Package runs creates Runs: the one way every unattended start becomes
// one, whether a Schedule fired, a Trigger took a delivery, a channel message
// arrived or somebody called the `run` verb. The Run reconciler then starts
// its turn.
//
// A Run carries a preview of its input. Its whole input, and what the run
// verb asked beyond it (a result schema, a
// callback), are kept in the add-on's store under the Run's name until the
// run ends, written right after the Run is created with RunFinalizer, so a
// crash between the two leaves nothing the Run's deletion does not clean
// up. A name derived from what asked (a Schedule's fire time, an
// idempotency key) makes creating it again a no-op.
package runs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// maxPreview bounds spec.inputPreview.
const maxPreview = 2048

// ErrAgentMismatch is an idempotency key reused on another agent.
var ErrAgentMismatch = errors.New("a run of that name belongs to another agent")

// Request is one run to create.
type Request struct {
	// Agent is the Agent to run, as read: it owns the Run.
	Agent *agentsv1alpha1.Agent
	// Name is the Run's name; empty derives one from IdempotencyKey, else a
	// random one.
	Name            string
	Trigger         string
	Input           string
	SessionID       string
	Session         *agentsv1alpha1.RunSessionSettings
	SubagentGroupID string
	Annotations     map[string]string
	// SignAnnotations computes additional annotations after c.Create populates
	// run.Name and run.UID, patched onto the Run alongside RunInputStored.
	SignAnnotations func(*agentsv1alpha1.Run) map[string]string
	Delivery        *agentsv1alpha1.RunDelivery
	IdempotencyKey  string
	// HarnessSettings and Repository are a harness run's.
	HarnessSettings *agentsv1alpha1.RunHarnessSettings
	Repository      *agentsv1alpha1.RunRepository
	// Options are what the run verb asked beyond the input: kept with it,
	// until the run ends.
	Options store.RunOptions
	// ParentRunRef is the turn that handed a delegated run over; the Run is
	// labelled with it (ParentLabels).
	ParentRunRef *agentsv1alpha1.RunParentRef
	// ParentRunUID is the UID of the Run ParentRunRef.Name names, when the
	// turn is a Run's: the child gets an owner reference to it as well as to
	// its Agent, and the parent's finalizer deletes it (the garbage
	// collector would wait for the delegate Agent too).
	ParentRunUID types.UID
}

// ParentTurnLabel is a turn's id as a label value: a digest, since an id
// need not be one.
func ParentTurnLabel(turnID string) string {
	sum := sha256.Sum256([]byte(turnID))
	return hex.EncodeToString(sum[:])[:32]
}

// ParentLabels are the labels of a Run handed over by parent.
func ParentLabels(parent *agentsv1alpha1.RunParentRef) map[string]string {
	if parent == nil {
		return nil
	}
	labels := map[string]string{agentsv1alpha1.RunParentTurnLabel: ParentTurnLabel(parent.TurnID)}
	if parent.Name != "" {
		labels[agentsv1alpha1.RunParentRunLabel] = Label(parent.Name)
	}
	return labels
}

// Create creates the Run, in the workspace c addresses, then keeps its
// options and input in the store and marks the input stored on the Run. The
// Run is created carrying RunFinalizer, so the rows it is about to have are
// deleted with it whatever happens next, and RunInputAnnotation pending, so
// the reconciler waits for the mark rather than starting on the preview. A
// Run of the name that is being deleted is ErrTerminating, which the caller
// retries. created is false when a
// Run of the name was there already, which is then returned; one that has
// not ended gets what was asked kept for it if it lacks it (a retry after a
// crash between the two writes).
func Create(ctx context.Context, c client.Client, s store.Store, cluster string, req Request) (run *agentsv1alpha1.Run, created bool, err error) {
	name := req.Name
	if name == "" {
		name = Name(req.Agent.Name, req.IdempotencyKey)
	}
	preview := Preview(req.Input)
	hasOptions := len(req.Options.ResultSchema) > 0 || req.Options.Callback != nil
	run = &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Labels:     map[string]string{agentsv1alpha1.RunAgentLabel: Label(req.Agent.Name)},
			Finalizers: []string{agentsv1alpha1.RunFinalizer},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent",
				Name: req.Agent.Name, UID: req.Agent.UID, BlockOwnerDeletion: ptr.To(false),
			}},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef:        req.Agent.Name,
			Trigger:         req.Trigger,
			SessionID:       req.SessionID,
			Session:         NormalizeSession(req.Session),
			Delivery:        req.Delivery,
			IdempotencyKey:  req.IdempotencyKey,
			InputPreview:    preview,
			HarnessSettings: req.HarnessSettings,
			Repository:      req.Repository,
			ParentRunRef:    req.ParentRunRef,
		},
	}
	run.Annotations = map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputPending}
	for k, v := range req.Annotations {
		if k != "" && k != agentsv1alpha1.RunInputAnnotation && v != "" {
			run.Annotations[k] = v
		}
	}
	if ns := run.Spec.Session; ns != nil && ns.Subagent != nil && ns.Subagent.GroupID != "" {
		run.Labels[agentsv1alpha1.RunSubagentGroupLabel] = SubagentGroupLabel(ns.Subagent.GroupID)
	} else if g := strings.TrimSpace(req.SubagentGroupID); g != "" {
		run.Labels[agentsv1alpha1.RunSubagentGroupLabel] = SubagentGroupLabel(g)
	}
	for k, v := range ParentLabels(req.ParentRunRef) {
		run.Labels[k] = v
	}
	if p := req.ParentRunRef; p != nil && p.Name != "" && req.ParentRunUID != "" {
		run.OwnerReferences = append(run.OwnerReferences, metav1.OwnerReference{
			APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Run",
			Name: p.Name, UID: req.ParentRunUID, BlockOwnerDeletion: ptr.To(false),
		})
	}
	err = c.Create(ctx, run)
	if apierrors.IsAlreadyExists(err) {
		existing := &agentsv1alpha1.Run{}
		if err := c.Get(ctx, types.NamespacedName{Name: name}, existing); err != nil {
			return nil, false, err
		}
		if existing.Spec.AgentRef != req.Agent.Name {
			return nil, false, fmt.Errorf("%w: run %q is agent %q's", ErrAgentMismatch, name, existing.Spec.AgentRef)
		}
		if !existing.DeletionTimestamp.IsZero() {
			// A Run of the name that is going away will not run what was
			// asked: the caller tries again once it is gone.
			return nil, false, fmt.Errorf("%w: run %q", ErrTerminating, name)
		}
		if !agentsv1alpha1.RunFinished(existing.Status.Phase) && existing.Status.Turn == nil &&
			existing.Annotations[agentsv1alpha1.RunInputAnnotation] == agentsv1alpha1.RunInputPending {
			if err := keepMissing(ctx, c, s, cluster, existing, req); err != nil {
				return nil, false, err
			}
		}
		return existing, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := keep(ctx, c, s, cluster, run, req, true, hasOptions); err != nil {
		// The Run's finalizer forgets whatever was written.
		_ = c.Delete(ctx, run)
		return nil, false, err
	}
	return run, true, nil
}

// ErrTerminating is a Run of the name that is being deleted: nothing was
// created, and asking again once it is gone creates it.
var ErrTerminating = errors.New("a run of that name is being deleted")

// keep writes the options, then the input, of a Run created pending, then
// marks the input stored on the Run: the input is what the Run reconciler
// starts from, so the options are there before it is, and the mark is the
// write that wakes the reconciler once both are.
func keep(ctx context.Context, c client.Client, s store.Store, cluster string, run *agentsv1alpha1.Run, req Request, input, options bool) error {
	if options {
		if err := s.PutRunOptions(ctx, cluster, run.Name, req.Options); err != nil {
			return fmt.Errorf("keeping the run's options: %w", err)
		}
	}
	if input {
		if err := s.PutRunInput(ctx, cluster, run.Name, req.Input); err != nil {
			return fmt.Errorf("keeping the run's input: %w", err)
		}
	}
	patch := client.MergeFrom(run.DeepCopy())
	if run.Annotations == nil {
		run.Annotations = map[string]string{}
	}
	if req.SignAnnotations != nil {
		for k, v := range req.SignAnnotations(run) {
			if k != "" && k != agentsv1alpha1.RunInputAnnotation && v != "" {
				run.Annotations[k] = v
			}
		}
	}
	run.Annotations[agentsv1alpha1.RunInputAnnotation] = agentsv1alpha1.RunInputStored
	if err := c.Patch(ctx, run, patch); err != nil {
		return fmt.Errorf("marking the run's input stored: %w", err)
	}
	return nil
}

// keepMissing writes what a Run still pending its input lacks (a retry
// after a crash between the writes), never over what is there: a key asked
// again names the first ask's run and its input.
func keepMissing(ctx context.Context, c client.Client, s store.Store, cluster string, run *agentsv1alpha1.Run, req Request) error {
	_, hasInput, err := s.GetRunInput(ctx, cluster, run.Name)
	if err != nil {
		return err
	}
	options := len(req.Options.ResultSchema) > 0 || req.Options.Callback != nil
	if options {
		if _, ok, err := s.GetRunOptions(ctx, cluster, run.Name); err != nil {
			return err
		} else if ok {
			options = false
		}
	}
	return keep(ctx, c, s, cluster, run, req, !hasInput, options)
}

// Name is the name of a run of agent: derived from key when there is one,
// so the same key names the same run, else random.
func Name(agent, key string) string {
	var suffix string
	if key != "" {
		sum := sha256.Sum256([]byte(agent + "\x00" + key))
		suffix = hex.EncodeToString(sum[:])[:12]
	} else {
		suffix = strings.ToLower(rand.Text())[:12]
	}
	return Prefix(agent, len(suffix)) + "-" + suffix
}

// Prefix is name shortened to leave room for a suffix of n characters and a
// dash in a valid object name.
func Prefix(name string, n int) string {
	room := validation.DNS1123SubdomainMaxLength - n - 1
	if len(name) > room {
		name = strings.TrimRight(name[:room], "-.")
	}
	return name
}

// Label is an agent's name as a label value, which is shorter than a name.
func Label(agent string) string {
	if len(agent) > validation.LabelValueMaxLength {
		agent = strings.TrimRight(agent[:validation.LabelValueMaxLength], "-.")
	}
	return agent
}

// SubagentGroupLabel encodes an arbitrary group ID into a valid Kubernetes
// label value without truncation collisions.
func SubagentGroupLabel(groupID string) string {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return ""
	}
	if len(validation.IsValidLabelValue(groupID)) == 0 {
		return groupID
	}
	sum := sha256.Sum256([]byte(groupID))
	return "g-" + hex.EncodeToString(sum[:])[:16]
}

// ValidateSubagentGroupStatus validates groupStatus fields and ensures every
// badge href uses an http(s) URL or a safe root-relative path.
func ValidateSubagentGroupStatus(gs *agentsv1alpha1.RunSubagentGroupStatus) error {
	if gs == nil {
		return nil
	}
	labelLen := utf8.RuneCountInString(strings.TrimSpace(gs.Label))
	if labelLen == 0 || labelLen > 80 {
		return errors.New("groupStatus.label must be 1 to 80 characters")
	}
	switch strings.TrimSpace(gs.Tone) {
	case "", "neutral", "info", "success", "warning", "danger":
	default:
		return errors.New("groupStatus.tone must be neutral, info, success, warning, or danger")
	}
	if len(gs.Badges) > 8 {
		return errors.New("groupStatus.badges must have at most 8 entries")
	}
	if len(strings.TrimSpace(gs.UpdatedAt)) > 64 {
		return errors.New("groupStatus.updatedAt must be at most 64 characters")
	}
	for i, b := range gs.Badges {
		bLen := utf8.RuneCountInString(strings.TrimSpace(b.Label))
		if bLen == 0 || bLen > 80 {
			return fmt.Errorf("groupStatus.badges[%d].label must be 1 to 80 characters", i)
		}
		switch strings.TrimSpace(b.Tone) {
		case "", "neutral", "info", "success", "warning", "danger":
		default:
			return fmt.Errorf("groupStatus.badges[%d].tone must be neutral, info, success, warning, or danger", i)
		}
		href := strings.TrimSpace(b.Href)
		if href == "" {
			continue
		}
		if len(href) > 512 {
			return fmt.Errorf("groupStatus.badges[%d].href must be at most 512 characters", i)
		}
		if strings.HasPrefix(href, "/") {
			if strings.HasPrefix(href, "//") || strings.HasPrefix(href, "/\\") || strings.ContainsAny(href, "\\\r\n") {
				return fmt.Errorf("groupStatus.badges[%d].href must be an http(s) URL or safe root-relative path", i)
			}
			continue
		}
		u, err := url.Parse(href)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("groupStatus.badges[%d].href must be an http(s) URL or safe root-relative path", i)
		}
	}
	return nil
}

// ValidateAutomationSession checks session settings for Schedules and Triggers,
// forbidding delegated subagent and private sessions.
func ValidateAutomationSession(s *agentsv1alpha1.RunSessionSettings, agent *agentsv1alpha1.Agent) error {
	s = NormalizeSession(s)
	if s == nil {
		return nil
	}
	if s.Kind == "subagent" || s.Visibility == "private" {
		return errors.New("schedules and triggers cannot create delegated subagent or private sessions")
	}
	return ValidateSession(s, agent, false)
}

// Preview is the opening of an input.
func Preview(input string) string {
	input = strings.TrimSpace(input)
	if len(input) <= maxPreview {
		return input
	}
	n := maxPreview
	for n > 0 && !utf8.RuneStart(input[n]) {
		n--
	}
	return input[:n]
}

var edgeIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidEdgeIdentifier reports whether id matches the allowed edge folder identifier pattern.
func ValidEdgeIdentifier(id string) bool {
	return edgeIdentifierPattern.MatchString(id)
}

// ValidateSession checks session settings against Agent and Repository rules.
// Pass a nil agent when validating before the Agent is read.
func ValidateSession(s *agentsv1alpha1.RunSessionSettings, agent *agentsv1alpha1.Agent, hasRepository bool) error {
	s = NormalizeSession(s)
	if s == nil {
		return nil
	}
	if s.Folder != "" && s.Project != "" {
		return errors.New("session folder and project are mutually exclusive")
	}
	if utf8.RuneCountInString(s.Title) > 200 {
		return errors.New("session.title must be at most 200 characters")
	}
	if utf8.RuneCountInString(s.Folder) > 128 {
		return errors.New("session.folder must be at most 128 characters")
	}
	if utf8.RuneCountInString(s.Project) > 253 {
		return errors.New("session.project must be at most 253 characters")
	}
	if ew := s.EdgeWorkspace; ew != nil {
		if !ValidEdgeIdentifier(ew.PrimaryFolderID) {
			return errors.New("session.edgeWorkspace.primaryFolderId must be a valid identifier")
		}
		if ew.Mode != "" && ew.Mode != "worktree" && ew.Mode != "direct" {
			return errors.New("session.edgeWorkspace.mode must be worktree or direct")
		}
		if utf8.RuneCountInString(ew.BaseRef) > 255 {
			return errors.New("session.edgeWorkspace.baseRef must be at most 255 characters")
		}
		if ew.ReuseWorkspaceKey != "" && !ValidEdgeIdentifier(ew.ReuseWorkspaceKey) {
			return errors.New("session.edgeWorkspace.reuseWorkspaceKey must be a valid identifier")
		}
		if hasRepository {
			return errors.New("session.edgeWorkspace and repository are mutually exclusive")
		}
		if agent != nil && agent.Spec.Runtime.Harness == nil {
			return errors.New("session.edgeWorkspace is for a Harness agent")
		}
	}
	if s.Model != "" {
		if !agentsv1alpha1.ValidHarnessModelID(s.Model) {
			return errors.New("session.model is not a valid harness model ID")
		}
		if agent != nil && agent.Spec.Runtime.Harness == nil {
			return errors.New("session.model is for a Harness agent")
		}
	}
	if s.ReasoningEffort != "" && !ValidSessionReasoningEffort(s.ReasoningEffort) {
		return errors.New("session.reasoningEffort must be a lowercase identifier (at most 32 chars)")
	}
	if len(s.ConfigOptions) > 16 {
		return errors.New("session.configOptions must have at most 16 entries")
	}
	for k, v := range s.ConfigOptions {
		if k == "" || len(k) > 128 || v == "" || len(v) > 128 {
			return errors.New("session.configOptions keys and values must be non-empty and at most 128 chars")
		}
		if runnerharness.IsModelOrEffortConfigOption(k, "") {
			return errors.New("session.configOptions must not set model or effort options; use session.model and session.reasoningEffort")
		}
	}
	if s.Kind != "" && s.Kind != "subagent" {
		return errors.New("session.kind must be empty or subagent")
	}
	if s.Visibility != "" && s.Visibility != "shared" && s.Visibility != "private" {
		return errors.New("session.visibility must be shared or private")
	}
	if s.Kind == "subagent" {
		if s.ParentSessionID == "" {
			return errors.New("session.parentSessionId is required when session.kind is subagent")
		}
		if s.Subagent == nil {
			return errors.New("session.subagent is required when session.kind is subagent")
		}
		sub := s.Subagent
		if sub.GroupID == "" || sub.KindLabel == "" || sub.Addon == "" || sub.Role == "" {
			return errors.New("session.subagent requires groupId, kindLabel, addon, and role")
		}
		switch sub.RoleKind {
		case "worker", "reviewer", "planner", "custom":
		default:
			return errors.New("session.subagent.roleKind must be worker, reviewer, planner, or custom")
		}
		switch sub.ContextMode {
		case "parent-snapshot", "artifacts-only", "none":
		default:
			return errors.New("session.subagent.contextMode must be parent-snapshot, artifacts-only, or none")
		}
		switch sub.WorkerState {
		case "", "working", "waiting", "blocked", "done", "failed":
		default:
			return errors.New("session.subagent.workerState must be working, waiting, blocked, done, or failed")
		}
		if utf8.RuneCountInString(sub.Summary) > 120 {
			return errors.New("session.subagent.summary must be at most 120 characters")
		}
		if len(sub.Model) > 128 {
			return errors.New("session.subagent.model must be at most 128 characters")
		}
		// The delegation grant that admits a subagent run names its owner,
		// shared or private: without one no grant can match.
		if s.Owner == "" {
			return errors.New("session.owner is required when session.kind is subagent")
		}
		if err := ValidateSubagentGroupStatus(sub.GroupStatus); err != nil {
			return fmt.Errorf("session.subagent.%w", err)
		}
	} else if s.Visibility == "private" {
		return errors.New("session.visibility private is only allowed for delegated subagent sessions")
	}
	return nil
}

// NormalizeSession trims whitespace from s and returns nil if every field is empty.
func NormalizeSession(s *agentsv1alpha1.RunSessionSettings) *agentsv1alpha1.RunSessionSettings {
	if s == nil {
		return nil
	}
	out := &agentsv1alpha1.RunSessionSettings{
		Title:           strings.TrimSpace(s.Title),
		Folder:          strings.TrimSpace(s.Folder),
		Project:         strings.TrimSpace(s.Project),
		Kind:            strings.TrimSpace(s.Kind),
		ParentSessionID: strings.TrimSpace(s.ParentSessionID),
		ParentAgentRef:  strings.TrimSpace(s.ParentAgentRef),
		ParentItemSeq:   s.ParentItemSeq,
		Visibility:      strings.TrimSpace(s.Visibility),
		Owner:           strings.TrimSpace(s.Owner),
		Model:           strings.TrimSpace(s.Model),
		ReasoningEffort: strings.TrimSpace(s.ReasoningEffort),
	}
	if len(s.ConfigOptions) > 0 {
		opts := make(map[string]string, len(s.ConfigOptions))
		for k, v := range s.ConfigOptions {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if key != "" && val != "" {
				opts[key] = val
			}
		}
		if len(opts) > 0 {
			out.ConfigOptions = opts
		}
	}
	if s.Hidden != nil {
		v := *s.Hidden
		out.Hidden = &v
	}
	if ew := s.EdgeWorkspace; ew != nil {
		folderID := strings.TrimSpace(ew.PrimaryFolderID)
		mode := strings.TrimSpace(ew.Mode)
		if folderID != "" && mode == "" {
			mode = "worktree"
		}
		out.EdgeWorkspace = &agentsv1alpha1.RunEdgeWorkspaceSettings{
			PrimaryFolderID:   folderID,
			Mode:              mode,
			BaseRef:           strings.TrimSpace(ew.BaseRef),
			ReuseWorkspaceKey: strings.TrimSpace(ew.ReuseWorkspaceKey),
		}
	}
	if sub := s.Subagent; sub != nil {
		copied := sub.DeepCopy()
		copied.GroupID = strings.TrimSpace(copied.GroupID)
		copied.GroupTitle = strings.TrimSpace(copied.GroupTitle)
		copied.KindLabel = strings.TrimSpace(copied.KindLabel)
		copied.Addon = strings.TrimSpace(copied.Addon)
		copied.Role = strings.TrimSpace(copied.Role)
		copied.RoleKind = strings.TrimSpace(copied.RoleKind)
		copied.ContextMode = strings.TrimSpace(copied.ContextMode)
		copied.WorkerState = strings.TrimSpace(copied.WorkerState)
		copied.Summary = strings.TrimSpace(copied.Summary)
		copied.Model = strings.TrimSpace(copied.Model)
		out.Subagent = copied
	}
	if out.Title == "" && out.Folder == "" && out.Project == "" && out.EdgeWorkspace == nil &&
		out.Kind == "" && out.ParentSessionID == "" && out.ParentAgentRef == "" &&
		out.ParentItemSeq == 0 && out.Visibility == "" && out.Owner == "" && out.Subagent == nil &&
		out.Model == "" && out.ReasoningEffort == "" && len(out.ConfigOptions) == 0 && out.Hidden == nil {
		return nil
	}
	return out
}

var sessionEffortPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidSessionReasoningEffort reports whether effort matches the allowed lowercase identifier pattern.
func ValidSessionReasoningEffort(effort string) bool {
	return sessionEffortPattern.MatchString(strings.TrimSpace(effort))
}
