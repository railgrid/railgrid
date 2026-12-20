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
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerclient "github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// EdgeWorkspaceSettingKey is stored inside session.settings and kept distinct
// from session.settings.folder (which groups threads in the sidebar).
const EdgeWorkspaceSettingKey = "edgeWorkspace"

// EdgeWorkspaceSetting describes the local folder(s) bound to a harness thread.
type EdgeWorkspaceSetting struct {
	PrimaryFolderID     string   `json:"primaryFolderId"`
	AdditionalFolderIDs []string `json:"additionalFolderIds,omitempty"`
	FolderSetID         string   `json:"folderSetId,omitempty"`
	Mode                string   `json:"mode,omitempty"` // "worktree" | "direct"
	BaseRef             string   `json:"baseRef,omitempty"`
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
	if kind != "LinuxServer" && kind != "MacOSServer" {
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
			return nil, "", fmt.Errorf("folder set %q is not configured on edge %s", setting.FolderSetID, edgeName)
		}
		primaryID = matched.PrimaryFolderID
		additionalIDs = append([]string(nil), matched.AdditionalFolderIDs...)
	}
	if primaryID == "" {
		return nil, "", fmt.Errorf("folder workspace requires a primaryFolderId or valid folderSetId")
	}

	specByID := make(map[string]edgesv1alpha1.EdgeFolderSpec, len(decoded.Spec.Folders))
	for _, f := range decoded.Spec.Folders {
		specByID[f.ID] = f
	}
	statusByID := make(map[string]edgesv1alpha1.EdgeFolderStatus, len(decoded.Status.Folders))
	for _, s := range decoded.Status.Folders {
		statusByID[s.ID] = s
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
		mode = string(primaryStatus.DefaultMode)
		if mode == "" {
			mode = string(edgesv1alpha1.EdgeFolderModeWorktree)
		}
	}
	if mode != string(edgesv1alpha1.EdgeFolderModeWorktree) && mode != string(edgesv1alpha1.EdgeFolderModeDirect) {
		return nil, "", fmt.Errorf("unsupported folder workspace mode %q (use worktree or direct)", mode)
	}
	if mode == string(edgesv1alpha1.EdgeFolderModeDirect) && !primaryStatus.AllowDirect {
		return nil, "", fmt.Errorf("folder %q on edge %s does not allow direct in-place mode", primaryID, edgeName)
	}

	// Dedupe additional folder IDs and verify readiness.
	cleanAdditional := make([]string, 0, len(additionalIDs))
	for _, addID := range additionalIDs {
		if addID == primaryID || slices.Contains(cleanAdditional, addID) {
			continue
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
		if mode == string(edgesv1alpha1.EdgeFolderModeDirect) && !st.AllowDirect {
			return nil, "", fmt.Errorf("additional folder %q on edge %s does not allow direct in-place mode", addID, edgeName)
		}
		cleanAdditional = append(cleanAdditional, addID)
	}

	req := &runner.FolderWorkspaceRequest{
		PrimaryFolderID:     primaryID,
		AdditionalFolderIDs: cleanAdditional,
		Mode:                mode,
		BaseRef:             strings.TrimSpace(setting.BaseRef),
	}

	label := primaryID
	if sp, ok := specByID[primaryID]; ok && strings.TrimSpace(sp.DisplayName) != "" {
		label = fmt.Sprintf("%s (%s)", sp.DisplayName, primaryID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are working directly in local repository workspace(s) on edge %q.\n", edgeName)
	if mode == string(edgesv1alpha1.EdgeFolderModeWorktree) {
		fmt.Fprintf(&b, "- Primary working directory: %s (isolated per-thread git worktree; changes stay on a dedicated railgrid/* branch).\n", label)
	} else {
		fmt.Fprintf(&b, "- Primary working directory: %s (direct in-place mode; edits modify the live local checkout directly).\n", label)
	}
	if len(cleanAdditional) > 0 {
		b.WriteString("- Additional attached folders:\n")
		for _, addID := range cleanAdditional {
			addLabel := addID
			if sp, ok := specByID[addID]; ok && strings.TrimSpace(sp.DisplayName) != "" {
				addLabel = fmt.Sprintf("%s (%s)", sp.DisplayName, addID)
			}
			fmt.Fprintf(&b, "  - %s\n", addLabel)
		}
	}
	b.WriteString("Edit files, run tests, and use git directly in these local folder(s). Do NOT scaffold or create a Railgrid App Studio Project unless the user explicitly asks to switch to one.")
	return req, b.String(), nil
}

// SessionWorkspaceGitStatusResponse is returned by GET agents/{name}/workspace/{sessionId}/git/status.
type SessionWorkspaceGitStatusResponse struct {
	WorkspaceKey    string                      `json:"workspaceKey"`
	Mode            string                      `json:"mode"`
	PrimaryFolderID string                      `json:"primaryFolderId"`
	Folders         []runner.WorkspaceGitStatus `json:"folders"`
}

// ErrWorkspaceNotBound marks a session that has no edgeWorkspace binding.
var ErrWorkspaceNotBound = fmt.Errorf("session is not bound to a local edge folder workspace")

// ErrWorkspaceDirectMode refuses destructive worktree removal on direct checkouts.
var ErrWorkspaceDirectMode = fmt.Errorf("cannot discard a direct in-place folder workspace")

func (a *Adapter) sessionRunnerClient(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) (*runnerclient.Client, agentsv1alpha1.HarnessEdgeRef, error) {
	if agent == nil || agent.Spec.Runtime.Harness == nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("agent is not a harness agent")
	}
	if a.addons == nil || a.hooks.Identities == nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("runner client is not configured on this server")
	}
	h := agent.Spec.Runtime.Harness
	token, _, err := a.hooks.Identities.Mint(ctx, cluster, agent)
	if err != nil {
		return nil, agentsv1alpha1.HarnessEdgeRef{}, fmt.Errorf("minting agent token: %w", err)
	}
	ref := runnerclient.EdgeRef{Cluster: cluster, Kind: h.EdgeRef.Kind, Edge: h.EdgeRef.Name}
	// Determine harness name from agent's primary model if possible; fall back to probing via model lookup.
	c, err := a.hooks.workspace(ctx, cluster)
	if err == nil {
		modelName := strings.TrimSpace(h.ModelRef.Name)
		if modelName != "" {
			var m unstructured.Unstructured
			m.SetGroupVersionKind(schema.GroupVersionKind{Group: "ai.railgrid.ai", Version: "v1alpha1", Kind: "Model"})
			if gErr := c.Get(ctx, types.NamespacedName{Name: modelName}, &m); gErr == nil {
				provName, _, _ := unstructured.NestedString(m.Object, "spec", "providerRef", "name")
				if provName != "" {
					var p unstructured.Unstructured
					p.SetGroupVersionKind(schema.GroupVersionKind{Group: "ai.railgrid.ai", Version: "v1alpha1", Kind: "ModelProvider"})
					if pErr := c.Get(ctx, types.NamespacedName{Name: provName}, &p); pErr == nil {
						pType, _, _ := unstructured.NestedString(p.Object, "spec", "type")
						switch pType {
						case "claude-code":
							ref.Harness = "claude"
						case "codex":
							ref.Harness = "codex"
						case "antigravity":
							ref.Harness = "antigravity"
						}
					}
				}
			}
		}
	}
	if ref.Harness == "" {
		return nil, h.EdgeRef, fmt.Errorf("could not determine harness name for agent %s", agent.Name)
	}
	rc, err := runnerclient.New(a.addons.workspace(cluster, token), ref)
	if err != nil {
		return nil, h.EdgeRef, err
	}
	return rc, h.EdgeRef, nil
}

func (a *Adapter) sessionWorkspaceCoords(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string) (workspaceKey, mode string, primaryID string, folderIDs []string, err error) {
	session, err := a.store.GetSession(ctx, scope, viewer, sessionID)
	if err != nil {
		return "", "", "", nil, err
	}
	ew, ok := EdgeWorkspaceFromSettings(session.Settings)
	if !ok {
		return "", "", "", nil, ErrWorkspaceNotBound
	}
	if rec, hasRec := EdgeWorkspaceReceiptFromState(session.RuntimeState); hasRec {
		workspaceKey = rec.WorkspaceKey
		mode = rec.Mode
		primaryID = rec.PrimaryFolderID
		folderIDs = append(folderIDs, rec.PrimaryFolderID)
		for _, f := range rec.AdditionalFolders {
			if f.ID != "" && !slices.Contains(folderIDs, f.ID) {
				folderIDs = append(folderIDs, f.ID)
			}
		}
	} else {
		workspaceKey = ""
		mode = ew.Mode
		if mode == "" {
			mode = "worktree"
		}
		primaryID = ew.PrimaryFolderID
		if primaryID != "" {
			folderIDs = append(folderIDs, primaryID)
		}
		for _, id := range ew.AdditionalFolderIDs {
			if id != "" && !slices.Contains(folderIDs, id) {
				folderIDs = append(folderIDs, id)
			}
		}
	}
	if workspaceKey == "" {
		var outer struct {
			Harness struct {
				TaskID string `json:"taskID"`
			} `json:"harness"`
		}
		if err := json.Unmarshal(session.RuntimeState, &outer); err == nil && outer.Harness.TaskID != "" {
			workspaceKey = outer.Harness.TaskID
		}
	}
	return workspaceKey, mode, primaryID, folderIDs, nil
}

// SessionWorkspaceGitStatus reads live git status across all folders bound to sessionID.
func (a *Adapter) SessionWorkspaceGitStatus(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) (SessionWorkspaceGitStatusResponse, error) {
	workspaceKey, mode, primaryID, folderIDs, err := a.sessionWorkspaceCoords(ctx, scope, viewer, sessionID)
	if err != nil {
		return SessionWorkspaceGitStatusResponse{}, err
	}
	if len(folderIDs) == 0 && primaryID == "" {
		// Resolve folder set from edge spec if session hasn't run a turn yet.
		session, gErr := a.store.GetSession(ctx, scope, viewer, sessionID)
		if gErr == nil {
			if ew, ok := EdgeWorkspaceFromSettings(session.Settings); ok && ew.FolderSetID != "" {
				if ws, wErr := a.hooks.workspace(ctx, cluster); wErr == nil && agent.Spec.Runtime.Harness != nil {
					if req, _, rErr := resolveEdgeFolderWorkspace(ctx, ws, agent.Spec.Runtime.Harness.EdgeRef, ew); rErr == nil {
						primaryID = req.PrimaryFolderID
						mode = req.Mode
						folderIDs = append([]string{req.PrimaryFolderID}, req.AdditionalFolderIDs...)
					}
				}
			}
		}
	}
	out := SessionWorkspaceGitStatusResponse{
		WorkspaceKey:    workspaceKey,
		Mode:            mode,
		PrimaryFolderID: primaryID,
		Folders:         make([]runner.WorkspaceGitStatus, 0, len(folderIDs)),
	}
	if workspaceKey == "" {
		if mode != "direct" {
			return out, nil
		}
		workspaceKey = "direct"
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return SessionWorkspaceGitStatusResponse{}, err
	}
	for _, id := range folderIDs {
		st, sErr := rc.FolderGitStatus(ctx, workspaceKey, id, mode)
		if sErr != nil {
			return out, sErr
		}
		out.Folders = append(out.Folders, st)
	}
	return out, nil
}

// SessionWorkspaceGitDiff reads a bounded unified diff for one folder/file of sessionID.
func (a *Adapter) SessionWorkspaceGitDiff(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID, folderID, relPath, diffScope string) (runner.WorkspaceGitDiff, error) {
	workspaceKey, mode, primaryID, folderIDs, err := a.sessionWorkspaceCoords(ctx, scope, viewer, sessionID)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	if folderID == "" {
		folderID = primaryID
	}
	if !slices.Contains(folderIDs, folderID) {
		return runner.WorkspaceGitDiff{}, fmt.Errorf("folder %q is not bound to session %q", folderID, sessionID)
	}
	if diffScope == "" {
		diffScope = "working"
	}
	if workspaceKey == "" {
		if mode != "direct" {
			return runner.WorkspaceGitDiff{FolderID: folderID, Path: relPath, Scope: diffScope}, nil
		}
		workspaceKey = "direct"
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return runner.WorkspaceGitDiff{}, err
	}
	return rc.FolderGitDiff(ctx, workspaceKey, folderID, mode, relPath, diffScope)
}

// DiscardSessionWorkspace deletes the managed git worktree(s) for sessionID.
// Direct in-place workspaces are always refused.
func (a *Adapter) DiscardSessionWorkspace(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, cluster string, agent *agentsv1alpha1.Agent, sessionID string) error {
	workspaceKey, mode, _, _, err := a.sessionWorkspaceCoords(ctx, scope, viewer, sessionID)
	if err != nil {
		return err
	}
	if mode == "direct" {
		return ErrWorkspaceDirectMode
	}
	if workspaceKey == "" {
		return nil
	}
	rc, _, err := a.sessionRunnerClient(ctx, cluster, agent)
	if err != nil {
		return err
	}
	return rc.DeleteFolderWorkspace(ctx, workspaceKey)
}
