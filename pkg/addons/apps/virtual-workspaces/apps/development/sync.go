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

package development

// sync-development: the working copy, routed to each development component
// by its directory and posted to the component's development agent through
// infrastructure's sync verb, under the source-revision fence the agent
// checks.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	componentSyncTimeout = 5 * time.Minute
	syncTimeout          = 10 * time.Minute
	syncErrorMaxBytes    = 4096

	// maxTextBytes is the largest text file a sync carries, matching the
	// workspace and commit ceilings (2 MiB).
	maxTextBytes = workspace.MaxTextFileBytes
	// maxFiles is the most files a working copy snapshot or sync carries.
	// Raised from 500 to support real Tier 2 monorepo closures (app + shared packages).
	maxFiles = 5000
	// binaryFileMaxBytes bounds one binary file.
	binaryFileMaxBytes = 25 << 20
	// bundleMaxBytes and bundleMaxFiles bound the decoded bytes and the files
	// of one sync, as the development agent does.
	bundleMaxBytes = 48 << 20
	bundleMaxFiles = 5000
	// encodingBase64 marks a binary file on the wire.
	encodingBase64 = "base64"
)

// syncResendPause is the wait before a sync cut off on the way (504) is sent
// again; a variable so tests shorten it.
var syncResendPause = time.Second

// Why a file did not reach a component, in its result's "skipped" list.
const (
	// skipBinaryUnsupported is a binary file for a component whose agent
	// does not take base64.
	skipBinaryUnsupported = "binary-unsupported"
	// skipTooLarge is a file over the per-file bound.
	skipTooLarge = "too-large"
	// skipSyncLimit is a binary that would take one sync past the agent's
	// total size or file count.
	skipSyncLimit = "sync-limit"
)

// syncFile is one file of a sync. Encoding is empty for UTF-8 text and
// "base64" for a binary, which only an agent that says it takes base64 gets.
type syncFile struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

type syncRequest struct {
	Files          []syncFile `json:"files"`
	DeletedPaths   []string   `json:"deletePaths,omitempty"`
	SourceRevision uint64     `json:"sourceRevision"`
	// An agent requires exactly one digest field alongside the revision:
	// sourceDigest for a full working copy (pruning removed managed files),
	// explicitSourceDigest when files were skipped so they are preserved.
	SourceDigest         string             `json:"sourceDigest,omitempty"`
	ExplicitSourceDigest string             `json:"explicitSourceDigest,omitempty"`
	Restart              string             `json:"restart,omitempty"`
	Mode                 string             `json:"mode,omitempty"`
	BaseRevision         uint64             `json:"baseRevision,omitempty"`
	BaseDigest           string             `json:"baseDigest,omitempty"`
	RuntimeConfig        *syncRuntimeConfig `json:"runtimeConfig,omitempty"`
}

// agentCapabilities records what a component's dev agent reports on /status.
type agentCapabilities struct {
	Base64         bool
	Delta          bool
	SourceRevision uint64
	SourceDigest   string
	AppDir         string
	ConfigDigest   string
}

type skippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// SyncResponse is what sync-development answers.
type SyncResponse struct {
	Target Target `json:"target"`
	// Development is what the sync left in the Project's status: the
	// revision the sandbox runs, the agents' offsets.
	Development *appsv1alpha1.ProjectDevelopmentStatus `json:"development,omitempty"`
}

type snapshot struct {
	Files          []syncFile
	BinaryFiles    []syncFile
	BinaryPaths    []string
	BinarySizes    map[string]int64
	OversizedPaths []string
	DeletedPaths   []string
	SourceRevision uint64
}

// preconditionError is a sync refused before the sandbox was reached: the
// working copy has to change for it to succeed. It is answered 422.
type preconditionError struct{ msg string }

func (e *preconditionError) Error() string { return e.msg }

// Is makes a precondition failure an ErrRefused.
func (e *preconditionError) Is(target error) bool { return target == ErrRefused }

// partialError is a sync some components accepted before a later one, or the
// checkpoint, failed. Replaying it would hide a partial change behind a
// transient-looking error, so it is not retryable.
type partialError struct {
	AppliedComponents []string
	Stage             string
	Checkpoint        bool
	Err               error
}

func (e *partialError) Error() string {
	if e.Checkpoint {
		return fmt.Sprintf("development components %s accepted the workspace, but preview checkpointing failed: %v", strings.Join(e.AppliedComponents, ", "), e.Err)
	}
	return fmt.Sprintf("development components %s accepted the workspace before %s failed: %v", strings.Join(e.AppliedComponents, ", "), e.Stage, e.Err)
}

func (e *partialError) Unwrap() error { return e.Err }

// syncHTTPError keeps the status the sandbox answered a sync with.
type syncHTTPError struct {
	component string
	status    int
	detail    string
}

func (e *syncHTTPError) Error() string {
	return fmt.Sprintf("component %s sync returned %d: %s", e.component, e.status, e.detail)
}

// Is makes HTTP 413 (payload too large) an ErrRefused so the controller stops
// retrying an oversized payload until the project changes.
func (e *syncHTTPError) Is(target error) bool {
	return target == ErrRefused && e.status == http.StatusRequestEntityTooLarge
}

// syncError is the status a sync failure is answered with. What the caller
// has to fix (no toolchain manifest, nothing under a component directory, a
// payload the sandbox refused) is 4xx with the reason; only a sandbox that
// could not be reached, or failed, is a gateway error.
func syncError(err error) *verbs.Error {
	var verr *verbs.Error
	if errors.As(err, &verr) {
		return verr
	}
	var partial *partialError
	if errors.As(err, &partial) {
		if partial.Checkpoint {
			return verbs.Errorf(http.StatusInternalServerError, "InternalError", "%s", err.Error())
		}
		return verbs.Errorf(http.StatusBadGateway, "BadGateway", "%s", err.Error())
	}
	switch {
	case errors.Is(err, errOperationTargetChanged):
		return operationConflict()
	case errors.Is(err, ErrSourceUnavailable):
		return verbs.Errorf(http.StatusServiceUnavailable, "WorkspaceSourceUnavailable", "%s", err.Error())
	case errors.Is(err, errInstanceReplacing):
		return verbs.Errorf(http.StatusConflict, "Conflict", "%s", err.Error())
	}
	var precondition *preconditionError
	if errors.As(err, &precondition) {
		return verbs.Errorf(http.StatusUnprocessableEntity, "UnprocessableEntity", "%s", err.Error())
	}
	var rejected *syncHTTPError
	if errors.As(err, &rejected) {
		switch rejected.status {
		case http.StatusConflict:
			return verbs.Errorf(http.StatusConflict, "Conflict", "%s", err.Error())
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return verbs.Errorf(http.StatusUnprocessableEntity, "UnprocessableEntity", "%s", err.Error())
		case http.StatusRequestEntityTooLarge:
			return verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "%s", err.Error())
		}
	}
	if apierrors.IsNotFound(err) {
		return verbs.Errorf(http.StatusNotFound, "NotFound", "%s", err.Error())
	}
	return verbs.Errorf(http.StatusBadGateway, "BadGateway", "%s", err.Error())
}

// sync posts the working copy to every development component of target.
// It returns the revision it synced; offsets are raised as the agents
// renumber.
func (s *server) sync(ctx context.Context, reader client.Reader, rt sandbox, scope Scope, p *appsv1alpha1.Project, target Target, offsets revisions) (json.RawMessage, uint64, error) {
	release, err := s.operations.acquire(ctx, scope)
	if err != nil {
		return nil, 0, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	// What waited for the operation acts on the Project as it is now.
	current, err := refreshProject(ctx, reader, p)
	if err != nil {
		return nil, 0, err
	}
	if p.Spec.Template != nil && current.Spec.Template == nil {
		return nil, 0, fmt.Errorf("%w: project no longer has a development template", errOperationTargetChanged)
	}
	if current.Spec.Template != nil {
		if target, err = resolveTarget(ctx, reader, current); err != nil {
			return nil, 0, err
		}
	}
	p = current
	var swScope workspace.SourceWorkspaceScope
	swName := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if swName != "" {
		if reader == nil {
			return nil, 0, fmt.Errorf("read SourceWorkspace %q: no client reader configured", swName)
		}
		sw := &appsv1alpha1.SourceWorkspace{}
		if getErr := reader.Get(ctx, client.ObjectKey{Name: swName}, sw); getErr != nil {
			return nil, 0, fmt.Errorf("read SourceWorkspace %q: %w", swName, getErr)
		}
		if sw.UID == "" {
			return nil, 0, fmt.Errorf("SourceWorkspace %q has an empty UID", swName)
		}
		scope.SourceWorkspaceName = sw.Name
		scope.SourceWorkspaceUID = string(sw.UID)
		swScope = workspace.SourceWorkspaceScope{Cluster: scope.Cluster, Name: sw.Name, UID: string(sw.UID)}
	}
	closureCfg := ProjectClosureConfig(p)

	var (
		origin                SourceChange
		snap                  snapshot
		binaryComponents      map[string]bool
		overBoundsByComponent map[string][]string
		ready                 bool
	)
	for attempt := 0; attempt < 3; attempt++ {
		snap, err = s.readSnapshot(ctx, scope, closureCfg)
		if err != nil {
			return nil, 0, err
		}
		if isMonorepoClosure(closureCfg) {
			closureCfg.RootManifests = detectRootManifests(snap.Files)
		}
		binaryComponents = s.binaryComponentsForClosure(ctx, rt, scope, target, snap.BinaryPaths, closureCfg)
		routedText := routeClosureFiles(snap.Files, target.Components, closureCfg)
		routedBinaryPaths := routeClosureFiles(pathEntries(snap.BinaryPaths), target.Components, closureCfg)
		overBoundsByComponent = map[string][]string{}
		eligibleSet := map[string]struct{}{}
		for _, component := range target.sortedComponents() {
			if !binaryComponents[component] {
				continue
			}
			componentInfo := target.Components[component]
			candidates := make([]binaryCandidate, 0, len(routedBinaryPaths[component]))
			fullPaths := make(map[string]string, len(routedBinaryPaths[component]))
			for _, binary := range routedBinaryPaths[component] {
				fullPath := binary.Path
				if !isMonorepoClosure(closureCfg) {
					fullPath = path.Join(componentInfo.WorkspacePath, binary.Path)
				}
				size, ok := snap.BinarySizes[fullPath]
				if !ok {
					continue
				}
				candidates = append(candidates, binaryCandidate{Path: binary.Path, DecodedSize: binaryDecodedSize(size)})
				fullPaths[binary.Path] = fullPath
			}
			selected, dropped := selectBinaryPaths(routedText[component], candidates)
			overBoundsByComponent[component] = dropped
			for _, relativePath := range selected {
				eligibleSet[fullPaths[relativePath]] = struct{}{}
			}
		}
		eligible := make([]string, 0, len(eligibleSet))
		for filePath := range eligibleSet {
			eligible = append(eligible, filePath)
		}
		sort.Strings(eligible)
		if len(eligible) > 0 {
			snap.BinaryFiles, err = s.readBinaryFiles(ctx, scope, snap.SourceRevision, eligible)
			if errors.Is(err, ErrRevisionChanged) {
				continue
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if moved, err := s.revisionMoved(ctx, scope, snap.SourceRevision); err != nil {
			return nil, 0, err
		} else if moved {
			continue
		}
		origin = SourceChange{SourceRevision: snap.SourceRevision}
		change, err := s.opts.SourceTree.LastSourceChange(ctx, scope)
		if err != nil {
			return nil, 0, fmt.Errorf("read workspace source provenance for revision %d: %w", snap.SourceRevision, err)
		}
		if change != nil && change.SourceRevision == snap.SourceRevision {
			origin = *change
		} else if change != nil && change.SourceRevision > snap.SourceRevision {
			continue
		}
		if moved, err := s.revisionMoved(ctx, scope, snap.SourceRevision); err != nil {
			return nil, 0, err
		} else if moved {
			continue
		}
		ready = true
		break
	}
	if !ready {
		return nil, 0, ErrRevisionChanged
	}
	if err := validateInstance(ctx, reader, target); err != nil {
		return nil, 0, err
	}
	instUID := ""
	if inst, instErr := readInstance(ctx, reader, target); instErr == nil {
		instUID = string(inst.GetUID())
	}

	// Route files using repo-relative closure layout for monorepo projects,
	// preserving legacy prefix-stripping behavior when path=="." and no
	// includePaths/rootManifests exist.
	routed := routeClosureFiles(snap.Files, target.Components, closureCfg)
	routedBinaries := routeClosureFiles(snap.BinaryFiles, target.Components, closureCfg)
	routedBinaryPaths := routeClosureFiles(pathEntries(snap.BinaryPaths), target.Components, closureCfg)
	routedOversized := routeClosureFiles(pathEntries(snap.OversizedPaths), target.Components, closureCfg)
	routedDeleted := routeClosureDeletedPaths(snap.DeletedPaths, target.Components, closureCfg)
	// A working copy whose files are all outside every component would
	// "succeed" and ship nothing: the app never starts and nothing says why.
	if len(snap.Files) > 0 && countRouted(routed) == 0 {
		return nil, 0, &preconditionError{msg: fmt.Sprintf(
			"none of the %d workspace files are under a development component directory (%s); application source must live under those directories to reach the development sandbox",
			len(snap.Files), target.componentWorkspacePathSummary())}
	}
	if err := validateToolchainsForClosure(routed, target.Components, closureCfg); err != nil {
		return nil, 0, err
	}
	closureTree, hasClosureTree := s.opts.SourceTree.(ClosureSourceTree)
	canTryDelta := hasClosureTree && swName != "" && swScope.UID != "" &&
		isMonorepoClosure(closureCfg) &&
		p.Status.Development != nil &&
		instUID != "" &&
		p.Status.Development.InstanceUID == instUID &&
		p.Status.Development.SyncedRevision > 0
	results := map[string]json.RawMessage{}
	var applied []string
	for _, component := range target.sortedComponents() {
		files := routed[component]
		overBounds := overBoundsByComponent[component]
		if binaryComponents[component] {
			if len(overBounds) > 0 {
				klog.FromContext(ctx).Info("Binary files exceed one sync's bounds and were not sent", "project", p.Name, "component", component, "paths", overBounds)
			}
			files = append(append([]syncFile(nil), files...), routedBinaries[component]...)
		}
		skipped := componentSkipped(
			entryPaths(routedBinaryPaths[component]),
			entryPaths(routedOversized[component]),
			overBounds,
			binaryComponents[component])
		digest := syncDigest(files)
		targetRef := ref{Name: target.ResourceName, Component: component}
		var (
			caps    agentCapabilities
			capsErr error
		)
		capsRequired := isMonorepoClosure(closureCfg) || hasRuntimeOverrides(closureCfg) || p.Status.Development != nil
		if canTryDelta || capsRequired {
			caps, capsErr = s.readAgentCapabilities(ctx, rt, scope, targetRef)
			if capsErr != nil {
				if capsRequired {
					err = fmt.Errorf("read component %q capabilities: %w", component, capsErr)
					if len(applied) > 0 {
						return nil, 0, &partialError{AppliedComponents: applied, Stage: "sync component " + component, Err: err}
					}
					return nil, 0, err
				}
				klog.FromContext(ctx).V(1).Info("Unable to read component capabilities; proceeding without delta sync", "project", p.Name, "component", component, "err", capsErr)
			}
		}
		capsOK := capsErr == nil && (canTryDelta || capsRequired)
		agentSupportsRuntimeCfg := capsOK && (caps.Delta || caps.ConfigDigest != "")
		if capsOK && !agentSupportsRuntimeCfg && (isMonorepoClosure(closureCfg) || hasRuntimeOverrides(closureCfg)) {
			err = &preconditionError{msg: fmt.Sprintf(
				"component %q runs an older dev-agent that does not support monorepo closures or development overrides; upgrade or recreate the development sandbox",
				component)}
			if len(applied) > 0 {
				return nil, 0, &partialError{AppliedComponents: applied, Stage: "sync component " + component, Err: err}
			}
			return nil, 0, err
		}
		rtCfg := runtimeConfigForComponent(closureCfg, target.Components[component], agentSupportsRuntimeCfg)
		fullReq := syncRequest{
			Files:         files,
			DeletedPaths:  routedDeleted[component],
			Restart:       "auto",
			RuntimeConfig: rtCfg,
		}
		if rtCfg != nil {
			fullReq.Mode = syncModeFull
		}
		if len(skipped) > 0 {
			fullReq.ExplicitSourceDigest = digest
		} else {
			fullReq.SourceDigest = digest
		}
		var (
			body []byte
			sent bool
		)
		if canTryDelta && capsOK && caps.Delta && caps.SourceRevision > 0 && caps.SourceDigest != "" {
			wsClosure := toWorkspaceClosure(closureCfg)
			delta, deltaErr := closureTree.ReadClosureDelta(ctx, scope, swScope, uint64(p.Status.Development.SyncedRevision), "", wsClosure)
			if deltaErr == nil && !delta.FullRequired {
				if moved, moveErr := s.revisionMoved(ctx, scope, snap.SourceRevision); moveErr != nil {
					if len(applied) > 0 {
						return nil, 0, &partialError{AppliedComponents: applied, Stage: "sync component " + component, Err: moveErr}
					}
					return nil, 0, moveErr
				} else if moved {
					if len(applied) > 0 {
						return nil, 0, &partialError{AppliedComponents: applied, Stage: "sync component " + component, Err: ErrRevisionChanged}
					}
					return nil, 0, ErrRevisionChanged
				}
				binaryByPath := make(map[string]syncFile, len(routedBinaries[component]))
				for _, bf := range routedBinaries[component] {
					binaryByPath[bf.Path] = bf
				}
				skippedSet := make(map[string]bool, len(skipped))
				for _, sf := range skipped {
					skippedSet[sf.Path] = true
				}
				deltaFiles := make([]syncFile, 0, len(delta.Changed))
				deltaBinaryFallback := false
				for _, cf := range delta.Changed {
					if skippedSet[cf.Path] {
						continue
					}
					if bf, isBin := binaryByPath[cf.Path]; isBin {
						deltaFiles = append(deltaFiles, bf)
						continue
					}
					if workspace.IsBinaryContent([]byte(cf.Content)) {
						deltaBinaryFallback = true
						break
					}
					deltaFiles = append(deltaFiles, syncFile{Path: cf.Path, Content: cf.Content})
				}
				if !deltaBinaryFallback {
					deltaDeleted := append([]string(nil), delta.Deleted...)
					sort.Strings(deltaDeleted)
					deltaReq := syncRequest{
						Mode:          syncModeDelta,
						BaseRevision:  caps.SourceRevision,
						BaseDigest:    caps.SourceDigest,
						Files:         deltaFiles,
						DeletedPaths:  deltaDeleted,
						Restart:       "auto",
						RuntimeConfig: rtCfg,
					}
					if len(skipped) > 0 {
						deltaReq.ExplicitSourceDigest = digest
					} else {
						deltaReq.SourceDigest = digest
					}
					body, err = s.postComponentSyncWithFallback(ctx, rt, offsets, targetRef, snap.SourceRevision, deltaReq, &fullReq)
					sent = true
					if err == nil {
						klog.FromContext(ctx).Info("Synced development component", "project", p.Name, "component", component, "mode", syncModeDelta, "revision", snap.SourceRevision, "changed", len(deltaFiles), "deleted", len(deltaDeleted))
					}
				}
			}
		}
		if !sent {
			body, err = s.postComponentSync(ctx, rt, offsets, targetRef, snap.SourceRevision, fullReq)
			if err == nil {
				klog.FromContext(ctx).Info("Synced development component", "project", p.Name, "component", component, "mode", syncModeFull, "revision", snap.SourceRevision, "files", len(fullReq.Files), "deleted", len(fullReq.DeletedPaths))
			}
		}
		if err != nil {
			if len(applied) > 0 {
				return nil, 0, &partialError{AppliedComponents: applied, Stage: "sync component " + component, Err: err}
			}
			return nil, 0, err
		}
		applied = append(applied, component)
		results[component] = withSkipped(body, skipped)
	}
	aggregated, err := json.Marshal(results)
	if err != nil {
		if len(applied) > 0 {
			return nil, 0, &partialError{AppliedComponents: applied, Stage: "build sync result", Err: err}
		}
		return nil, 0, err
	}
	if err := s.opts.SourceTree.RecordPreviewCheckpoint(ctx, scope, origin); err != nil {
		return nil, 0, &partialError{AppliedComponents: applied, Stage: "record preview checkpoint", Checkpoint: true, Err: err}
	}
	return aggregated, origin.SourceRevision, nil
}

// revisionMoved reports whether the working copy is no longer at revision.
func (s *server) revisionMoved(ctx context.Context, scope Scope, revision uint64) (bool, error) {
	current, err := s.opts.SourceTree.SourceRevision(ctx, scope)
	if err != nil {
		return false, err
	}
	return current != revision, nil
}

// readSnapshot reads the working copy's text files, and the paths and sizes
// of its binaries, at one revision.
func (s *server) readSnapshot(ctx context.Context, scope Scope, closureCfg ClosureConfig) (snapshot, error) {
	for attempt := 0; attempt < 3; attempt++ {
		before, err := s.opts.SourceTree.SourceRevision(ctx, scope)
		if err != nil {
			return snapshot{}, err
		}
		snap, err := s.readSnapshotOnce(ctx, scope, before, closureCfg)
		if errors.Is(err, ErrRevisionChanged) {
			continue
		}
		if err != nil {
			return snapshot{}, err
		}
		if moved, err := s.revisionMoved(ctx, scope, before); err != nil {
			return snapshot{}, err
		} else if !moved {
			return snap, nil
		}
	}
	return snapshot{}, ErrRevisionChanged
}

func (s *server) readSnapshotOnce(ctx context.Context, scope Scope, revision uint64, closureCfg ClosureConfig) (snapshot, error) {
	var (
		tree Tree
		err  error
	)
	if isMonorepoClosure(closureCfg) {
		if ft, ok := s.opts.SourceTree.(FilteredSourceTree); ok {
			tree, err = ft.ReadFiltered(ctx, scope, maxTextBytes, func(relPath string) bool {
				return matchesComponentClosure(relPath, closureCfg, ".")
			})
		} else {
			tree, err = s.opts.SourceTree.Read(ctx, scope, maxTextBytes)
		}
	} else {
		tree, err = s.opts.SourceTree.Read(ctx, scope, maxTextBytes)
	}
	if err != nil {
		return snapshot{}, err
	}
	if tree.Truncated {
		return snapshot{}, fmt.Errorf("workspace snapshot exceeds the %d-file limit", maxFiles)
	}
	if tree.SourceRevision != revision {
		return snapshot{}, ErrRevisionChanged
	}
	snap := snapshot{SourceRevision: tree.SourceRevision, BinarySizes: map[string]int64{}}
	present := make(map[string]struct{}, len(tree.Files))
	for _, file := range tree.Files {
		present[file.Path] = struct{}{}
		if file.Binary {
			snap.BinaryPaths = append(snap.BinaryPaths, file.Path)
			if file.Size > binaryFileMaxBytes {
				snap.OversizedPaths = append(snap.OversizedPaths, file.Path)
				continue
			}
			snap.BinarySizes[file.Path] = file.Size
			continue
		}
		if file.Truncated {
			snap.OversizedPaths = append(snap.OversizedPaths, file.Path)
			continue
		}
		snap.Files = append(snap.Files, syncFile{Path: file.Path, Content: file.Content})
	}
	deletions, err := s.opts.SourceTree.SourceDeletions(ctx, scope, revision)
	if err != nil {
		return snapshot{}, err
	}
	deleted := []string{}
	for _, deletedPath := range deletions {
		if _, ok := present[deletedPath]; !ok {
			deleted = append(deleted, deletedPath)
		}
	}
	sort.Strings(deleted)
	snap.DeletedPaths = deleted
	return snap, nil
}

// readBinaryFiles reads the selected binaries at revision, as base64 entries.
func (s *server) readBinaryFiles(ctx context.Context, scope Scope, revision uint64, paths []string) ([]syncFile, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	selected := append([]string(nil), paths...)
	sort.Strings(selected)
	contents, err := s.opts.SourceTree.ReadBinary(ctx, scope, revision, selected, binaryFileMaxBytes)
	if err != nil {
		return nil, err
	}
	files := make([]syncFile, 0, len(selected))
	for _, filePath := range selected {
		data, ok := contents[filePath]
		if !ok {
			return nil, ErrRevisionChanged
		}
		files = append(files, syncFile{Path: filePath, Content: base64.StdEncoding.EncodeToString(data), Encoding: encodingBase64})
	}
	return files, nil
}

// postComponentSync sends one component's sync. The development agent also
// stamps revisions on syncs from elsewhere (the command line, an MCP
// dev_sync), which can move it past the working copy's revision; it then
// refuses the next sync with a 409. On that conflict the applied revision is
// read from the component's status, numbering continues from the one after
// it, and the sync is sent once more.
func (s *server) postComponentSync(ctx context.Context, rt sandbox, offsets revisions, target ref, workspaceRevision uint64, request syncRequest) ([]byte, error) {
	request.SourceRevision = offsets.mapped(target.Component, workspaceRevision)
	post := func() ([]byte, int, error) {
		payload, err := json.Marshal(request)
		if err != nil {
			return nil, 0, fmt.Errorf("encode %s sync payload: %w", target.Component, err)
		}
		body, status, err := rt.post(ctx, target, verbSync, payload, componentSyncTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("component %s: %w", target.Component, err)
		}
		return body, status, nil
	}
	body, status, err := post()
	if err != nil {
		return nil, err
	}
	// A sync that reloads dependencies can outlast one request through kcp,
	// which answers a request it does not know is long-running with a 504
	// after a minute. The agent applies a revision and digest once, so the
	// same sync is sent again until it is answered or the sync's own bound
	// passes.
	for resend := time.Now().Add(componentSyncTimeout); status == http.StatusGatewayTimeout && time.Now().Before(resend); {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(syncResendPause):
		}
		if body, status, err = post(); err != nil {
			return nil, err
		}
	}
	if status == http.StatusBadRequest && strings.Contains(string(body), "sourceRevision and sourceDigest must be supplied together") {
		return nil, &preconditionError{msg: fmt.Sprintf("component %s needs a dev agent that supports explicit sync deletions", target.Component)}
	}
	if status == http.StatusConflict && revisionConflict(body) {
		if applied, ok := appliedRevision(ctx, rt, target); ok && applied >= request.SourceRevision {
			request.SourceRevision = applied + 1
			offsets.adopt(target.Component, workspaceRevision, request.SourceRevision)
			if body, status, err = post(); err != nil {
				return nil, err
			}
		}
	}
	if err := validateSyncResponse(target.Component, status, body); err != nil {
		return nil, err
	}
	var synced struct {
		SourceRevision uint64 `json:"sourceRevision"`
	}
	if json.Unmarshal(body, &synced) == nil && synced.SourceRevision > request.SourceRevision {
		offsets.adopt(target.Component, workspaceRevision, synced.SourceRevision)
	}
	return body, nil
}

// revisionConflict recognizes the agent's two revision-fence refusals, the
// only 409s a renumbered retry can fix.
func revisionConflict(body []byte) bool {
	detail := strings.ToLower(string(body))
	return strings.Contains(detail, "older than the applied revision") ||
		strings.Contains(detail, "already applied with a different digest")
}

// resyncRequired reports whether a 409/400 response asks the sender to fall
// back from an incremental delta sync to a full sync.
func resyncRequired(status int, body []byte) bool {
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(string(body)), "unsupported sync mode") {
		return true
	}
	if status != http.StatusConflict {
		return false
	}
	var parsed struct {
		ResyncRequired bool `json:"resyncRequired"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.ResyncRequired {
		return true
	}
	detail := strings.ToLower(string(body))
	return strings.Contains(detail, "resync required") || strings.Contains(detail, "baseline")
}

// postComponentSyncWithFallback sends a sync request (possibly mode:"delta")
// and automatically falls back to mode:"full" once if the dev agent reports a
// missing/mismatched delta baseline or does not support delta mode.
func (s *server) postComponentSyncWithFallback(ctx context.Context, rt sandbox, offsets revisions, target ref, workspaceRevision uint64, request syncRequest, fullFallback *syncRequest) ([]byte, error) {
	if request.Mode == syncModeDelta && fullFallback != nil {
		request.SourceRevision = offsets.mapped(target.Component, workspaceRevision)
		payload, err := json.Marshal(request)
		if err != nil {
			return nil, fmt.Errorf("encode %s delta sync payload: %w", target.Component, err)
		}
		body, status, err := rt.post(ctx, target, verbSync, payload, componentSyncTimeout)
		if err != nil {
			return nil, fmt.Errorf("component %s: %w", target.Component, err)
		}
		for resend := time.Now().Add(componentSyncTimeout); status == http.StatusGatewayTimeout && time.Now().Before(resend); {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(syncResendPause):
			}
			if body, status, err = rt.post(ctx, target, verbSync, payload, componentSyncTimeout); err != nil {
				return nil, fmt.Errorf("component %s: %w", target.Component, err)
			}
		}
		if resyncRequired(status, body) {
			klog.FromContext(ctx).Info("Delta sync requires full resync; retrying full sync", "instance", target.Name, "component", target.Component, "status", status)
			fallback := *fullFallback
			fallback.Mode = syncModeFull
			return s.postComponentSync(ctx, rt, offsets, target, workspaceRevision, fallback)
		}
		if status == http.StatusConflict && revisionConflict(body) {
			fallback := *fullFallback
			fallback.Mode = syncModeFull
			return s.postComponentSync(ctx, rt, offsets, target, workspaceRevision, fallback)
		}
		if err := validateSyncResponse(target.Component, status, body); err != nil {
			return nil, err
		}
		var synced struct {
			SourceRevision uint64 `json:"sourceRevision"`
		}
		if json.Unmarshal(body, &synced) == nil && synced.SourceRevision > request.SourceRevision {
			offsets.adopt(target.Component, workspaceRevision, synced.SourceRevision)
		}
		return body, nil
	}
	return s.postComponentSync(ctx, rt, offsets, target, workspaceRevision, request)
}

// appliedRevision is the component's applied source revision, from its
// status (the process verb); false when it is unreadable or has none.
func appliedRevision(ctx context.Context, rt sandbox, target ref) (uint64, bool) {
	body, status, err := rt.get(ctx, target, verbProcess, 16<<10)
	if err != nil || status < 200 || status >= 300 {
		return 0, false
	}
	var process struct {
		SourceRevision uint64 `json:"sourceRevision"`
	}
	if json.Unmarshal(body, &process) != nil || process.SourceRevision == 0 {
		return 0, false
	}
	return process.SourceRevision, true
}

func validateSyncResponse(component string, status int, body []byte) error {
	bounded := strings.TrimSpace(string(body))
	if len(bounded) > syncErrorMaxBytes {
		bounded = bounded[:syncErrorMaxBytes] + "..."
	}
	if status < 200 || status >= 300 {
		return &syncHTTPError{component: component, status: status, detail: bounded}
	}
	var result struct {
		ReloadError string `json:"reloadError,omitempty"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("component %s sync returned an invalid response: %w", component, err)
	}
	if failure := strings.TrimSpace(result.ReloadError); failure != "" {
		if len(failure) > syncErrorMaxBytes {
			failure = failure[:syncErrorMaxBytes] + "..."
		}
		return fmt.Errorf("component %s dependency reload failed: %s", component, failure)
	}
	return nil
}

// routeFiles groups files by component: a file under a component's
// directory goes to it with the prefix stripped. "." takes the whole working
// copy; a Template's directories never nest, so a file goes to one at most.
func routeFiles(files []syncFile, components map[string]templateinfo.Component) map[string][]syncFile {
	out := make(map[string][]syncFile, len(components))
	for component, comp := range components {
		wp := path.Clean(strings.TrimSpace(comp.WorkspacePath))
		if wp == "." {
			out[component] = files
			continue
		}
		prefix := wp + "/"
		for _, f := range files {
			if strings.HasPrefix(f.Path, prefix) {
				out[component] = append(out[component], syncFile{Path: strings.TrimPrefix(f.Path, prefix), Content: f.Content, Encoding: f.Encoding})
			}
		}
	}
	return out
}

// routeDeletedPaths routes removed paths like routeFiles. The agent takes
// them as a hint only; its own manifest decides what it removes.
func routeDeletedPaths(paths []string, components map[string]templateinfo.Component) map[string][]string {
	out := make(map[string][]string, len(components))
	for component, comp := range components {
		wp := path.Clean(strings.TrimSpace(comp.WorkspacePath))
		if wp == "." {
			out[component] = append([]string(nil), paths...)
			sort.Strings(out[component])
			continue
		}
		prefix := wp + "/"
		for _, raw := range paths {
			clean := path.Clean(strings.TrimSpace(raw))
			if strings.HasPrefix(clean, prefix) {
				out[component] = append(out[component], strings.TrimPrefix(clean, prefix))
			}
		}
		sort.Strings(out[component])
	}
	return out
}

// toolchainManifests names, per toolchain, the file its start command needs:
// without it the process exits, the port stays closed, and the app "looks
// up" while every request fails. A toolchain not here is not checked: the
// Template, not the add-on, knows what its sandbox can run.
var toolchainManifests = map[string]struct {
	Label string
	Files []string
	Hint  string
}{
	"node": {
		Label: "Node.js",
		Files: []string{"package.json"},
		Hint:  "commit a package.json whose \"dev\" or \"start\" script launches the server on $PORT",
	},
	"python": {
		Label: "Python",
		Files: []string{"requirements.txt", "pyproject.toml", "Pipfile", "setup.py"},
		Hint:  "commit a requirements.txt or pyproject.toml declaring the app's dependencies",
	},
	"go": {
		Label: "Go",
		Files: []string{"go.mod"},
		Hint:  "commit a go.mod at the component root",
	},
	"ruby": {
		Label: "Ruby",
		Files: []string{"Gemfile"},
		Hint:  "commit a Gemfile at the component root",
	},
	"addon": {
		Label: "Add-on (Go and Node)",
		Files: []string{"go.mod"},
		Hint:  "commit the add-on's go.mod at the component root (the add-on scaffold has one)",
	},
}

// validateToolchains refuses a sync whose files cannot run in their
// component's sandbox: the component got files, its toolchain is known, and
// the toolchain's manifest is not at its root.
func validateToolchains(routed map[string][]syncFile, components map[string]templateinfo.Component) error {
	names := make([]string, 0, len(routed))
	for name := range routed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		files := routed[name]
		if len(files) == 0 {
			continue
		}
		comp, ok := components[name]
		if !ok {
			continue
		}
		manifest, known := toolchainManifests[comp.Toolchain]
		if !known || filesContainManifest(files, manifest.Files) || startCommandHandlesMissingManifest(comp.StartCommand, manifest.Files) {
			continue
		}
		where := path.Clean(strings.TrimSpace(comp.WorkspacePath))
		if where == "." {
			where = "the workspace root"
		} else {
			where += "/"
		}
		return &preconditionError{msg: fmt.Sprintf(
			"component %q has no %s in %s; the %s (%s) development sandbox needs one — %s, or skip the sandbox and promote. The sandbox has no other toolchain installed and starts this component with: %s",
			name, humanizeManifests(manifest.Files), where, manifest.Label, comp.Toolchain, manifest.Hint, summarizeStartCommand(comp.StartCommand))}
	}
	return nil
}

// startCommandHandlesMissingManifest reports whether the start command tests
// for the manifest itself (`if [ -f package.json ] ... else npx vite`), and
// so runs a working copy without one.
func startCommandHandlesMissingManifest(start string, accepted []string) bool {
	for _, name := range accepted {
		if strings.Contains(start, "-f "+name) {
			return true
		}
	}
	return false
}

// filesContainManifest reports whether a manifest is at the component root:
// paths are component-relative here, and a nested one does not count.
func filesContainManifest(files []syncFile, accepted []string) bool {
	for _, f := range files {
		p := path.Clean(strings.TrimSpace(f.Path))
		if strings.Contains(p, "/") {
			continue
		}
		for _, name := range accepted {
			if p == name {
				return true
			}
		}
	}
	return false
}

func humanizeManifests(files []string) string {
	switch len(files) {
	case 0:
		return "manifest"
	case 1:
		return files[0]
	case 2:
		return files[0] + " or " + files[1]
	default:
		return strings.Join(files[:len(files)-1], ", ") + ", or " + files[len(files)-1]
	}
}

// startCommandSummaryMaxChars bounds a start command in an error message: a
// Template may inline a long config shim.
const startCommandSummaryMaxChars = 160

func summarizeStartCommand(cmd string) string {
	cmd = strings.Join(strings.Fields(cmd), " ")
	if cmd == "" {
		return "(the template declares no start command)"
	}
	if len(cmd) > startCommandSummaryMaxChars {
		return cmd[:startCommandSummaryMaxChars] + "..."
	}
	return cmd
}

func countRouted(routed map[string][]syncFile) int {
	total := 0
	for _, files := range routed {
		total += len(files)
	}
	return total
}

// syncDigest is the component's source identity, shared with the
// development agent: sorted path\0bytes\0 entries over the decoded bytes,
// without the component's directory.
func syncDigest(files []syncFile) string {
	entries := append([]syncFile(nil), files...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	hash := sha256.New()
	for _, file := range entries {
		content := []byte(file.Content)
		if file.Encoding == encodingBase64 {
			if decoded, err := base64.StdEncoding.DecodeString(file.Content); err == nil {
				content = decoded
			}
		}
		_, _ = hash.Write([]byte(file.Path))
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write(content)
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *server) binaryComponentsForClosure(ctx context.Context, rt sandbox, scope Scope, target Target, binaryPaths []string, cfg ClosureConfig) map[string]bool {
	if len(binaryPaths) == 0 {
		return nil
	}
	routed := routeClosureFiles(pathEntries(binaryPaths), target.Components, cfg)
	out := map[string]bool{}
	for _, component := range target.sortedComponents() {
		if len(routed[component]) == 0 {
			continue
		}
		r := ref{Name: target.ResourceName, Component: component}
		if s.agentTakesBase64(ctx, rt, scope, r) {
			out[component] = true
			continue
		}
		s.noteBinariesSkipped(ctx, scope, r, len(routed[component]))
	}
	return out
}

// readAgentCapabilities queries /status for a component's supported sync
// encodings/modes and current applied source revision/digest.
func (s *server) readAgentCapabilities(ctx context.Context, rt sandbox, scope Scope, target ref) (agentCapabilities, error) {
	body, status, err := rt.get(ctx, target, verbProcess, 64<<10)
	if err != nil {
		return agentCapabilities{}, err
	}
	if status < 200 || status >= 300 {
		return agentCapabilities{}, fmt.Errorf("status %d", status)
	}
	var agent struct {
		SyncEncodings  []string `json:"syncEncodings"`
		SyncModes      []string `json:"syncModes"`
		SourceRevision uint64   `json:"sourceRevision"`
		SourceDigest   string   `json:"sourceDigest"`
		AppDir         string   `json:"appDir"`
		ConfigDigest   string   `json:"configDigest"`
	}
	if err := json.Unmarshal(body, &agent); err != nil {
		return agentCapabilities{}, fmt.Errorf("decode status response: %w", err)
	}
	caps := agentCapabilities{
		SourceRevision: agent.SourceRevision,
		SourceDigest:   agent.SourceDigest,
		AppDir:         agent.AppDir,
		ConfigDigest:   agent.ConfigDigest,
	}
	for _, encoding := range agent.SyncEncodings {
		if strings.EqualFold(strings.TrimSpace(encoding), encodingBase64) {
			caps.Base64 = true
		}
	}
	for _, mode := range agent.SyncModes {
		if strings.EqualFold(strings.TrimSpace(mode), syncModeDelta) {
			caps.Delta = true
		}
	}
	key := componentKey(scope.Cluster, target)
	s.syncBinary.Add(key, caps.Base64, syncBinaryTTL)
	return caps, nil
}

// agentTakesBase64 reads the agent's status for syncEncodings and remembers a
// readable answer. An unreadable one is false and asked again next time.
func (s *server) agentTakesBase64(ctx context.Context, rt sandbox, scope Scope, target ref) bool {
	key := componentKey(scope.Cluster, target)
	if cached, ok := s.syncBinary.Get(key); ok {
		return cached.(bool)
	}
	body, status, err := rt.get(ctx, target, verbProcess, 64<<10)
	if err != nil || status < 200 || status >= 300 {
		return false
	}
	var agent struct {
		SyncEncodings []string `json:"syncEncodings"`
	}
	if json.Unmarshal(body, &agent) != nil {
		return false
	}
	supported := false
	for _, encoding := range agent.SyncEncodings {
		if strings.EqualFold(strings.TrimSpace(encoding), encodingBase64) {
			supported = true
		}
	}
	s.syncBinary.Add(key, supported, syncBinaryTTL)
	return supported
}

func (s *server) noteBinariesSkipped(ctx context.Context, scope Scope, target ref, count int) {
	key := componentKey(scope.Cluster, target)
	s.mu.Lock()
	seen := s.binaryNotices[key]
	s.binaryNotices[key] = true
	s.mu.Unlock()
	if !seen {
		klog.FromContext(ctx).Info("A development component does not take binary files; they are not synced to it",
			"instance", target.Name, "component", target.Component, "files", count)
	}
}

func pathEntries(paths []string) []syncFile {
	entries := make([]syncFile, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, syncFile{Path: p})
	}
	return entries
}

func entryPaths(entries []syncFile) []string {
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}
	return paths
}

// componentSkipped is the files a component's sync left out, sorted by
// component-relative path: every binary when its agent takes no base64,
// files over the per-file bound, and binaries over one sync's bounds.
func componentSkipped(binaryPaths, oversizedPaths, overBoundsPaths []string, binaryOK bool) []skippedFile {
	reasons := map[string]string{}
	for _, p := range oversizedPaths {
		reasons[p] = skipTooLarge
	}
	for _, p := range overBoundsPaths {
		reasons[p] = skipSyncLimit
	}
	if !binaryOK {
		for _, p := range binaryPaths {
			reasons[p] = skipBinaryUnsupported
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	out := make([]skippedFile, 0, len(reasons))
	for p, reason := range reasons {
		out = append(out, skippedFile{Path: p, Reason: reason})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// withSkipped adds the "skipped" list to a component's answer, keeping all it
// said. Nothing skipped leaves it as it is.
func withSkipped(body []byte, skipped []skippedFile) json.RawMessage {
	if len(skipped) == 0 {
		return json.RawMessage(body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return json.RawMessage(body)
	}
	encoded, err := json.Marshal(skipped)
	if err != nil {
		return json.RawMessage(body)
	}
	fields["skipped"] = encoded
	merged, err := json.Marshal(fields)
	if err != nil {
		return json.RawMessage(body)
	}
	return merged
}

type binaryCandidate struct {
	Path        string
	DecodedSize int64
}

// binaryDecodedSize is the decoded size the agent counts for the padded
// base64 of size bytes.
func binaryDecodedSize(size int64) int64 {
	if size <= 0 || size > int64(^uint(0)>>1) {
		return size
	}
	return int64(base64.StdEncoding.DecodedLen(base64.StdEncoding.EncodedLen(int(size))))
}

// selectBinaryPaths applies the agent's total-bytes and file-count bounds,
// in order, from sizes alone, so a binary left out is never read.
func selectBinaryPaths(textFiles []syncFile, binaries []binaryCandidate) (selected, dropped []string) {
	var total int64
	for _, file := range textFiles {
		total += int64(len(file.Content))
	}
	count := len(textFiles)
	for _, binary := range binaries {
		if count >= bundleMaxFiles || total+binary.DecodedSize > bundleMaxBytes {
			dropped = append(dropped, binary.Path)
			continue
		}
		total += binary.DecodedSize
		count++
		selected = append(selected, binary.Path)
	}
	return selected, dropped
}
