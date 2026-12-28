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

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	harnessruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

var workspaceIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func sanitizePromptLabel(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(cleaned)
}

// EdgeWorkspaceSettingKey is stored inside session.settings and kept distinct
// from session.settings.folder (which groups threads in the sidebar).
const EdgeWorkspaceSettingKey = "edgeWorkspace"

// EdgeWorkspaceSetting describes the local folder(s) bound to a harness thread.
type EdgeWorkspaceSetting struct {
	PrimaryFolderID       string            `json:"primaryFolderId"`
	AdditionalFolderIDs   []string          `json:"additionalFolderIds,omitempty"`
	FolderSetID           string            `json:"folderSetId,omitempty"`
	Mode                  string            `json:"mode,omitempty"` // "worktree" | "direct"
	BaseRef               string            `json:"baseRef,omitempty"`
	BaseRefs              map[string]string `json:"baseRefs,omitempty"`
	ReuseWorkspaceKey     string            `json:"reuseWorkspaceKey,omitempty"`
	ExternalWorktreePaths map[string]string `json:"externalWorktreePaths,omitempty"`
}

// EdgeWorkspaceFromSettings extracts session.settings.edgeWorkspace when present and non-empty.
func EdgeWorkspaceFromSettings(settings json.RawMessage) (*EdgeWorkspaceSetting, bool) {
	if len(settings) == 0 {
		return nil, false
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(settings, &raw); err != nil {
		return nil, false
	}
	val, ok := raw[EdgeWorkspaceSettingKey]
	if !ok || len(val) == 0 || string(val) == "null" {
		return nil, false
	}
	var ew EdgeWorkspaceSetting
	if err := json.Unmarshal(val, &ew); err != nil {
		return nil, false
	}
	ew.PrimaryFolderID = strings.TrimSpace(ew.PrimaryFolderID)
	ew.FolderSetID = strings.TrimSpace(ew.FolderSetID)
	ew.Mode = strings.TrimSpace(ew.Mode)
	ew.BaseRef = strings.TrimSpace(ew.BaseRef)
	if ew.PrimaryFolderID == "" && ew.FolderSetID == "" {
		return nil, false
	}
	return &ew, true
}

// HasEdgeWorkspace reports whether session is bound to one or more local edge folders.
func HasEdgeWorkspace(session assistant.Session) bool {
	_, ok := EdgeWorkspaceFromSettings(session.Settings)
	return ok
}

// EdgeWorkspaceReceiptFromState reads the last runner-reported FolderWorkspaceReceipt
// from session.State (written by pkg/addons/ai/assistant/runtime/harness).
func EdgeWorkspaceReceiptFromState(state json.RawMessage) (*runner.FolderWorkspaceReceipt, bool) {
	if len(state) == 0 {
		return nil, false
	}
	var outer struct {
		Harness struct {
			FolderWorkspace *runner.FolderWorkspaceReceipt `json:"folderWorkspace,omitempty"`
		} `json:"harness"`
	}
	if err := json.Unmarshal(state, &outer); err != nil || outer.Harness.FolderWorkspace == nil {
		return nil, false
	}
	return outer.Harness.FolderWorkspace, true
}

// resolveEdgeFolderWorkspace validates setting against the target edge's
// spec.folders, spec.folderSets, and status.folders, returning the runner
// request and grounded system prompt instructions.
func resolveEdgeFolderWorkspace(ctx context.Context, ws client.Reader, edgeRef agentsv1alpha1.HarnessEdgeRef, setting *EdgeWorkspaceSetting) (*runner.FolderWorkspaceRequest, string, error) {
	kind := strings.TrimSpace(edgeRef.Kind)
	if kind == "" {
		kind = "LinuxServer"
	}
	if kind != "LinuxServer" && kind != "MacOSServer" && kind != "WindowsServer" {
		return nil, "", fmt.Errorf("edge kind %q does not support local folder workspaces", kind)
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   edgesv1alpha1.GroupName,
		Version: edgesv1alpha1.Version,
		Kind:    kind,
	})
	if err := ws.Get(ctx, types.NamespacedName{Name: edgeRef.Name}, obj); err != nil {
		return nil, "", fmt.Errorf("reading edge %s/%s for folder workspace: %w", kind, edgeRef.Name, err)
	}
	return resolveEdgeFolderWorkspaceFromObject(edgeRef.Name, obj, setting)
}

func resolveEdgeFolderWorkspaceFromObject(edgeName string, obj *unstructured.Unstructured, setting *EdgeWorkspaceSetting) (*runner.FolderWorkspaceRequest, string, error) {
	var decoded struct {
		Spec struct {
			Folders    []edgesv1alpha1.EdgeFolderSpec    `json:"folders,omitempty"`
			FolderSets []edgesv1alpha1.EdgeFolderSetSpec `json:"folderSets,omitempty"`
		} `json:"spec"`
		Status struct {
			Folders []edgesv1alpha1.EdgeFolderStatus `json:"folders,omitempty"`
		} `json:"status"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.UnstructuredContent(), &decoded); err != nil {
		return nil, "", fmt.Errorf("decoding edge %s folders: %w", edgeName, err)
	}

	primaryID := strings.TrimSpace(setting.PrimaryFolderID)
	additionalIDs := make([]string, 0, len(setting.AdditionalFolderIDs))
	for _, id := range setting.AdditionalFolderIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			additionalIDs = append(additionalIDs, trimmed)
		}
	}
	if setting.FolderSetID != "" && primaryID == "" {
		var matched *edgesv1alpha1.EdgeFolderSetSpec
		for i := range decoded.Spec.FolderSets {
			if decoded.Spec.FolderSets[i].ID == setting.FolderSetID {
				matched = &decoded.Spec.FolderSets[i]
				break
			}
		}
		if matched == nil {
			return nil, "", fmt.Errorf("%w: folder set %q is not configured on edge %s", ErrWorkspaceInvalid, setting.FolderSetID, edgeName)
		}
		primaryID = matched.PrimaryFolderID
		additionalIDs = append([]string(nil), matched.AdditionalFolderIDs...)
	}
	if primaryID == "" {
		return nil, "", fmt.Errorf("%w: folder workspace requires a primaryFolderId or valid folderSetId", ErrWorkspaceInvalid)
	}

	specByID := make(map[string]edgesv1alpha1.EdgeFolderSpec, len(decoded.Spec.Folders))
	for _, f := range decoded.Spec.Folders {
		specByID[f.ID] = f
	}
	statusByID := make(map[string]edgesv1alpha1.EdgeFolderStatus, len(decoded.Status.Folders))
	for _, s := range decoded.Status.Folders {
		statusByID[s.ID] = s
	}

	primarySpec, inSpec := specByID[primaryID]
	if !inSpec {
		return nil, "", fmt.Errorf("%w: folder %q is not enrolled in edge %s spec.folders", ErrWorkspaceForbidden, primaryID, edgeName)
	}
	primaryStatus, ok := statusByID[primaryID]
	if !ok {
		return nil, "", fmt.Errorf("folder %q is not reported in edge %s status.folders", primaryID, edgeName)
	}
	if !primaryStatus.Ready {
		reason := primaryStatus.Reason
		if reason == "" {
			reason = "not ready on edge host"
		}
		return nil, "", fmt.Errorf("folder %q is not ready on edge %s: %s", primaryID, edgeName, reason)
	}

	mode := strings.TrimSpace(setting.Mode)
	if mode == "" {
		mode = string(primarySpec.DefaultMode)
		if mode == "" {
			mode = string(edgesv1alpha1.EdgeFolderModeWorktree)
		}
	}
	if mode != string(edgesv1alpha1.EdgeFolderModeWorktree) && mode != string(edgesv1alpha1.EdgeFolderModeDirect) {
		return nil, "", fmt.Errorf("%w: unsupported folder workspace mode %q (use worktree or direct)", ErrWorkspaceInvalid, mode)
	}
	if mode == string(edgesv1alpha1.EdgeFolderModeDirect) && len(setting.ExternalWorktreePaths) > 0 {
		return nil, "", fmt.Errorf("%w: mode direct cannot be combined with externalWorktreePaths", ErrWorkspaceInvalid)
	}
	if mode == string(edgesv1alpha1.EdgeFolderModeDirect) && strings.TrimSpace(setting.ExternalWorktreePaths[primaryID]) == "" && (!primarySpec.AllowDirect || !primaryStatus.AllowDirect) {
		return nil, "", fmt.Errorf("%w: folder %q on edge %s does not allow direct in-place mode", ErrWorkspaceForbidden, primaryID, edgeName)
	}

	// Dedupe additional folder IDs and verify enrollment + readiness against BOTH spec and status.
	cleanAdditional := make([]string, 0, len(additionalIDs))
	selectedIDs := map[string]struct{}{primaryID: {}}
	for _, addID := range additionalIDs {
		if addID == primaryID || slices.Contains(cleanAdditional, addID) {
			continue
		}
		addSpec, addInSpec := specByID[addID]
		if !addInSpec {
			return nil, "", fmt.Errorf("%w: additional folder %q is not enrolled in edge %s spec.folders", ErrWorkspaceForbidden, addID, edgeName)
		}
		st, found := statusByID[addID]
		if !found {
			return nil, "", fmt.Errorf("additional folder %q is not reported in edge %s status.folders", addID, edgeName)
		}
		if !st.Ready {
			reason := st.Reason
			if reason == "" {
				reason = "not ready on edge host"
			}
			return nil, "", fmt.Errorf("additional folder %q is not ready on edge %s: %s", addID, edgeName, reason)
		}
		if mode == string(edgesv1alpha1.EdgeFolderModeDirect) && strings.TrimSpace(setting.ExternalWorktreePaths[addID]) == "" && (!addSpec.AllowDirect || !st.AllowDirect) {
			return nil, "", fmt.Errorf("%w: additional folder %q on edge %s does not allow direct in-place mode", ErrWorkspaceForbidden, addID, edgeName)
		}
		cleanAdditional = append(cleanAdditional, addID)
		selectedIDs[addID] = struct{}{}
	}

	var baseRefs map[string]string
	if len(setting.BaseRefs) > 0 {
		baseRefs = make(map[string]string, len(setting.BaseRefs))
		for k, v := range setting.BaseRefs {
			if tk, tv := strings.TrimSpace(k), strings.TrimSpace(v); tk != "" && tv != "" {
				baseRefs[tk] = tv
			}
		}
	}
	var extPaths map[string]string
	if len(setting.ExternalWorktreePaths) > 0 {
		extPaths = make(map[string]string, len(setting.ExternalWorktreePaths))
		for k, v := range setting.ExternalWorktreePaths {
			tk, tv := strings.TrimSpace(k), strings.TrimSpace(v)
			if tk == "" || tv == "" {
				continue
			}
			if _, ok := selectedIDs[tk]; !ok {
				return nil, "", fmt.Errorf("%w: externalWorktreePaths references unselected folder %q", ErrWorkspaceInvalid, tk)
			}
			if sp, ok := specByID[tk]; ok && filepath.Clean(tv) == filepath.Clean(sp.Path) {
				return nil, "", fmt.Errorf("%w: external worktree path for %q cannot be the main repository checkout", ErrWorkspaceForbidden, tk)
			}
			extPaths[tk] = tv
		}
	}
	reuseKey := strings.TrimSpace(setting.ReuseWorkspaceKey)
	if reuseKey != "" && !workspaceIdentifierPattern.MatchString(reuseKey) {
		return nil, "", fmt.Errorf("%w: invalid reuseWorkspaceKey %q", ErrWorkspaceInvalid, reuseKey)
	}
	hasExternal := len(extPaths) > 0

	req := &runner.FolderWorkspaceRequest{
		PrimaryFolderID:       primaryID,
		AdditionalFolderIDs:   cleanAdditional,
		Mode:                  mode,
		BaseRef:               strings.TrimSpace(setting.BaseRef),
		BaseRefs:              baseRefs,
		ReuseWorkspaceKey:     reuseKey,
		ExternalWorktreePaths: extPaths,
	}

	label := primaryID
	if sp, ok := specByID[primaryID]; ok && strings.TrimSpace(sp.DisplayName) != "" {
		label = fmt.Sprintf("%q (%s)", sanitizePromptLabel(sp.DisplayName), primaryID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are working directly in local repository workspace(s) on edge %q.\n", edgeName)
	if hasExternal {
		fmt.Fprintf(&b, "- Primary working directory: %s (attached pre-existing external git worktree; treat carefully and do not delete the worktree).\n", label)
	} else if reuseKey != "" {
		fmt.Fprintf(&b, "- Primary working directory: %s (reused managed git worktree %q).\n", label, reuseKey)
	} else if mode == string(edgesv1alpha1.EdgeFolderModeWorktree) {
		fmt.Fprintf(&b, "- Primary working directory: %s (isolated per-thread git worktree; changes stay on a dedicated railgrid/* branch).\n", label)
	} else {
		fmt.Fprintf(&b, "- Primary working directory: %s (direct in-place mode; edits modify the live local checkout directly).\n", label)
	}
	if len(cleanAdditional) > 0 {
		b.WriteString("- Additional attached folders:\n")
		for _, addID := range cleanAdditional {
			addLabel := addID
			if sp, ok := specByID[addID]; ok && strings.TrimSpace(sp.DisplayName) != "" {
				addLabel = fmt.Sprintf("%q (%s)", sanitizePromptLabel(sp.DisplayName), addID)
			}
			fmt.Fprintf(&b, "  - %s\n", addLabel)
		}
	}
	b.WriteString("Edit files, run tests, and use git directly in these local folder(s). Do NOT scaffold or create a Railgrid App Studio Project unless the user explicitly asks to switch to one.")
	b.WriteString(" Always refer to files by repository-relative paths (for example, README.md or pkg/foo.go) rather than absolute worktree paths or file:// URLs.")
	return req, b.String(), nil
}

// SessionWorkspaceGitStatusResponse is returned by GET agents/{name}/workspace/{sessionId}/git/status.
type SessionWorkspaceGitStatusResponse struct {
	WorkspaceKey    string                      `json:"workspaceKey"`
	Mode            string                      `json:"mode"`
	External        bool                        `json:"external,omitempty"`
	PrimaryFolderID string                      `json:"primaryFolderId"`
	Folders         []runner.WorkspaceGitStatus `json:"folders"`
}

// ErrWorkspaceNotBound marks a session that has no edgeWorkspace binding.
var ErrWorkspaceNotBound = fmt.Errorf("session is not bound to a local edge folder workspace")

// ErrWorkspaceDirectMode refuses destructive worktree removal on direct checkouts.
var ErrWorkspaceDirectMode = fmt.Errorf("cannot discard a direct in-place folder workspace")

// ErrWorkspaceExternal refuses destructive worktree removal on external git worktrees.
var ErrWorkspaceExternal = fmt.Errorf("cannot discard an external git worktree")

// ErrWorkspaceForbidden marks an authorization/policy refusal on a local folder workspace.
var ErrWorkspaceForbidden = fmt.Errorf("folder workspace access denied")

// ErrWorkspaceBusy marks an operation refused because a turn is active.
var ErrWorkspaceBusy = fmt.Errorf("folder workspace is busy with an active turn")

// ErrWorkspaceInvalid marks an invalid local folder workspace request.
var ErrWorkspaceInvalid = fmt.Errorf("invalid folder workspace request")

func receiptWorkspaceKey(state json.RawMessage) string {
	if rec, ok := EdgeWorkspaceReceiptFromState(state); ok && rec.WorkspaceKey != "" {
		return rec.WorkspaceKey
	}
	return ""
}

func ownedSessionTaskID(state json.RawMessage) string {
	if len(state) == 0 {
		return ""
	}
	var outer struct {
		Harness struct {
			TaskID                   string `json:"taskID"`
			FolderWorkspaceDiscarded bool   `json:"folderWorkspaceDiscarded"`
		} `json:"harness"`
	}
	if err := json.Unmarshal(state, &outer); err != nil {
		return ""
	}
	if outer.Harness.FolderWorkspaceDiscarded && receiptWorkspaceKey(state) == "" {
		return ""
	}
	return strings.TrimSpace(outer.Harness.TaskID)
}

func ownWorkspaceKey(state json.RawMessage) string {
	if k := ownedSessionTaskID(state); k != "" {
		return k
	}
	return ""
}

func (a *Adapter) viewerVisibleWorkspaceKeys(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer) (map[string]bool, error) {
	keys := make(map[string]bool)
	for _, archived := range []bool{false, true} {
		cursor := ""
		truncated := false
		for pages := 0; pages < 20; pages++ {
			page, err := a.store.ListSessions(ctx, scope, viewer, assistantstore.ListSessionsOptions{
				Archived:      archived,
				IncludeHidden: true,
				Limit:         100,
				Continue:      cursor,
			})
			if err != nil {
				return nil, err
			}
			for _, sess := range page.Sessions {
				if k := ownWorkspaceKey(sess.RuntimeState); k != "" {
					keys[k] = true
				}
			}
			if page.Continue == "" {
				truncated = false
				break
			}
			truncated = true
			cursor = page.Continue
		}
		if truncated {
			return nil, fmt.Errorf("too many sessions to verify workspace ownership (archived=%v)", archived)
		}
	}
	return keys, nil
}

func (a *Adapter) subagentGroupHasWorkspaceKey(ctx context.Context, cluster string, session assistant.Session, sub *DelegatedSubagentSettings, reuseKey string) (bool, error) {
	if sub == nil || sub.ParentSessionID == "" || sub.Subagent == nil {
		return false, nil
	}
	owner := strings.TrimSpace(sub.Owner)
	if owner == "" {
		owner = strings.TrimSpace(session.CreatedBy)
	}
	scopes, err := a.clusterAgentScopes(ctx, cluster, nil)
	if err != nil {
		return false, err
	}
	matchesKey := func(state json.RawMessage) bool {
		if ownWorkspaceKey(state) == reuseKey || receiptWorkspaceKey(state) == reuseKey {
			return true
		}
		return false
	}
	effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
	if effectiveParent == "" {
		effectiveParent = session.Scope.Owner
	}
	for _, scope := range scopes {
		// 1. Check the parent session itself.
		if scope.Owner == effectiveParent {
			if pSess, perr := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, sub.ParentSessionID); perr == nil {
				allowParent := pSess.Visibility == assistant.VisibilityShared ||
					(session.Visibility != assistant.VisibilityShared && owner != "" && pSess.CreatedBy == owner)
				if allowParent && matchesKey(pSess.RuntimeState) {
					return true, nil
				}
			}
		}
		// 2. Check sibling subagent sessions in the same (parentSessionId, groupId) and owner.
		for _, archived := range []bool{false, true} {
			continueToken := ""
			for {
				page, lerr := a.store.ListSessions(ctx, scope, assistant.Viewer{System: true}, assistantstore.ListSessionsOptions{
					Archived:      archived,
					IncludeHidden: true,
					SettingsMatch: map[string]string{
						"kind":            sessionKindSubagent,
						"parentSessionId": sub.ParentSessionID,
					},
					Limit:    assistantstore.MaxLimit,
					Continue: continueToken,
				})
				if lerr != nil {
					return false, lerr
				}
				for _, sib := range page.Sessions {
					sibSub, ok := ParseSubagentSettings(sib.Settings)
					if !ok || sibSub.Subagent == nil || sibSub.Subagent.GroupID != sub.Subagent.GroupID {
						continue
					}
					sibParent := strings.TrimSpace(sibSub.ParentAgentRef)
					if sibParent == "" {
						sibParent = scope.Owner
					}
					if sibParent != effectiveParent {
						continue
					}
					sibOwner := strings.TrimSpace(sibSub.Owner)
					if sibOwner == "" {
						sibOwner = strings.TrimSpace(sib.CreatedBy)
					}
					allowSib := sib.Visibility == assistant.VisibilityShared ||
						(session.Visibility != assistant.VisibilityShared && owner != "" && sibOwner == owner)
					if !allowSib {
						continue
					}
					if matchesKey(sib.RuntimeState) {
						return true, nil
					}
				}
				if page.Continue == "" {
					break
				}
				continueToken = page.Continue
			}
		}
	}
	return false, nil
}

func (a *Adapter) verifyReuseWorkspaceAccess(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, session assistant.Session, reuseKey string) error {
	reuseKey = strings.TrimSpace(reuseKey)
	if reuseKey == "" {
		return nil
	}
	if !workspaceIdentifierPattern.MatchString(reuseKey) {
		return fmt.Errorf("%w: invalid reuseWorkspaceKey %q", ErrWorkspaceInvalid, reuseKey)
	}
	if own := ownedSessionTaskID(session.RuntimeState); own != "" && own == reuseKey {
		return nil
	}
	if sub, ok := ParseSubagentSettings(session.Settings); ok {
		owner := strings.TrimSpace(sub.Owner)
		if owner == "" {
			owner = strings.TrimSpace(session.CreatedBy)
		}
		if viewer.System || session.Visibility == assistant.VisibilityShared || (owner != "" && viewer.User == owner) {
			allowed, err := a.subagentGroupHasWorkspaceKey(ctx, scope.Cluster, session, &sub, reuseKey)
			if err != nil {
				return fmt.Errorf("checking subagent group workspace access: %w", err)
			}
			if allowed {
				return nil
			}
		}
	}
	visible, err := a.viewerVisibleWorkspaceKeys(ctx, scope, viewer)
	if err != nil {
		return fmt.Errorf("checking workspace ownership: %w", err)
	}
	if !visible[reuseKey] {
		return fmt.Errorf("%w: workspace %q is not owned by a session visible to you", ErrWorkspaceForbidden, reuseKey)
	}
	return nil
}

func (a *Adapter) sessionRunnerClient(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) (*runnerclient.Client, agentsv1alpha1.HarnessEdgeRef, error) {
	if agent == nil || agent.Spec.Runtime.Harness == nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("%w: agent is not a harness agent", ErrWorkspaceInvalid)
	}
	if a.addons == nil || a.hooks.Identities == nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("runner client is not configured on this server")
	}
	h := agent.Spec.Runtime.Harness
	if !h.Harness.Valid() {
		return nil, h.EdgeRef, fmt.Errorf("could not determine harness name for agent %s", agent.Name)
	}
	token, _, err := a.hooks.Identities.Mint(ctx, cluster, agent)
	if err != nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("minting agent token: %w", err)
	}
	ref := runnerclient.EdgeRef{Cluster: cluster, Kind: h.EdgeRef.Kind, Edge: h.EdgeRef.Name, Harness: string(h.Harness)}
	rc, err := runnerclient.New(a.addons.workspace(cluster, token), ref)
	if err != nil {
		return nil, h.EdgeRef, err
	}
	return rc, h.EdgeRef, nil
}

type resolvedFolderCoords struct {
	session      assistant.Session
	workspaceKey string
	ownedKey     string
	mode         string
	external     bool
	primaryID    string
	folderIDs    []string
	folderModes  map[string]string
	isGit        map[string]bool
}

func (c resolvedFolderCoords) folderKeyMode(id string) (key, mode string, ok bool) {
	mode = c.folderModes[id]
	if mode == "" {
		mode = c.mode
	}
	if c.workspaceKey != "" {
		return c.workspaceKey, mode, true
	}
	if mode == "direct" {
		return "direct", mode, true
	}
	return "", mode, false
}

type folderFilesResolver interface {
	FolderFilesResolve(ctx context.Context, workspaceKey, folderID, mode string, paths []string) (runner.WorkspaceFileResolveResponse, error)
}

func (a *Adapter) resolveSessionFolderCoords(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (resolvedFolderCoords, error) {
	session, err := a.store.GetSession(ctx, scope, viewer, sessionID)
	if err != nil {
		return resolvedFolderCoords{}, err
	}
	ew, ok := EdgeWorkspaceFromSettings(session.Settings)
	if !ok {
		return resolvedFolderCoords{}, ErrWorkspaceNotBound
	}
	out := resolvedFolderCoords{
		session:     session,
		ownedKey:    ownedSessionTaskID(session.RuntimeState),
		folderModes: make(map[string]string),
		isGit:       make(map[string]bool),
	}
	rec, hasRec := EdgeWorkspaceReceiptFromState(session.RuntimeState)
	if hasRec {
		reuseKey := strings.TrimSpace(ew.ReuseWorkspaceKey)
		if reuseKey != "" {
			if err := a.verifyReuseWorkspaceAccess(ctx, scope, viewer, session, reuseKey); err != nil {
				return resolvedFolderCoords{}, err
			}
		}
		if rec.WorkspaceKey != "" && rec.WorkspaceKey != out.ownedKey && rec.WorkspaceKey != reuseKey {
			if err := a.verifyReuseWorkspaceAccess(ctx, scope, viewer, session, rec.WorkspaceKey); err != nil {
				return resolvedFolderCoords{}, err
			}
		}
		out.workspaceKey = rec.WorkspaceKey
		out.mode = rec.Mode
		out.external = rec.External
		out.primaryID = rec.PrimaryFolderID
		if rec.PrimaryFolderID != "" {
			out.folderIDs = append(out.folderIDs, rec.PrimaryFolderID)
			out.folderModes[rec.PrimaryFolderID] = rec.Mode
		}
		for _, f := range rec.AdditionalFolders {
			if f.ID == "" {
				continue
			}
			if !slices.Contains(out.folderIDs, f.ID) {
				out.folderIDs = append(out.folderIDs, f.ID)
			}
			if f.Mode != "" {
				out.folderModes[f.ID] = f.Mode
			} else {
				out.folderModes[f.ID] = rec.Mode
			}
		}
	} else {
		if ew.ReuseWorkspaceKey != "" {
			if err := a.verifyReuseWorkspaceAccess(ctx, scope, viewer, session, ew.ReuseWorkspaceKey); err != nil {
				return resolvedFolderCoords{}, err
			}
			out.workspaceKey = strings.TrimSpace(ew.ReuseWorkspaceKey)
		}
		out.mode = ew.Mode
		if out.mode == "" {
			out.mode = "worktree"
		}
		out.external = len(ew.ExternalWorktreePaths) > 0
		out.primaryID = ew.PrimaryFolderID
		if out.primaryID != "" {
			out.folderIDs = append(out.folderIDs, out.primaryID)
			out.folderModes[out.primaryID] = out.mode
		}
		for _, id := range ew.AdditionalFolderIDs {
			if id != "" && !slices.Contains(out.folderIDs, id) {
				out.folderIDs = append(out.folderIDs, id)
				out.folderModes[id] = out.mode
			}
		}
	}
	if out.workspaceKey == "" && out.ownedKey != "" {
		out.workspaceKey = out.ownedKey
	}

	// Re-verify enrollment, folder-set expansion, and allowDirect against the live edge spec.
	if agent != nil && agent.Spec.Runtime.Harness != nil {
		ws, wErr := a.hooks.workspace(ctx, cluster)
		if wErr != nil {
			return resolvedFolderCoords{}, wErr
		}
		edgeRef := agent.Spec.Runtime.Harness.EdgeRef
		if ew.FolderSetID != "" && out.primaryID == "" {
			req, _, rErr := resolveEdgeFolderWorkspace(ctx, ws, edgeRef, ew)
			if rErr != nil {
				return resolvedFolderCoords{}, rErr
			}
			out.primaryID = req.PrimaryFolderID
			out.mode = req.Mode
			out.folderIDs = append([]string{req.PrimaryFolderID}, req.AdditionalFolderIDs...)
			for _, id := range out.folderIDs {
				out.folderModes[id] = req.Mode
			}
		}
		kind := edgeRef.Kind
		if kind == "" {
			kind = "LinuxServer"
		}
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(schema.GroupVersionKind{Group: edgesv1alpha1.GroupName, Version: edgesv1alpha1.Version, Kind: kind})
		if err := ws.Get(ctx, types.NamespacedName{Name: edgeRef.Name}, obj); err != nil {
			return resolvedFolderCoords{}, fmt.Errorf("reading edge %s/%s: %w", kind, edgeRef.Name, err)
		}
		var decoded struct {
			Spec struct {
				Folders []edgesv1alpha1.EdgeFolderSpec `json:"folders,omitempty"`
			} `json:"spec"`
			Status struct {
				Folders []edgesv1alpha1.EdgeFolderStatus `json:"folders,omitempty"`
			} `json:"status"`
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.UnstructuredContent(), &decoded); err != nil {
			return resolvedFolderCoords{}, fmt.Errorf("decoding edge %s folders: %w", edgeRef.Name, err)
		}
		specByID := make(map[string]edgesv1alpha1.EdgeFolderSpec, len(decoded.Spec.Folders))
		for _, f := range decoded.Spec.Folders {
			specByID[f.ID] = f
		}
		for _, s := range decoded.Status.Folders {
			out.isGit[s.ID] = s.IsGitRepo
		}
		if !hasRec && ew.Mode == "" {
			if sp, ok := specByID[out.primaryID]; ok && sp.DefaultMode != "" {
				prevDefault := out.mode
				out.mode = string(sp.DefaultMode)
				for _, id := range out.folderIDs {
					if out.folderModes[id] == "" || out.folderModes[id] == prevDefault {
						out.folderModes[id] = out.mode
					}
				}
			}
		}
		for _, id := range out.folderIDs {
			sp, ok := specByID[id]
			if !ok {
				return resolvedFolderCoords{}, fmt.Errorf("%w: folder %q is no longer enrolled on edge %s", ErrWorkspaceForbidden, id, edgeRef.Name)
			}
			fm := out.folderModes[id]
			if fm == "" {
				fm = out.mode
			}
			if fm == "direct" && !sp.AllowDirect {
				return resolvedFolderCoords{}, fmt.Errorf("%w: folder %q on edge %s does not allow direct in-place mode", ErrWorkspaceForbidden, id, edgeRef.Name)
			}
		}
	}
	return out, nil
}

// SessionWorkspaceGitStatus reads live git status across all folders bound to sessionID.
func (a *Adapter) SessionWorkspaceGitStatus(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (SessionWorkspaceGitStatusResponse, error) {
	coords, err := a.resolveSessionFolderCoords(ctx, scope, viewer, cluster, agent, sessionID)
	if err != nil {
		return SessionWorkspaceGitStatusResponse{}, err
	}
	out := SessionWorkspaceGitStatusResponse{
		WorkspaceKey:    coords.workspaceKey,
		Mode:            coords.mode,
		External:        coords.external,
		PrimaryFolderID: coords.primaryID,
		Folders:         make([]runner.WorkspaceGitStatus, 0, len(coords.folderIDs)),
	}
	wsKey := coords.workspaceKey
	if wsKey == "" {
		if coords.mode != "direct" {
			return out, nil
		}
		wsKey = "direct"
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return SessionWorkspaceGitStatusResponse{}, err
	}
	for _, id := range coords.folderIDs {
		fm := coords.folderModes[id]
		if fm == "" {
			fm = coords.mode
		}
		if isGit, known := coords.isGit[id]; known && !isGit {
			out.Folders = append(out.Folders, runner.WorkspaceGitStatus{
				FolderID: id,
				Mode:     fm,
				Clean:    true,
			})
			continue
		}
		fKey := wsKey
		if fKey == "" && fm == "direct" {
			fKey = "direct"
		}
		st, sErr := rc.FolderGitStatus(ctx, fKey, id, fm)
		if sErr != nil {
			var protoErr *runner.Error
			if errors.As(sErr, &protoErr) && protoErr.Code == runner.ErrorInvalidRequest && strings.Contains(strings.ToLower(protoErr.Message), "not a git repository") {
				out.Folders = append(out.Folders, runner.WorkspaceGitStatus{
					FolderID: id,
					Mode:     fm,
					Clean:    true,
				})
				continue
			}
			return out, sErr
		}
		if st.External {
			out.External = true
		}
		out.Folders = append(out.Folders, st)
	}
	return out, nil
}

// SessionWorkspaceGitDiff reads a bounded unified diff for one folder/file of sessionID.
func (a *Adapter) SessionWorkspaceGitDiff(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath, diffScope string) (runner.WorkspaceGitDiff, error) {
	coords, err := a.resolveSessionFolderCoords(ctx, scope, viewer, cluster, agent, sessionID)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	if folderID == "" {
		folderID = coords.primaryID
	}
	if !slices.Contains(coords.folderIDs, folderID) {
		return runner.WorkspaceGitDiff{}, fmt.Errorf("%w: folder %q is not bound to session %q", ErrWorkspaceInvalid, folderID, sessionID)
	}
	if diffScope == "" {
		diffScope = "working"
	}
	wsKey, fm, ok := coords.folderKeyMode(folderID)
	if !ok {
		return runner.WorkspaceGitDiff{FolderID: folderID, Path: relPath, Scope: diffScope}, nil
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	return rc.FolderGitDiff(ctx, wsKey, folderID, fm, relPath, diffScope)
}

// SessionWorkspaceFilesList reads a bounded single-directory listing inside one folder bound to sessionID.
func (a *Adapter) SessionWorkspaceFilesList(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath string) (runner.WorkspaceFileList, error) {
	coords, err := a.resolveSessionFolderCoords(ctx, scope, viewer, cluster, agent, sessionID)
	if err != nil {
		return runner.WorkspaceFileList{}, err
	}
	if folderID == "" {
		folderID = coords.primaryID
	}
	if !slices.Contains(coords.folderIDs, folderID) {
		return runner.WorkspaceFileList{}, fmt.Errorf("%w: folder %q is not bound to session %q", ErrWorkspaceInvalid, folderID, sessionID)
	}
	wsKey, fm, ok := coords.folderKeyMode(folderID)
	if !ok {
		return runner.WorkspaceFileList{FolderID: folderID, Path: relPath, Entries: []runner.WorkspaceFileEntry{}}, nil
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.WorkspaceFileList{}, err
	}
	return rc.FolderFilesList(ctx, wsKey, folderID, fm, relPath)
}

// SessionWorkspaceFileRead reads a bounded preview of one file inside a folder bound to sessionID.
func (a *Adapter) SessionWorkspaceFileRead(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath string) (runner.WorkspaceFileContent, error) {
	if strings.TrimSpace(relPath) == "" {
		return runner.WorkspaceFileContent{}, fmt.Errorf("%w: path is required", ErrWorkspaceInvalid)
	}
	coords, err := a.resolveSessionFolderCoords(ctx, scope, viewer, cluster, agent, sessionID)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	if folderID == "" {
		folderID = coords.primaryID
	}
	if !slices.Contains(coords.folderIDs, folderID) {
		return runner.WorkspaceFileContent{}, fmt.Errorf("%w: folder %q is not bound to session %q", ErrWorkspaceInvalid, folderID, sessionID)
	}
	wsKey, fm, ok := coords.folderKeyMode(folderID)
	if !ok {
		return runner.WorkspaceFileContent{}, ErrWorkspaceNotBound
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	return rc.FolderFileRead(ctx, wsKey, folderID, fm, relPath)
}

const maxWorkspaceResolveInputs = 128

// SessionWorkspaceFilesResolve checks which candidate paths resolve to existing regular files
// across the folders bound to sessionID (primary folder first).
func (a *Adapter) SessionWorkspaceFilesResolve(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
	coords, err := a.resolveSessionFolderCoords(ctx, scope, viewer, cluster, agent, sessionID)
	if err != nil {
		return runner.WorkspaceFileResolveResponse{}, err
	}
	remaining := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, raw := range paths {
		if len(remaining) >= maxWorkspaceResolveInputs {
			break
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		remaining = append(remaining, raw)
	}
	matches := make([]runner.WorkspaceFileResolveMatch, 0)
	if len(remaining) == 0 {
		return runner.WorkspaceFileResolveResponse{Matches: matches}, nil
	}
	var rc folderFilesResolver
	attempted := 0
	for _, id := range coords.folderIDs {
		if len(remaining) == 0 {
			break
		}
		fKey, fm, ok := coords.folderKeyMode(id)
		if !ok {
			continue
		}
		if rc == nil {
			var rErr error
			if a.sessionFilesResolver != nil {
				rc, rErr = a.sessionFilesResolver(ctx, cluster, agent)
			} else {
				rc, _, rErr = a.sessionRunnerClient(ctx, cluster, agent)
			}
			if rErr != nil {
				return runner.WorkspaceFileResolveResponse{}, rErr
			}
		}
		isFirstAttempt := attempted == 0
		attempted++
		res, rErr := rc.FolderFilesResolve(ctx, fKey, id, fm, remaining)
		if rErr != nil {
			if isFirstAttempt && len(matches) == 0 {
				return runner.WorkspaceFileResolveResponse{}, rErr
			}
			continue
		}
		if len(res.Matches) == 0 {
			continue
		}
		matched := make(map[string]struct{}, len(res.Matches))
		for _, m := range res.Matches {
			matched[m.Input] = struct{}{}
			matches = append(matches, m)
		}
		next := remaining[:0]
		for _, p := range remaining {
			if _, ok := matched[p]; !ok {
				next = append(next, p)
			}
		}
		remaining = next
	}
	return runner.WorkspaceFileResolveResponse{Matches: matches}, nil
}

// DiscardSessionWorkspace deletes the managed git worktree(s) owned by sessionID.
// Direct in-place workspaces, external git worktrees, active turns, and
// worktrees owned by other sessions (referenced via reuseWorkspaceKey) are refused.
func (a *Adapter) DiscardSessionWorkspace(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) error {
	session, err := a.store.GetSession(ctx, scope, viewer, sessionID)
	notFound := errors.Is(err, assistantstore.ErrNotFound)
	if err != nil && !notFound {
		return err
	}
	isCreator := err == nil && (viewer.System || (viewer.User != "" && (viewer.User == session.CreatedBy || "/"+viewer.User == session.CreatedBy)))
	if notFound || !isCreator {
		sysSess := session
		if notFound {
			var serr error
			sysSess, serr = a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, sessionID)
			if serr != nil {
				if errors.Is(serr, assistantstore.ErrNotFound) {
					return err
				}
				return serr
			}
		}
		allowedByGrant := false
		if !viewer.System && viewer.User != "" && a.hooks != nil && a.hooks.Store != nil {
			if sub, isSub := ParseSubagentSettings(sysSess.Settings); isSub {
				effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
				if effectiveParent == "" {
					effectiveParent = scope.Owner
				}
				owner := strings.TrimSpace(sub.Owner)
				if owner == "" {
					owner = sysSess.CreatedBy
				}
				granted, gerr := a.hooks.Store.HasDelegationGrant(ctx, cluster, viewer.User, effectiveParent, sub.ParentSessionID, owner)
				if gerr != nil {
					return fmt.Errorf("checking delegation grant: %w", gerr)
				}
				allowedByGrant = granted
			}
		}
		if !allowedByGrant {
			if notFound {
				return err
			}
			return fmt.Errorf("%w: only the session creator may discard its workspace", ErrWorkspaceForbidden)
		}
		session = sysSess
	}
	ew, ok := EdgeWorkspaceFromSettings(session.Settings)
	if !ok {
		return ErrWorkspaceNotBound
	}
	if session.ActiveTurnID != "" {
		return ErrWorkspaceBusy
	}
	if strings.TrimSpace(ew.ReuseWorkspaceKey) != "" {
		return fmt.Errorf("%w: cannot discard a reused workspace owned by another session", ErrWorkspaceForbidden)
	}
	rec, hasRec := EdgeWorkspaceReceiptFromState(session.RuntimeState)
	if hasRec {
		if rec.Mode == "direct" {
			return ErrWorkspaceDirectMode
		}
		if rec.External {
			return ErrWorkspaceExternal
		}
	} else {
		if ew.Mode == "direct" {
			return ErrWorkspaceDirectMode
		}
		if len(ew.ExternalWorktreePaths) > 0 {
			return ErrWorkspaceExternal
		}
	}
	ownedKey := ownedSessionTaskID(session.RuntimeState)
	if ownedKey == "" {
		return nil
	}
	if hasRec && rec.WorkspaceKey != "" && rec.WorkspaceKey != ownedKey {
		return fmt.Errorf("%w: cannot discard a workspace owned by another session", ErrWorkspaceForbidden)
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return err
	}
	if err := rc.DeleteFolderWorkspace(ctx, ownedKey); err != nil {
		return err
	}
	// Clear cached folderWorkspace receipt and harness sessionID so subsequent
	// status/file reads do not target the deleted worktree. Keep harness.taskID
	// intact so the runner attempt epoch stays monotonic across future turns.
	var stateMap map[string]any
	if len(session.RuntimeState) > 0 {
		if err := json.Unmarshal(session.RuntimeState, &stateMap); err != nil {
			return fmt.Errorf("decoding session runtime state after discard: %w", err)
		}
		if hMap, ok := stateMap["harness"].(map[string]any); ok {
			delete(hMap, "folderWorkspace")
			delete(hMap, "sessionID")
			hMap["folderWorkspaceDiscarded"] = true
			stateMap["harness"] = hMap
			updated, mErr := json.Marshal(stateMap)
			if mErr != nil {
				return fmt.Errorf("encoding session runtime state after discard: %w", mErr)
			}
			if _, uErr := a.store.UpdateSession(ctx, scope, sessionID, assistantstore.SessionUpdate{
				RuntimeState: updated,
			}); uErr != nil {
				return fmt.Errorf("updating session runtime state after discard: %w", uErr)
			}
		}
	}
	return nil
}

// BrowseEdgeFolders lists subdirectories on the agent's edge (defaulting to $HOME).
func (a *Adapter) BrowseEdgeFolders(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, dirPath string) (runner.FolderBrowseResponse, error) {
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.FolderBrowseResponse{}, err
	}
	return rc.BrowseFolders(ctx, dirPath)
}

// ListEdgeFolderBranches lists local and remote branches for an enrolled git folder on the agent's edge.
func (a *Adapter) ListEdgeFolderBranches(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, folderID string) (runner.FolderBranchesResponse, error) {
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.FolderBranchesResponse{}, err
	}
	return rc.ListFolderBranches(ctx, folderID)
}

// ListEdgeFolderWorkspaces lists managed worktrees owned by sessions visible to viewer
// plus external git worktrees eligible for reuse on the agent's edge.
func (a *Adapter) ListEdgeFolderWorkspaces(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, primaryFolderID string, additionalFolderIDs []string) (runner.FolderWorktreesResponse, error) {
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.FolderWorktreesResponse{}, err
	}
	res, err := rc.ListFolderWorkspaces(ctx, primaryFolderID, additionalFolderIDs)
	if err != nil {
		return runner.FolderWorktreesResponse{}, err
	}
	visible, vErr := a.viewerVisibleWorkspaceKeys(ctx, scope, viewer)
	if vErr != nil {
		return runner.FolderWorktreesResponse{}, vErr
	}
	filtered := make([]runner.WorktreeSummary, 0, len(res.Worktrees))
	for _, wt := range res.Worktrees {
		if wt.Managed && !wt.External && !visible[wt.WorkspaceKey] {
			continue
		}
		filtered = append(filtered, wt)
	}
	res.Worktrees = filtered
	return res, nil
}

// EdgeSessionMetaResponse returns unified pre-turn ACP configOptions,
// availableCommands, and harness name discovered by the agent's edge runner
// (optionally scoped to an enrolled folderId).
type EdgeSessionMetaResponse struct {
	Harness           string                           `json:"harness,omitempty"`
	ConfigOptions     []runnerharness.ConfigOption     `json:"configOptions"`
	AvailableCommands []runnerharness.AvailableCommand `json:"availableCommands"`
}

func agentMaxPermissionMode(agent *agentsv1alpha1.Agent) string {
	if agent == nil {
		return ""
	}
	return harnessPermissionMode(agent.Spec.Autonomy)
}

func matchesHarnessCapabilityName(want, capName string) bool {
	if want == "" || capName == want {
		return true
	}
	return want == string(agentsv1alpha1.HarnessClaude) && capName == "claude-code"
}

func sessionMetaFromCapabilities(caps runner.Capabilities, want, maxMode string) EdgeSessionMetaResponse {
	for _, h := range caps.Harnesses {
		if matchesHarnessCapabilityName(want, h.Name) {
			opts := runnerharness.FilterConfigOptions(runnerharness.NonModelConfigOptions(runnerharness.CloneConfigOptions(h.ConfigOptions)), maxMode)
			if opts == nil {
				opts = []runnerharness.ConfigOption{}
			}
			cmds := runnerharness.CloneAvailableCommands(h.AvailableCommands)
			if cmds == nil {
				cmds = []runnerharness.AvailableCommand{}
			}
			name := strings.TrimSpace(h.Name)
			if name == "" {
				name = want
			}
			return EdgeSessionMetaResponse{
				Harness:           name,
				ConfigOptions:     opts,
				AvailableCommands: cmds,
			}
		}
	}
	return EdgeSessionMetaResponse{
		Harness:           want,
		ConfigOptions:     []runnerharness.ConfigOption{},
		AvailableCommands: []runnerharness.AvailableCommand{},
	}
}

func isUnsupportedSessionMetaError(err error) bool {
	var httpErr *runnerclient.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.StatusCode == 501 {
			return true
		}
		if httpErr.StatusCode == 404 {
			if pe, ok := httpErr.ProtocolError(); ok && pe.Code == runner.ErrorNotFound {
				return false
			}
			return true
		}
	}
	var protoErr *runner.Error
	if errors.As(err, &protoErr) {
		if protoErr.Code == runner.ErrorUnsupportedCapability {
			return true
		}
		if protoErr.Code == runner.ErrorUnavailable && strings.Contains(strings.ToLower(protoErr.Message), "route not found") {
			return true
		}
	}
	return false
}

// EdgeSessionMeta queries the agent's edge runner for pre-turn ACP configOptions
// and availableCommands (optionally scoped to an enrolled folderID), clamping
// configOptions to the agent's autonomy ceiling.
func (a *Adapter) EdgeSessionMeta(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, folderID string) (EdgeSessionMetaResponse, error) {
	empty := EdgeSessionMetaResponse{
		ConfigOptions:     []runnerharness.ConfigOption{},
		AvailableCommands: []runnerharness.AvailableCommand{},
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return empty, err
	}
	want := ""
	if agent != nil && agent.Spec.Runtime.Harness != nil {
		want = string(agent.Spec.Runtime.Harness.Harness)
	}
	maxMode := agentMaxPermissionMode(agent)

	meta, err := rc.SessionMeta(ctx, folderID)
	if err != nil {
		if isUnsupportedSessionMetaError(err) {
			caps, capErr := rc.Capabilities(ctx)
			if capErr != nil {
				return empty, capErr
			}
			return sessionMetaFromCapabilities(caps, want, maxMode), nil
		}
		return empty, err
	}
	opts := runnerharness.FilterConfigOptions(runnerharness.NonModelConfigOptions(runnerharness.CloneConfigOptions(meta.ConfigOptions)), maxMode)
	if opts == nil {
		opts = []runnerharness.ConfigOption{}
	}
	cmds := runnerharness.CloneAvailableCommands(meta.AvailableCommands)
	if cmds == nil {
		cmds = []runnerharness.AvailableCommand{}
	}
	harnessName := strings.TrimSpace(meta.Harness)
	if harnessName == "" {
		harnessName = want
	}
	return EdgeSessionMetaResponse{
		Harness:           harnessName,
		ConfigOptions:     opts,
		AvailableCommands: cmds,
	}, nil
}

func (a *Adapter) lockEnsureSession(key string) func() {
	a.ensureSessionMu.Lock()
	if a.ensureSessionLocks == nil {
		a.ensureSessionLocks = map[string]*sessionProjectLock{}
	}
	entry := a.ensureSessionLocks[key]
	if entry == nil {
		entry = &sessionProjectLock{}
		a.ensureSessionLocks[key] = entry
	}
	entry.refs++
	a.ensureSessionMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		a.ensureSessionMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(a.ensureSessionLocks, key)
		}
		a.ensureSessionMu.Unlock()
	}
}

func hasPromptedHarnessSessionForEdge(runtimeState json.RawMessage, addr string) bool {
	if len(runtimeState) == 0 {
		return false
	}
	var outer struct {
		Harness struct {
			SessionID string `json:"sessionID"`
			Address   string `json:"address"`
			Epoch     uint64 `json:"epoch"`
			HasTurn   bool   `json:"hasTurn"`
			PreOpened bool   `json:"preOpened"`
		} `json:"harness"`
	}
	if json.Unmarshal(runtimeState, &outer) != nil {
		return false
	}
	h := outer.Harness
	if strings.TrimSpace(h.SessionID) == "" {
		return false
	}
	if h.Address != "" && addr != "" && h.Address != addr {
		return false
	}
	return h.HasTurn || (h.Epoch > 0 && !h.PreOpened)
}

func isSessionNotFoundOrUnsupported(err error) bool {
	var httpErr *runnerclient.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.StatusCode == 404 || httpErr.StatusCode == 501 {
			return true
		}
	}
	var protoErr *runner.Error
	if errors.As(err, &protoErr) {
		if protoErr.Code == runner.ErrorNotFound || protoErr.Code == runner.ErrorUnsupportedCapability {
			return true
		}
	}
	return false
}

func normalizeSessionInfoSlices(info *runner.SessionInfo, maxMode string) {
	info.ConfigOptions = runnerharness.FilterConfigOptions(runnerharness.NonModelConfigOptions(info.ConfigOptions), maxMode)
	if info.ConfigOptions == nil {
		info.ConfigOptions = []runnerharness.ConfigOption{}
	}
	if info.AvailableCommands == nil {
		info.AvailableCommands = []runnerharness.AvailableCommand{}
	}
}

// EnsureSession opens or attaches the runner-managed logical ACP session for a
// harness thread and returns its authoritative configOptions, availableCommands,
// and currentMode.
func (a *Adapter) EnsureSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (runner.SessionInfo, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return runner.SessionInfo{}, fmt.Errorf("%w: sessionID is required", ErrWorkspaceInvalid)
	}
	unlock := a.lockEnsureSession(scope.Cluster + "\x00" + scope.Owner + "\x00" + sessionID)
	defer unlock()
	session, err := a.store.GetSession(ctx, scope, viewer, sessionID)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	if session.Archived {
		return runner.SessionInfo{}, fmt.Errorf("%w: session is archived", ErrWorkspaceInvalid)
	}
	if agent == nil || agent.Spec.Runtime.Harness == nil {
		return runner.SessionInfo{}, fmt.Errorf("%w: agent does not use a harness runtime", ErrWorkspaceInvalid)
	}
	h := agent.Spec.Runtime.Harness
	var rt map[string]json.RawMessage
	if len(session.RuntimeState) > 0 {
		_ = json.Unmarshal(session.RuntimeState, &rt)
	}
	if rt == nil {
		rt = map[string]json.RawMessage{}
	}
	var harnessState struct {
		SessionID                string `json:"sessionID"`
		Address                  string `json:"address"`
		Epoch                    uint64 `json:"epoch"`
		HasTurn                  bool   `json:"hasTurn"`
		PreOpened                bool   `json:"preOpened"`
		FolderWorkspaceDiscarded bool   `json:"folderWorkspaceDiscarded"`
	}
	if raw := rt["harness"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &harnessState)
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	maxMode := agentMaxPermissionMode(agent)
	taskKey := harnessruntime.TaskIDForSession(session.Scope, session.ID)
	addr := harnessruntime.AddressForEdge(runnerclient.EdgeRef{
		Cluster: cluster,
		Kind:    h.EdgeRef.Kind,
		Edge:    h.EdgeRef.Name,
		Harness: string(h.Harness),
	})
	existingID := strings.TrimSpace(harnessState.SessionID)
	sameEdge := harnessState.Address == "" || harnessState.Address == addr
	priorTurns := session.ItemSeq > 0 || harnessState.HasTurn || (harnessState.Epoch > 0 && !harnessState.PreOpened)
	if existingID != "" && sameEdge {
		info, getErr := rc.GetSession(ctx, existingID)
		if getErr == nil {
			normalizeSessionInfoSlices(&info, maxMode)
			return info, nil
		}
		if !isSessionNotFoundOrUnsupported(getErr) {
			return runner.SessionInfo{}, getErr
		}
		if priorTurns {
			return runner.SessionInfo{}, &runner.Error{
				Code:    runner.ErrorNotFound,
				Message: fmt.Sprintf("harness session %q is no longer present on the runner", existingID),
			}
		}
	}
	ew, hasEW := EdgeWorkspaceFromSettings(session.Settings)
	// Avoid recreating a discarded worktree or racing an active Turn 1.
	if (hasEW && harnessState.FolderWorkspaceDiscarded) || (session.ActiveTurnID != "" && existingID == "") {
		folderID := ""
		if hasEW {
			folderID = ew.PrimaryFolderID
		}
		meta, metaErr := a.EdgeSessionMeta(ctx, cluster, agent, folderID)
		if metaErr != nil {
			return runner.SessionInfo{}, metaErr
		}
		out := runner.SessionInfo{
			SessionID:         existingID,
			SessionKey:        taskKey,
			Harness:           meta.Harness,
			ConfigOptions:     meta.ConfigOptions,
			AvailableCommands: meta.AvailableCommands,
		}
		if out.ConfigOptions == nil {
			out.ConfigOptions = []runnerharness.ConfigOption{}
		}
		if out.AvailableCommands == nil {
			out.AvailableCommands = []runnerharness.AvailableCommand{}
		}
		return out, nil
	}
	// If the session already ran turns (e.g. edge changed or prior workspace was
	// discarded), do not persist a brand-new 0-turn sessionID that would strip
	// history on the next turn.
	if priorTurns && (!sameEdge || existingID == "") {
		folderID := ""
		if hasEW {
			folderID = ew.PrimaryFolderID
		}
		meta, metaErr := a.EdgeSessionMeta(ctx, cluster, agent, folderID)
		if metaErr != nil {
			return runner.SessionInfo{}, metaErr
		}
		out := runner.SessionInfo{
			SessionKey:        taskKey,
			Harness:           meta.Harness,
			ConfigOptions:     meta.ConfigOptions,
			AvailableCommands: meta.AvailableCommands,
		}
		if out.ConfigOptions == nil {
			out.ConfigOptions = []runnerharness.ConfigOption{}
		}
		if out.AvailableCommands == nil {
			out.AvailableCommands = []runnerharness.AvailableCommand{}
		}
		return out, nil
	}
	credKind := ""
	switch h.Harness {
	case agentsv1alpha1.HarnessClaude:
		credKind = string(runnerharness.CredentialClaudeHost)
	case agentsv1alpha1.HarnessCodex:
		credKind = string(runnerharness.CredentialCodexHost)
	case agentsv1alpha1.HarnessAntigravity:
		credKind = string(runnerharness.CredentialAntigravityHost)
	}
	// Never forward an evicted 0-turn existingID to OpenSession (the runner
	// treats non-empty req.SessionID on an unknown record as HasTurn=true).
	desiredOpts := clampConfigOptionsForPermissionMode(sessionConfigOptions(session.Settings), maxMode)
	openReq := runner.OpenSessionRequest{
		SessionKey:           taskKey,
		PermissionMode:       maxMode,
		DesiredConfigOptions: desiredOpts,
		HarnessCredential:    &runner.HarnessCredential{Kind: credKind},
	}
	if hasEW {
		if ew.ReuseWorkspaceKey != "" {
			if err := a.verifyReuseWorkspaceAccess(ctx, scope, viewer, session, ew.ReuseWorkspaceKey); err != nil {
				return runner.SessionInfo{}, err
			}
		}
		ws, wsErr := a.hooks.workspace(ctx, cluster)
		if wsErr != nil {
			return runner.SessionInfo{}, wsErr
		}
		fwReq, _, fwErr := resolveEdgeFolderWorkspace(ctx, ws, h.EdgeRef, ew)
		if fwErr != nil {
			return runner.SessionInfo{}, fwErr
		}
		openReq.FolderWorkspace = fwReq
		openReq.WorkspaceID = ""
	} else {
		openReq.WorkspaceID = taskKey
	}
	info, err := rc.OpenSession(ctx, openReq)
	if err != nil {
		return runner.SessionInfo{}, err
	}
	normalizeSessionInfoSlices(&info, maxMode)
	if info.SessionID != "" {
		latest, getErr := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, sessionID)
		if getErr != nil {
			return info, nil
		}
		if latest.ActiveTurnID != "" || latest.ItemSeq > 0 {
			return info, nil
		}
		var latestRT map[string]json.RawMessage
		if len(latest.RuntimeState) > 0 {
			if err := json.Unmarshal(latest.RuntimeState, &latestRT); err != nil {
				return info, nil
			}
		}
		if latestRT == nil {
			latestRT = map[string]json.RawMessage{}
		}
		var hMap map[string]any
		if raw := latestRT["harness"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &hMap); err != nil {
				return info, nil
			}
		}
		if hMap == nil {
			hMap = map[string]any{}
		}
		// Never clobber a discarded workspace or a session that already started
		// a turn or holds a different live sessionID on this edge.
		curID, _ := hMap["sessionID"].(string)
		curAddr, _ := hMap["address"].(string)
		curHasTurn, _ := hMap["hasTurn"].(bool)
		curPreOpened, _ := hMap["preOpened"].(bool)
		curDiscarded, _ := hMap["folderWorkspaceDiscarded"].(bool)
		curEpoch, _ := hMap["epoch"].(float64)
		if curDiscarded || curHasTurn || (curEpoch > 0 && !curPreOpened) {
			return info, nil
		}
		if strings.TrimSpace(curID) != "" && (curAddr == "" || curAddr == addr) && curID != info.SessionID && curID != existingID {
			return info, nil
		}
		changed := hMap["sessionID"] != info.SessionID || hMap["taskID"] != taskKey || hMap["address"] != addr || hMap["preOpened"] != true
		hMap["taskID"] = taskKey
		hMap["address"] = addr
		hMap["sessionID"] = info.SessionID
		hMap["preOpened"] = true
		if _, ok := hMap["hasTurn"]; !ok {
			hMap["hasTurn"] = false
		}
		if info.FolderWorkspace != nil {
			hMap["folderWorkspace"] = info.FolderWorkspace
			changed = true
		}
		if changed {
			encoded, mErr := json.Marshal(hMap)
			if mErr != nil {
				return runner.SessionInfo{}, mErr
			}
			latestRT["harness"] = encoded
			nextState, mErr := json.Marshal(latestRT)
			if mErr != nil {
				return runner.SessionInfo{}, mErr
			}
			if _, updErr := a.store.UpdateSession(ctx, scope, sessionID, assistantstore.SessionUpdate{RuntimeState: nextState}); updErr != nil {
				return runner.SessionInfo{}, updErr
			}
		}
	}
	return info, nil
}

// SessionConfigUpdateResult reports whether a config option update was applied
// immediately to a warm pooled ACP session and echoes the latest option set.
type SessionConfigUpdateResult struct {
	AppliedLive   bool                         `json:"appliedLive"`
	ConfigOptions []runnerharness.ConfigOption `json:"configOptions,omitempty"`
}

// SetSessionConfigOption applies a config option update to the thread's logical
// ACP session on its edge runner (warm or hibernated). Permission-ceiling and
// busy errors propagate.
func (a *Adapter) SetSessionConfigOption(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, configID, value string) (SessionConfigUpdateResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	configID = strings.TrimSpace(configID)
	value = strings.TrimSpace(value)
	if sessionID == "" || configID == "" || value == "" {
		return SessionConfigUpdateResult{}, fmt.Errorf("%w: sessionID, configId, and value are required", ErrWorkspaceInvalid)
	}
	if runnerharness.IsModelOrEffortConfigOption(configID, "") {
		return SessionConfigUpdateResult{}, fmt.Errorf("%w: model and effort options must be updated via edit-session", ErrWorkspaceInvalid)
	}
	session, err := a.store.GetSession(ctx, scope, viewer, sessionID)
	if err != nil {
		return SessionConfigUpdateResult{}, err
	}
	if session.Archived {
		return SessionConfigUpdateResult{}, fmt.Errorf("%w: session is archived", ErrWorkspaceInvalid)
	}
	maxMode := agentMaxPermissionMode(agent)
	if maxMode != "" && runnerharness.ValueExceedsPermissionCeiling(value, "", "", maxMode) {
		return SessionConfigUpdateResult{}, &runner.Error{
			Code:    runner.ErrorForbidden,
			Message: fmt.Sprintf("config option %q value %q exceeds agent autonomy permission ceiling %q", configID, value, maxMode),
		}
	}
	var rt struct {
		Harness struct {
			SessionID string `json:"sessionID"`
			Address   string `json:"address"`
		} `json:"harness"`
	}
	if len(session.RuntimeState) > 0 {
		_ = json.Unmarshal(session.RuntimeState, &rt)
	}
	harnessSessionID := strings.TrimSpace(rt.Harness.SessionID)
	if harnessSessionID == "" {
		return SessionConfigUpdateResult{AppliedLive: false}, nil
	}
	if agent != nil && agent.Spec.Runtime.Harness != nil && rt.Harness.Address != "" {
		h := agent.Spec.Runtime.Harness
		addr := harnessruntime.AddressForEdge(runnerclient.EdgeRef{
			Cluster: cluster,
			Kind:    h.EdgeRef.Kind,
			Edge:    h.EdgeRef.Name,
			Harness: string(h.Harness),
		})
		if rt.Harness.Address != addr {
			return SessionConfigUpdateResult{AppliedLive: false}, nil
		}
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return SessionConfigUpdateResult{}, err
	}
	resp, err := rc.SetSessionConfig(ctx, harnessSessionID, runner.SessionConfigRequest{
		ConfigID:          configID,
		Value:             value,
		MaxPermissionMode: maxMode,
	})
	if err != nil {
		if isSessionNotFoundOrUnsupported(err) {
			return SessionConfigUpdateResult{AppliedLive: false}, nil
		}
		return SessionConfigUpdateResult{}, err
	}
	opts := runnerharness.FilterConfigOptions(runnerharness.NonModelConfigOptions(resp.ConfigOptions), maxMode)
	if opts == nil {
		opts = []runnerharness.ConfigOption{}
	}
	return SessionConfigUpdateResult{
		AppliedLive:   true,
		ConfigOptions: opts,
	}, nil
}
