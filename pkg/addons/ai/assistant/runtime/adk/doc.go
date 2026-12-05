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

// Package adk is the runtime that runs a turn with cloudwego/eino's ADK, the
// loop App Studio's assistant ran in v1: the deep-agent prebuilt in a turn
// loop, with summarization, reduction and patchtoolcalls middleware, tool
// batch admission, model retry and fallback, and eino's interrupts and
// checkpoints. It is kept for App Studio so its assistant behaves as it did;
// the agents add-on runs on runtime/model.
//
// It is generic over the tools it is given. The shared layer owns
// everything around the loop (sessions, the journal, the transcript, leases,
// requests to a person, the verbs and the stream) and every tool reaches
// this runtime already assembled with the approver, the add-on's middleware
// and the ledger.
//
// # Using it
//
// Register New(Options{}) under Name in engine.Config.Runtimes, and have
// PrepareTurn return a Plan with Runtime: Name. Plan.Model, Fallbacks,
// Resolve, System, Sources, Middleware, Approver and Limits mean what they
// mean for every runtime: Limits.MaxToolRounds bounds the model calls,
// Limits.MaxOutputTokens each response. What only this runtime understands
// goes in Plan.RuntimeConfig as a TurnOptions: the iteration cap, the
// write_todos checklist, the filesystem middleware's backend, the reduction
// settings and switches, and the add-on's own eino middleware.
//
// # How a turn maps onto the seam
//
//   - A tools.Tool becomes an eino InvokableTool. A call reports ToolStart
//     and ToolEnd; an error is shown to the model as a failed call, its
//     secrets redacted; a *tools.Park becomes an eino StatefulInterrupt.
//   - Before every model request the lifecycle middleware stops an aborted
//     turn, takes steering (Sink.DrainSteering), puts the turn's current
//     system prompt first, and checkpoints the conversation. After every
//     response it reports it (Sink.AssistantMessage, commentary while it
//     calls tools) and, when it calls tools, checkpoints it as pending
//     before they run. Text and reasoning stream to Sink.Delta and
//     Sink.Reasoning as they arrive.
//   - Steering that arrives with an answer runs the agent again on the
//     conversation, as v1's turn loop did; the answer becomes commentary.
//   - A park ends the turn loop on eino's interrupt; the loop's checkpoint
//     store hands eino's checkpoint to Sink.Checkpoint inside the turn's
//     state, and the Outcome is Parked with the same state. Resume targets
//     the parked call's interrupt with the person's Decision; a resume
//     without one parks the call again.
//   - A recovery (Resume with no Decision and no eino checkpoint) restarts
//     the agent on the checkpointed conversation. A response that was
//     pending is replayed to the agent instead of asking the model again,
//     so its calls run under the same ids and the ledger answers the ones
//     that settled: none runs twice.
//   - Stop, or the turn's context ending, stops the loop at its next safe
//     point within a second, without an eino checkpoint: a stopped turn
//     resumes from the runtime's own.
//   - Compaction is reported through Sink.Compacted with the user messages
//     it kept, so the transcript compacts the same way. Accepted write_todos
//     updates are journaled as PlanEvent (x.apps.plan) through
//     runtime.EventSink, which the engine's sink implements.
//   - A user message's attachments ride on it as ids; with Input.Hydrate
//     they are read into a copy of each model request (attachments.go):
//     text after the message's own, images as image parts. Neither the
//     checkpoint nor the transcript holds their bytes.
//
// # Provenance
//
// Ported from providers/app-studio/api (v1 line counts):
//
//   - assistant_eino_model.go (646): models.go. Chat Completions with the
//     content backfill and the temperature and reasoning-effort rules, and
//     native Gemini (API key or Vertex service account). The native
//     Anthropic Messages adapter (provider-sdk/anthropicmodel) is not
//     ported: an anthropic provider is called through its OpenAI-compatible
//     Chat Completions endpoint, as the model runtime does.
//   - assistant_eino_responses.go (598), assistant_eino_responses_stream.go
//     (218): responses.go, responses_stream.go, as they were.
//   - assistant_model_selection.go (211): replaced by resolve.Settings and
//     the plan's Model, Fallbacks and Resolve; TransportOf picks the
//     adapter from the provider type and the Model's wire.
//   - assistant_eino_recovery.go (809): recovery.go: the stream timeouts,
//     retry on retryable statuses, context-overflow detection and the
//     oldest-group eviction retry, patchtoolcalls. The serialized-cookie
//     redaction of tool errors is reduced to the header pattern.
//   - assistant_eino_compaction.go (1026): compaction.go, with the Codex
//     prompt and preamble now runtime.CompactionPrompt and SummaryPrefix.
//     It triggers at 75% of the window, as the model runtime does, instead
//     of an environment-configured token count.
//   - assistant_eino_reduction.go (177): reduction.go; the workspace
//     mutation rewriter is the apps add-on's, as Reduction.Rewrite.
//   - assistant_eino_engine.go (1642), assistant_eino_lifecycle.go (1081),
//     assistant_eino_callbacks.go (410), assistant_eino_interrupt.go (304):
//     runtime.go, middleware.go and tools.go, the generic part: the deep
//     agent, the turn loop, the lifecycle hooks, streaming, interrupts and
//     resume, the checkpoint store, the stop watcher.
//   - assistant_eino_state.go (3669): state.go, the generic part (the model
//     call ordinal, steering deferral after a compaction, the plan, the
//     conversation); the rest is project state.
//   - assistant_eino_plan_progress.go (163): plan.go.
//   - assistant_tool_batch_admission.go (741): batch.go: batch validation,
//     argument canonicalization, stable call ids, and the read/write gate
//     by tool effect. The per-path ordering of workspace calls is the apps
//     add-on's.
//   - assistant_turn_failures.go (376): its turn summary of failed items is
//     the transcript's (failed tool items); how a run ended is classified in
//     runtime.go (outcome): completed, the iteration notice, canceled,
//     failed.
//   - assistant_eino_session.go (267): project session values; the apps
//     add-on supplies its snapshot as System parts.
//
// Replaced by the shared layer: assistant_threads.go (2174),
// assistant_thread_mirror.go (894), assistant_thread_projection.go (196),
// assistant_supervisor.go (2249), assistant_supervisor_http.go (1838),
// assistant_run_event_ledger.go (1153), assistant_run_manager.go (217),
// assistant_checkpoint.go (1756), assistant_idempotency.go (225),
// assistant_busy.go (135), and the tool adapter assistant_eino_tool.go
// (2319), whose approval, ledger and settlement are tools.Assemble's.
//
// Dropped: the rollout budget (assistant_eino_rollout_budget.go, 377),
// the CodexPOC optimization modes (assistant_eino_optimization.go, 455),
// audit (assistant_audit.go, 1527), spend (assistant_spend.go, 496; usage
// is priced on Outcome.Usage), replica affinity and claims, work timing
// (assistant_work_timing.go, 68), progress reminders and report_progress
// (assistant_eino_progress.go, 128, assistant_eino_progress_reminder.go,
// 101), the model-output projection of tool results
// (assistant_eino_tool_output.go, 277), and legacy checkpoint upgrades.
//
// Still the apps add-on's to supply, as tools.Sources, middleware and
// TurnOptions:
//
//   - sandbox and exec: assistant_exec_command.go (1946),
//     assistant_runtime_tools.go (1320), assistant_run_sandbox_core.go
//     (1228), assistant_run_sandbox_lifecycle.go (1220),
//     assistant_run_sandbox_protocol.go (840),
//     assistant_run_sandbox_cache.go (671),
//     assistant_run_sandbox_policy.go (369), assistant_run_sandbox_watch.go
//     (216);
//   - file tools: assistant_tool_registry.go (802),
//     assistant_eino_filesystem.go (520, as TurnOptions.Filesystem's
//     backend), assistant_eino_read_file_projection.go (730);
//   - preview and browser: assistant_preview_inspection.go (471),
//     assistant_preview_inspection_browser.go (2195),
//     assistant_preview_inspection_eino.go (297),
//     assistant_preview_interaction.go (518),
//     assistant_preview_native_browser.go (2721),
//     assistant_preview_source_fence.go (171);
//   - workflow and planning graph tools: assistant_workflow.go (1650);
//   - action feed renderers: assistant_action_feed.go (1636);
//   - read-before-write permission: assistant_permission.go (681), as an
//     Approver or tool middleware.
//
// No eino-examples module is used: v1's approval tool from it is replaced
// by the shared approver, whose park the bridge turns into an interrupt.
package adk
