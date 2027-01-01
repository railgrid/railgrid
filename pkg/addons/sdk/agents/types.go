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

package agents

import (
	"encoding/json"
	"fmt"
	"time"
)

// StatusError represents a Kubernetes-style Status JSON error returned by the
// agents add-on's plain-JSON verb endpoints.
type StatusError struct {
	Status  int    `json:"-"`
	Verb    string `json:"-"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *StatusError) Error() string {
	switch {
	case e.Reason != "" && e.Message != "":
		return fmt.Sprintf("%s: %s: %s", e.Verb, e.Reason, e.Message)
	case e.Reason != "":
		return fmt.Sprintf("%s: %s", e.Verb, e.Reason)
	default:
		return fmt.Sprintf("%s: HTTP %d", e.Verb, e.Status)
	}
}

// AgentInfo is a typed view of an agents.ai.railgrid.ai Agent resource.
type AgentInfo struct {
	Name                    string
	UID                     string
	DisplayName             string
	Description             string
	RuntimeType             string
	Autonomy                string
	WorkspacePermissions    string
	Harness                 string
	EdgeKind                string
	EdgeName                string
	ServiceAccountNamespace string
	ServiceAccountName      string
	ObservedGeneration      int64
	Deleting                bool
	Ready                   bool
	Reason                  string
	Message                 string
}

// RunInfo is a typed view of an agents.ai.railgrid.ai Run resource.
type RunInfo struct {
	Name             string
	UID              string
	AgentRef         string
	Trigger          string
	SessionID        string
	IdempotencyKey   string
	InputPreview     string
	Phase            string
	Message          string
	StartedAt        *time.Time
	FinishedAt       *time.Time
	Output           string
	TurnSessionID    string
	TurnID           string
	TurnWorkspaceKey string
	TurnBranch       string
	Usage            *RunUsage
	Result           *RunResult
	Delivered        bool
	Deleting         bool
	TurnStarted      bool
	Working          bool
	Reason           string
}

// RunUsage reports token, cost, and timing data observed for a Run.
type RunUsage struct {
	InputTokens      int64  `json:"inputTokens,omitempty"`
	OutputTokens     int64  `json:"outputTokens,omitempty"`
	USDMicros        int64  `json:"usdMicros,omitempty"`
	DurationMS       int64  `json:"durationMS,omitempty"`
	WorkedDurationMS int64  `json:"workedDurationMS,omitempty"`
	Completeness     string `json:"completeness,omitempty"`
	CostBasis        string `json:"costBasis,omitempty"`
}

// RunResult is a repository run's Git result and publication metadata.
type RunResult struct {
	BaseCommit   string          `json:"baseCommit"`
	Commit       string          `json:"commit,omitempty"`
	Tree         string          `json:"tree,omitempty"`
	NoChanges    bool            `json:"noChanges,omitempty"`
	ResultDigest string          `json:"resultDigest"`
	BundleDigest string          `json:"bundleDigest,omitempty"`
	BundleSize   int64           `json:"bundleSize,omitempty"`
	SnapshotRef  string          `json:"snapshotRef,omitempty"`
	Branch       string          `json:"branch,omitempty"`
	PullRequest  *RunPullRequest `json:"pullRequest,omitempty"`
}

// RunPullRequest identifies the pull request opened by a repository run.
type RunPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Base   string `json:"base,omitempty"`
}

// WebhookDeliverySummary summarizes a Webhook's most recent delivery.
type WebhookDeliverySummary struct {
	Time       *time.Time `json:"time,omitempty"`
	Outcome    string     `json:"outcome"`
	Reason     string     `json:"reason,omitempty"`
	DeliveryID string     `json:"deliveryID,omitempty"`
	Routed     int32      `json:"routed,omitempty"`
	Fired      int32      `json:"fired,omitempty"`
}

// WebhookInfo is a typed view of an agents.ai.railgrid.ai Webhook resource.
type WebhookInfo struct {
	Name              string
	UID               string
	Source            string
	DisplayName       string
	DeliveryRetention *int32
	RecordBodies      *bool
	URL               string
	LastReceived      *time.Time
	LastDelivery      *WebhookDeliverySummary
	Routes            []string
	Deleting          bool
	Validated         bool
	Ready             bool
	Reason            string
	Message           string
}

// StartRunRequest is the plain-JSON body of POST agents/{name}/run.
type StartRunRequest struct {
	Task             string              `json:"task"`
	SessionID        string              `json:"sessionId,omitempty"`
	Session          *RunSessionSettings `json:"session,omitempty"`
	IdempotencyKey   string              `json:"idempotencyKey,omitempty"`
	ExpectedAgentUID string              `json:"expectedAgentUID,omitempty"`
	Model            *string             `json:"model,omitempty"`
	ReasoningEffort  *string             `json:"reasoningEffort,omitempty"`
	Repository       *RunRepository      `json:"repository,omitempty"`
	Wait             int                 `json:"wait,omitempty"`
	Callback         *RunCallback        `json:"callback,omitempty"`
	ResultSchema     json.RawMessage     `json:"resultSchema,omitempty"`
}

// RunCallback configures an HTTP callback invoked when a Run ends.
type RunCallback struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

// RunSessionSettings configures a newly created assistant session for a Run.
type RunSessionSettings struct {
	Title           string                    `json:"title,omitempty"`
	Folder          string                    `json:"folder,omitempty"`
	Project         string                    `json:"project,omitempty"`
	EdgeWorkspace   *RunEdgeWorkspaceSettings `json:"edgeWorkspace,omitempty"`
	Hidden          *bool                     `json:"hidden,omitempty"`
	Kind            string                    `json:"kind,omitempty"`
	ParentSessionID string                    `json:"parentSessionId,omitempty"`
	ParentAgentRef  string                    `json:"parentAgentRef,omitempty"`
	ParentItemSeq   int64                     `json:"parentItemSeq,omitempty"`
	Visibility      string                    `json:"visibility,omitempty"`
	Owner           string                    `json:"owner,omitempty"`
	Subagent        json.RawMessage           `json:"subagent,omitempty"`
	Model           string                    `json:"model,omitempty"`
	ReasoningEffort string                    `json:"reasoningEffort,omitempty"`
	ConfigOptions   map[string]string         `json:"configOptions,omitempty"`
}

// RunEdgeWorkspaceSettings binds a newly created session to a registered folder.
type RunEdgeWorkspaceSettings struct {
	PrimaryFolderID   string `json:"primaryFolderId"`
	Mode              string `json:"mode,omitempty"`
	BaseRef           string `json:"baseRef,omitempty"`
	ReuseWorkspaceKey string `json:"reuseWorkspaceKey,omitempty"`
}

// RunRepository configures a repository attempt on a harness agent.
type RunRepository struct {
	RepositoryRef      string              `json:"repositoryRef"`
	BaseCommit         string              `json:"baseCommit"`
	EnvironmentID      string              `json:"environmentID,omitempty"`
	CommitMessage      string              `json:"commitMessage,omitempty"`
	Branch             string              `json:"branch,omitempty"`
	PullRequest        *RunPullRequestSpec `json:"pullRequest,omitempty"`
	Artifacts          []RunArtifactSpec   `json:"artifacts,omitempty"`
	Verification       *RunVerification    `json:"verification,omitempty"`
	RequiredToolchains []string            `json:"requiredToolchains,omitempty"`
}

// RunPullRequestSpec configures the pull request opened by a repository run.
type RunPullRequestSpec struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Base  string `json:"base,omitempty"`
	Draft bool   `json:"draft,omitempty"`
}

// RunArtifactSpec declares a file under artifacts/ collected from a run.
type RunArtifactSpec struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	MediaType string `json:"mediaType,omitempty"`
}

// RunVerification configures checks executed before exporting a run result.
type RunVerification struct {
	Names    []string `json:"names,omitempty"`
	Commands []string `json:"commands,omitempty"`
}

// StartRunResponse is the plain-JSON response from POST agents/{name}/run.
type StartRunResponse struct {
	RunID     string          `json:"runId"`
	SessionID string          `json:"sessionId,omitempty"`
	Phase     string          `json:"phase"`
	Reused    bool            `json:"reused,omitempty"`
	Run       json.RawMessage `json:"run,omitempty"`
}

// CancelRunResponse is the plain-JSON response from POST runs/{name}/cancel.
type CancelRunResponse struct {
	RunID           string `json:"runId"`
	Phase           string `json:"phase"`
	CancelRequested bool   `json:"cancelRequested,omitempty"`
}

// TraceOptions configures query parameters for GET runs/{name}/trace.
type TraceOptions struct {
	After int64
	Limit int
}

// TraceResponse is the plain-JSON response from GET runs/{name}/trace.
type TraceResponse struct {
	RunID     string       `json:"runId"`
	SessionID string       `json:"sessionID,omitempty"`
	TurnID    string       `json:"turnID,omitempty"`
	Turn      *TraceTurn   `json:"turn,omitempty"`
	Items     []TraceItem  `json:"items"`
	Events    []TraceEvent `json:"events"`
	Next      int64        `json:"next"`
}

// TraceTurn matches the assistant Turn wire format returned by runs/{name}/trace.
type TraceTurn struct {
	Cluster         string          `json:"cluster"`
	ID              string          `json:"id"`
	SessionID       string          `json:"sessionID"`
	Actor           string          `json:"actor"`
	Trigger         string          `json:"trigger,omitempty"`
	ClientRequestID string          `json:"clientRequestID,omitempty"`
	Mode            string          `json:"mode,omitempty"`
	Status          string          `json:"status"`
	ParentTurnID    string          `json:"parentTurnID,omitempty"`
	Checkpoint      json.RawMessage `json:"checkpoint,omitempty"`
	Revision        int64           `json:"revision"`
	LeaseOwner      string          `json:"leaseOwner,omitempty"`
	LeaseUntil      time.Time       `json:"leaseUntil,omitzero"`
	CancelRequested bool            `json:"cancelRequested,omitempty"`
	Usage           RunUsage        `json:"usage"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           json.RawMessage `json:"error,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	StartedAt       time.Time       `json:"startedAt,omitzero"`
	RunningSince    time.Time       `json:"runningSince,omitzero"`
	FinishedAt      time.Time       `json:"finishedAt,omitzero"`
	WorkedMS        int64           `json:"workedMS,omitempty"`
}

// TraceItem matches the assistant Item wire format returned by runs/{name}/trace.
type TraceItem struct {
	Cluster   string          `json:"cluster"`
	SessionID string          `json:"sessionID"`
	Seq       int64           `json:"seq"`
	ID        string          `json:"id"`
	TurnID    string          `json:"turnID,omitempty"`
	Type      string          `json:"type"`
	Role      string          `json:"role,omitempty"`
	Status    string          `json:"status"`
	Phase     string          `json:"phase,omitempty"`
	Content   string          `json:"content,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Through   int64           `json:"through,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// TraceEvent matches the assistant Event wire format returned by runs/{name}/trace.
type TraceEvent struct {
	Cluster   string          `json:"cluster"`
	SessionID string          `json:"sessionID"`
	Seq       int64           `json:"seq"`
	TurnID    string          `json:"turnID,omitempty"`
	ItemID    string          `json:"itemID,omitempty"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// DeliveriesOptions configures query parameters for GET webhooks/{name}/deliveries.
type DeliveriesOptions struct {
	Outcome string
	Trigger string
	Limit   int
}

// DeliveriesResponse is the plain-JSON response from GET webhooks/{name}/deliveries.
type DeliveriesResponse struct {
	Items     []WebhookDelivery `json:"items"`
	Retention int               `json:"retention"`
}

// WebhookDelivery matches a recorded delivery returned by webhooks/{name}/deliveries.
type WebhookDelivery struct {
	ID            string                 `json:"id"`
	WebhookName   string                 `json:"webhookName"`
	WebhookUID    string                 `json:"webhookUID"`
	DeliveryID    string                 `json:"deliveryID,omitempty"`
	ReceivedAt    time.Time              `json:"receivedAt"`
	Outcome       string                 `json:"outcome"`
	Reason        string                 `json:"reason,omitempty"`
	EventType     string                 `json:"eventType,omitempty"`
	Action        string                 `json:"action,omitempty"`
	Repository    string                 `json:"repository,omitempty"`
	ContentType   string                 `json:"contentType,omitempty"`
	Headers       map[string]string      `json:"headers,omitempty"`
	Body          string                 `json:"body,omitempty"`
	BodySize      int                    `json:"bodySize"`
	BodyTruncated bool                   `json:"bodyTruncated,omitempty"`
	ReplayOf      string                 `json:"replayOf,omitempty"`
	ReplayTrigger string                 `json:"replayTrigger,omitempty"`
	Pending       bool                   `json:"pending,omitempty"`
	Routes        []WebhookDeliveryRoute `json:"routes"`
}

// WebhookDeliveryRoute is one Trigger's verdict on a WebhookDelivery.
type WebhookDeliveryRoute struct {
	Trigger string `json:"trigger"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	RunName string `json:"runName,omitempty"`
}
