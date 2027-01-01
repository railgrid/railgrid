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

package infrastructure

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TemplateInfo is a typed view of a catalog Template object.
type TemplateInfo struct {
	Name               string
	DisplayName        string
	Description        string
	Category           string
	Version            string
	Exposure           string
	Backend            string
	IdleTimeoutSeconds int64
	MaxLifetimeSeconds int64
	Ready              bool
	Reason             string
	Message            string
	Labels             map[string]string
	Annotations        map[string]string
}

// InstanceInfo is a typed view of a tenant Instance object.
type InstanceInfo struct {
	Name               string
	UID                string
	Template           string
	Phase              string
	Message            string
	Deleting           bool
	Generation         int64
	ObservedGeneration int64
	ObservedCurrent    bool
	Ready              bool
	Reason             string
	NetworkPhase       string
	Labels             map[string]string
	Annotations        map[string]string
}

// InstanceLifecycle configures tighten-only idle and maximum lifetime bounds
// on an Instance (in seconds).
type InstanceLifecycle struct {
	IdleTimeoutSeconds int64 `json:"idleTimeoutSeconds,omitempty"`
	MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds,omitempty"`
}

// CreateInstanceInput describes a new Instance to create.
type CreateInstanceInput struct {
	Name        string
	Template    string
	Values      map[string]any
	Lifecycle   *InstanceLifecycle
	Labels      map[string]string
	Annotations map[string]string
}

// Sync file encodings supported by the dev-agent /sync endpoint.
const (
	SyncEncodingUTF8   = "utf-8"
	SyncEncodingBase64 = "base64"
)

// SyncFile is one file entry on the /sync wire.
type SyncFile struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

// SyncRequest is the JSON body accepted by the component /sync verb.
type SyncRequest struct {
	Files                []SyncFile `json:"files"`
	DeletePaths          []string   `json:"deletePaths,omitempty"`
	ExplicitSourceDigest string     `json:"explicitSourceDigest,omitempty"`
	Restart              string     `json:"restart,omitempty"`
	SourceRevision       uint64     `json:"sourceRevision,omitempty"`
	SourceDigest         string     `json:"sourceDigest,omitempty"`
}

// SyncResult is the JSON response returned by the component /sync verb.
type SyncResult struct {
	Phase          string   `json:"phase"`
	Changed        []string `json:"changed"`
	Deleted        []string `json:"deleted,omitempty"`
	ReloadRuns     []string `json:"reloadRuns,omitempty"`
	Restarted      bool     `json:"restarted"`
	ReloadError    string   `json:"reloadError,omitempty"`
	SourceRevision uint64   `json:"sourceRevision,omitempty"`
	SourceDigest   string   `json:"sourceDigest,omitempty"`
}

// ComputeSyncDigest computes the lowercase hex SHA-256 manifest digest matching
// dev-agent's syncDigester: entries sorted by cleaned forward-slash path, each
// written as cleanPath + "\x00" + decodedContent + "\x00".
func ComputeSyncDigest(files []SyncFile) string {
	type entry struct {
		path    string
		content []byte
	}
	entries := make([]entry, 0, len(files))
	for _, f := range files {
		clean := cleanSyncDigestPath(f.Path)
		content := decodeSyncDigestContent(f)
		entries = append(entries, entry{path: clean, content: content})
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return strings.Compare(a.path, b.path)
	})
	h := sha256.New()
	for _, e := range entries {
		_, _ = h.Write([]byte(e.path))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(e.content)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cleanSyncDigestPath(raw string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if normalized == "" {
		return ""
	}
	return path.Clean(normalized)
}

func decodeSyncDigestContent(f SyncFile) []byte {
	if f.Encoding == SyncEncodingBase64 {
		stripped := stripBase64Whitespace(f.Content)
		if decoded, err := base64.StdEncoding.Strict().DecodeString(stripped); err == nil {
			return decoded
		}
	}
	return []byte(f.Content)
}

func stripBase64Whitespace(s string) string {
	if !strings.ContainsAny(s, "\r\n\t ") {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t', ' ':
			return -1
		}
		return r
	}, s)
}

// ExecAction is the lifecycle operation requested by an /exec call.
type ExecAction string

const (
	ExecActionStart  ExecAction = "start"
	ExecActionRun    ExecAction = "run"
	ExecActionPoll   ExecAction = "poll"
	ExecActionCancel ExecAction = "cancel"
)

// ExecState values returned across the infrastructure virtual workspace and
// dev-agent coordinator/executor layers.
const (
	ExecStateQueued    = "queued"
	ExecStateRunning   = "running"
	ExecStateSucceeded = "succeeded"
	ExecStateCompleted = "completed"
	ExecStateFailed    = "failed"
	ExecStateTimedOut  = "timed_out"
	ExecStateCanceled  = "canceled"
	ExecStateCancelled = "cancelled"
	ExecStateRejected  = "rejected"
)

// IsTerminalExecState reports whether state is a terminal execution outcome.
func IsTerminalExecState(state string) bool {
	switch state {
	case ExecStateSucceeded, ExecStateCompleted, ExecStateFailed, ExecStateTimedOut, ExecStateCanceled, ExecStateCancelled, ExecStateRejected:
		return true
	default:
		return false
	}
}

// ExecRequest is the JSON body accepted by the component /exec verb.
// Stdin is ephemeral input bounded by the server (64 KiB) and is never echoed
// in results or error strings by this client.
type ExecRequest struct {
	Action         ExecAction `json:"action"`
	SessionID      string     `json:"sessionID,omitempty"`
	RequestID      string     `json:"requestID,omitempty"`
	SourceRevision uint64     `json:"sourceRevision,omitempty"`
	Argv           []string   `json:"argv,omitempty"`
	Workdir        string     `json:"workdir,omitempty"`
	TimeoutSeconds int32      `json:"timeoutSeconds,omitempty"`
	SourceDigest   string     `json:"sourceDigest,omitempty"`
	Stdin          string     `json:"stdin,omitempty"`
}

// ExecResult is the JSON response returned by the component /exec verb.
type ExecResult struct {
	SessionID      string `json:"sessionID,omitempty"`
	RequestID      string `json:"requestID,omitempty"`
	State          string `json:"state"`
	ExitCode       *int32 `json:"exitCode,omitempty"`
	RejectionCode  string `json:"rejectionCode,omitempty"`
	Stdout         string `json:"stdout,omitempty"`
	Stderr         string `json:"stderr,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	SourceRevision uint64 `json:"sourceRevision,omitempty"`
	SourceDigest   string `json:"sourceDigest,omitempty"`
}

// WorkspaceEntry describes one entry returned by /workspace/list.
type WorkspaceEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size,omitempty"`
	Mode uint32 `json:"mode,omitempty"`
}

// WorkspaceListRequest is the JSON body for /workspace/list.
type WorkspaceListRequest struct {
	Path       string `json:"path,omitempty"`
	Recursive  bool   `json:"recursive,omitempty"`
	MaxEntries int    `json:"maxEntries,omitempty"`
}

// WorkspaceListResponse is the JSON response for /workspace/list.
type WorkspaceListResponse struct {
	Path           string           `json:"path"`
	Entries        []WorkspaceEntry `json:"entries"`
	SourceRevision uint64           `json:"sourceRevision,omitempty"`
	SourceDigest   string           `json:"sourceDigest,omitempty"`
}

// WorkspaceReadRequest is the JSON body for /workspace/read.
type WorkspaceReadRequest struct {
	Paths    []string `json:"paths"`
	MaxBytes int      `json:"maxBytes,omitempty"`
}

// WorkspaceReadFile is one file returned by /workspace/read.
type WorkspaceReadFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Bytes   int    `json:"bytes"`
	Digest  string `json:"digest"`
}

// WorkspaceReadResponse is the JSON response for /workspace/read.
type WorkspaceReadResponse struct {
	Files          []WorkspaceReadFile `json:"files"`
	SourceRevision uint64              `json:"sourceRevision,omitempty"`
	SourceDigest   string              `json:"sourceDigest,omitempty"`
}

// WorkspaceMutationOp describes one file write or delete operation for
// /workspace/mutate.
type WorkspaceMutationOp struct {
	Operation string `json:"op"`
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
}

// WorkspaceMutateRequest is the compare-and-swap JSON body for /workspace/mutate.
type WorkspaceMutateRequest struct {
	ExpectedRevision uint64                `json:"expectedRevision"`
	ExpectedDigest   string                `json:"expectedDigest"`
	Operations       []WorkspaceMutationOp `json:"operations"`
	Restart          string                `json:"restart,omitempty"`
}

// WorkspaceMutateResponse is the JSON response for /workspace/mutate.
type WorkspaceMutateResponse struct {
	Phase          string   `json:"phase"`
	Changed        []string `json:"changed,omitempty"`
	Deleted        []string `json:"deleted,omitempty"`
	Restarted      bool     `json:"restarted,omitempty"`
	SourceRevision uint64   `json:"sourceRevision"`
	SourceDigest   string   `json:"sourceDigest"`
}

// HTTPError is returned when a data-plane verb answers with a non-2xx HTTP status.
type HTTPError struct {
	Verb    string
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", e.Verb, e.Status, e.Message)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Verb, e.Status)
}

func parseTemplateInfo(obj *unstructured.Unstructured) TemplateInfo {
	if obj == nil {
		return TemplateInfo{}
	}
	info := TemplateInfo{
		Name:        obj.GetName(),
		Labels:      copyStringMap(obj.GetLabels()),
		Annotations: copyStringMap(obj.GetAnnotations()),
	}
	info.DisplayName, _, _ = unstructured.NestedString(obj.Object, "spec", "displayName")
	info.Description, _, _ = unstructured.NestedString(obj.Object, "spec", "description")
	info.Category, _, _ = unstructured.NestedString(obj.Object, "spec", "category")
	info.Version, _, _ = unstructured.NestedString(obj.Object, "spec", "version")
	info.Exposure, _, _ = unstructured.NestedString(obj.Object, "spec", "exposure")
	info.Backend, _, _ = unstructured.NestedString(obj.Object, "spec", "backend")
	info.IdleTimeoutSeconds, _, _ = unstructured.NestedInt64(obj.Object, "spec", "development", "idleTimeoutSeconds")
	info.MaxLifetimeSeconds, _, _ = unstructured.NestedInt64(obj.Object, "spec", "development", "maxLifetimeSeconds")

	if ready, reason, msg, _, _, ok := findCondition(obj, "Ready", false); ok {
		info.Ready = ready
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func parseInstanceInfo(obj *unstructured.Unstructured) InstanceInfo {
	if obj == nil {
		return InstanceInfo{}
	}
	info := InstanceInfo{
		Name:        obj.GetName(),
		UID:         string(obj.GetUID()),
		Deleting:    obj.GetDeletionTimestamp() != nil,
		Generation:  obj.GetGeneration(),
		Labels:      copyStringMap(obj.GetLabels()),
		Annotations: copyStringMap(obj.GetAnnotations()),
	}
	info.Template, _, _ = unstructured.NestedString(obj.Object, "spec", "template")
	if info.Template == "" {
		info.Template, _, _ = unstructured.NestedString(obj.Object, "status", "template")
	}
	info.Phase, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	info.Message, _, _ = unstructured.NestedString(obj.Object, "status", "message")
	info.NetworkPhase, _, _ = unstructured.NestedString(obj.Object, "status", "railgridNetworkPhase")

	var hasStatusObs bool
	if obs, found, err := unstructured.NestedFieldNoCopy(obj.Object, "status", "observedGeneration"); err == nil && found {
		if obsGen, ok := asInt64(obs); ok {
			info.ObservedGeneration = obsGen
			hasStatusObs = true
		}
	}

	ready, reason, msg, condObs, hasCondObs, hasReadyCond := findCondition(obj, "Ready", info.Generation > 0)
	if !hasStatusObs && hasCondObs {
		info.ObservedGeneration = condObs
	}
	if info.Generation <= 0 {
		info.ObservedCurrent = true
	} else {
		info.ObservedCurrent = hasStatusObs && info.ObservedGeneration == info.Generation
	}

	if hasReadyCond {
		info.Ready = ready && info.ObservedCurrent
		info.Reason = reason
		if info.Message == "" && msg != "" {
			info.Message = msg
		}
	}
	if !info.Ready && info.Reason == "" {
		if valid, reason, msg, _, _, ok := findCondition(obj, "Valid", false); ok && !valid {
			info.Reason = reason
			if info.Message == "" {
				info.Message = msg
			}
		}
	}
	return info
}

func findCondition(obj *unstructured.Unstructured, condType string, requireGeneration bool) (ready bool, reason, message string, obsGen int64, hasObs, found bool) {
	conditions, ok, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !ok {
		return false, "", "", 0, false, false
	}
	generation := obj.GetGeneration()
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cond["type"].(string); t != condType {
			continue
		}
		status, _ := cond["status"].(string)
		reason, _ = cond["reason"].(string)
		message, _ = cond["message"].(string)
		isTrue := status == "True"
		if obs, present := cond["observedGeneration"]; present {
			if parsed, ok := asInt64(obs); ok {
				obsGen = parsed
				hasObs = true
			}
		}
		if requireGeneration && (!hasObs || obsGen != generation) {
			return false, reason, message, obsGen, hasObs, true
		}
		return isTrue, reason, message, obsGen, hasObs, true
	}
	return false, "", "", 0, false, false
}

func asInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case int:
		return int64(v), true
	case uint64:
		if v > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(v), true
	case uint32:
		return int64(v), true
	case uint:
		return int64(v), true
	case float64:
		if v != float64(int64(v)) {
			return 0, false
		}
		return int64(v), true
	default:
		return 0, false
	}
}

func copyStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
