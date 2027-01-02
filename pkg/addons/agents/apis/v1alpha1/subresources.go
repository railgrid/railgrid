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

package v1alpha1

// Virtual kinds: one per verb name of the API, and one for each workspace
// resource (mcp, ui).
//
// A verb is served by the add-on's own server; kcp forwards it as the
// APIExport entry "<resource>/<verb>" (storage.virtual → the add-on's
// EndpointSlice). Every such entry has to name an APIResourceSchema whose
// name ends in ".<verb>.<group>": the shard never resolves it, but a
// claimer's virtual workspace does, to learn the kind it serves
// (kcp-dev/kcp#4388). A verb name served on several resources (run, enable)
// has one kind. These types are that schema, generated like every other
// kind. A verb's body and answer are plain JSON, the shapes the console
// already speaks; nothing is stored under them.

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// UIRequest is the kind of the "ui" resource: the add-on's micro-frontend, each object one of its files (main.js).
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=ui,scope=Cluster
type UIRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

// McpRequest is the payload of the "mcp" resource: the workspace's MCP endpoint, with the tools of the agents add-on.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=mcp,scope=Cluster
type McpRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// McpResponse is what the "mcp" verb answers with.
type McpResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// RunRequest is the payload of the "run" verb: start an unattended run: on agents, of the agent; on schedules and triggers, fire them now; on webhooks, feed a recorded or sample delivery to every routed trigger.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=run,scope=Cluster
type RunRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// RunResponse is what the "run" verb answers with.
type RunResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// InboxItemListRequest is the payload of the "inbox-item-list" verb: the approvals and questions an agent's turns are waiting on, across its sessions.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=inbox-item-list,scope=Cluster
type InboxItemListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// InboxItemListResponse is what the "inbox-item-list" verb answers with.
type InboxItemListResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// CancelRequest is the payload of the "cancel" verb: stop a run.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=cancel,scope=Cluster
type CancelRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// CancelResponse is what the "cancel" verb answers with.
type CancelResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// TraceRequest is the payload of the "trace" verb: a run's journal and transcript, from the assistant store.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=trace,scope=Cluster
type TraceRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// TraceResponse is what the "trace" verb answers with.
type TraceResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// EnableRequest is the payload of the "enable" verb: resume or pause a schedule or a trigger.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=enable,scope=Cluster
type EnableRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// EnableResponse is what the "enable" verb answers with.
type EnableResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// EvaluateRequest is the payload of the "evaluate" verb: judge a candidate filter against a delivery, the way the webhook would.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=evaluate,scope=Cluster
type EvaluateRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// EvaluateResponse is what the "evaluate" verb answers with.
type EvaluateResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// DeliveriesRequest is the payload of the "deliveries" verb: what arrived at a webhook and what each trigger made of it.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=deliveries,scope=Cluster
type DeliveriesRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// DeliveriesResponse is what the "deliveries" verb answers with.
type DeliveriesResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// TestRequest is the payload of the "test" verb: send a test message on a channel.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=test,scope=Cluster
type TestRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// TestResponse is what the "test" verb answers with.
type TestResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// EnableInboundRequest is the payload of the "enable-inbound" verb: point a channel's chat service at its inbound URL.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=enable-inbound,scope=Cluster
type EnableInboundRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// EnableInboundResponse is what the "enable-inbound" verb answers with.
type EnableInboundResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// AttachmentsRequest is the payload of the "attachments" verb: the files a caller attaches to a chat with the agent, uploaded, listed, read and deleted.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=attachments,scope=Cluster
type AttachmentsRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// AttachmentsResponse is what the "attachments" verb answers with.
type AttachmentsResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// AnnotationCaptureRequest is the payload of the "annotation-capture" verb: capture a cropped screenshot of an annotated element in a project's development preview and keep it as a draft attachment on the agent.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=annotation-capture,scope=Cluster
type AnnotationCaptureRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// AnnotationCaptureResponse is what the "annotation-capture" verb answers with.
type AnnotationCaptureResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// SkillCatalogRequest is the payload of the "skill-catalog" verb: the workspace's skills as the agent's chat offers them.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=skill-catalog,scope=Cluster
type SkillCatalogRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SkillCatalogResponse is what the "skill-catalog" verb answers with.
type SkillCatalogResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// SkillDetailRequest is the payload of the "skill-detail" verb: one skill whole, or a range of one of its resources.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=skill-detail,scope=Cluster
type SkillDetailRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SkillDetailResponse is what the "skill-detail" verb answers with.
type SkillDetailResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// McpAppRequest is the payload of the "mcp-app" verb: a tool call's MCP App, its exact reviewed HTML read again now, with the call's result and arguments.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=mcp-app,scope=Cluster
type McpAppRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// McpAppResponse is what the "mcp-app" verb answers with.
type McpAppResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// WaitRequest is the payload of the "wait" verb: a run, once it settles or the timeout is up.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=wait,scope=Cluster
type WaitRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// WaitResponse is what the "wait" verb answers with.
type WaitResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// AuthorizeRequest is the payload of the "authorize" verb: the address a person signs a channel's chat service in at.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=authorize,scope=Cluster
type AuthorizeRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// AuthorizeResponse is what the "authorize" verb answers with.
type AuthorizeResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// AgentTemplateListRequest is the kind of the "agent-template-list" resource: the built-in agent templates the create page starts from.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agent-template-list,scope=Cluster
type AgentTemplateListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

// The chat verbs on an Agent, served by the assistant engine
// (pkg/addons/ai/assistant/verbs) on the v2 verb wire: {"input": ...} in,
// an envelope out.

// SessionListRequest is the payload of the "session-list" verb: list the agent's sessions a caller can see.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=session-list,scope=Cluster
type SessionListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SessionListResponse is what the "session-list" verb answers with.
type SessionListResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// CreateSessionRequest is the payload of the "create-session" verb: start a session with the agent.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=create-session,scope=Cluster
type CreateSessionRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// CreateSessionResponse is what the "create-session" verb answers with.
type CreateSessionResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// EditSessionRequest is the payload of the "edit-session" verb: rename, archive or re-model a session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=edit-session,scope=Cluster
type EditSessionRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// EditSessionResponse is what the "edit-session" verb answers with.
type EditSessionResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// DiscardSessionRequest is the payload of the "discard-session" verb: delete a session that has no active turn.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=discard-session,scope=Cluster
type DiscardSessionRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// DiscardSessionResponse is what the "discard-session" verb answers with.
type DiscardSessionResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// ItemListRequest is the payload of the "item-list" verb: page a session's transcript.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=item-list,scope=Cluster
type ItemListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ItemListResponse is what the "item-list" verb answers with.
type ItemListResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// EventsRequest is the payload of the "events" verb: stream a session's journal.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=events,scope=Cluster
type EventsRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// EventsResponse is what the "events" verb answers with.
type EventsResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// TurnRequest is the payload of the "turn" verb: send the agent a message: start a turn.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=turn,scope=Cluster
type TurnRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// TurnResponse is what the "turn" verb answers with.
type TurnResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// SteerRequest is the payload of the "steer" verb: send a message into the running turn.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=steer,scope=Cluster
type SteerRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// SteerResponse is what the "steer" verb answers with.
type SteerResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// InterruptRequest is the payload of the "interrupt" verb: stop the running turn.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=interrupt,scope=Cluster
type InterruptRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// InterruptResponse is what the "interrupt" verb answers with.
type InterruptResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// RespondRequest is the payload of the "respond" verb: answer an approval or a question a turn waits on.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=respond,scope=Cluster
type RespondRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// RespondResponse is what the "respond" verb answers with.
type RespondResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// TurnStatusRequest is the payload of the "turn-status" verb: a turn and the requests it waits on.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=turn-status,scope=Cluster
type TurnStatusRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// TurnStatusResponse is what the "turn-status" verb answers with.
type TurnStatusResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// WorkspaceRequest is the payload of the "workspace" verb on an Agent: live
// git status/diff inspection and worktree discard for a folder-bound session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=workspace,scope=Cluster
type WorkspaceRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

// ResolveTurnRequest is the payload of the "resolve-turn" verb: verify an MCP
// turn token and mint a delegation grant for the calling add-on.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=resolve-turn,scope=Cluster
type ResolveTurnRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ResolveTurnResponse is what the "resolve-turn" verb answers with.
type ResolveTurnResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// WakeRequest is the payload of the "wake" verb: admit an AddonEvent turn on
// a session, returning 409 Conflict when a turn is already active.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=wake,scope=Cluster
type WakeRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// WakeResponse is what the "wake" verb answers with.
type WakeResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// UpdateSubagentGroupRequest is the payload of the "update-subagent-group"
// verb: update group status or worker state on delegated subagent sessions.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=update-subagent-group,scope=Cluster
type UpdateSubagentGroupRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// UpdateSubagentGroupResponse is what the "update-subagent-group" verb answers with.
type UpdateSubagentGroupResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// ChildListRequest is the payload of the "child-list" verb: list delegated
// subagent child sessions for a parent session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=child-list,scope=Cluster
type ChildListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ChildListResponse is what the "child-list" verb answers with.
type ChildListResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// PullRequestsRequest is the payload of the "pull-requests" verb: list or
// dismiss tracked pull requests associated with a session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=pull-requests,scope=Cluster
type PullRequestsRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// PullRequestsResponse is what the "pull-requests" verb answers with.
type PullRequestsResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// PresenceStreamRequest is the payload of the "presence-stream" verb: stream
// live viewer presence and typing indicators for a shared session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=presence-stream,scope=Cluster
type PresenceStreamRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// PresenceStreamResponse is what the "presence-stream" verb answers with.
type PresenceStreamResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// PresenceRequest is the payload of the "presence" verb: update or remove a
// caller's ephemeral viewer presence and typing focus on a shared session.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=presence,scope=Cluster
type PresenceRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// PresenceResponse is what the "presence" verb answers with.
type PresenceResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(SchemeGroupVersion,
			&UIRequest{},
			&McpRequest{},
			&RunRequest{},
			&InboxItemListRequest{},
			&CancelRequest{},
			&TraceRequest{},
			&EnableRequest{},
			&EvaluateRequest{},
			&DeliveriesRequest{},
			&TestRequest{},
			&EnableInboundRequest{},
			&AttachmentsRequest{},
			&AnnotationCaptureRequest{},
			&SkillCatalogRequest{},
			&SkillDetailRequest{},
			&McpAppRequest{},
			&WaitRequest{},
			&AuthorizeRequest{},
			&AgentTemplateListRequest{},
			&SessionListRequest{},
			&CreateSessionRequest{},
			&EditSessionRequest{},
			&DiscardSessionRequest{},
			&ItemListRequest{},
			&EventsRequest{},
			&TurnRequest{},
			&SteerRequest{},
			&InterruptRequest{},
			&RespondRequest{},
			&TurnStatusRequest{},
			&WorkspaceRequest{},
			&ResolveTurnRequest{},
			&WakeRequest{},
			&UpdateSubagentGroupRequest{},
			&ChildListRequest{},
			&PullRequestsRequest{},
			&PresenceStreamRequest{},
			&PresenceRequest{},
		)
		return nil
	})
}
