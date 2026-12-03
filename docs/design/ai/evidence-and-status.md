---
{"schema":1,"id":"design.ai.evidence-and-status","title":"AI evidence and status truthfulness","kind":"policy","status":"active","authority":{"design":"normative","implementation":"canonical"},"implementation":{"state":"partial","notes":"App Studio ships bounded progress/action disclosure, pause-aware worked duration, preview evidence states, and exact-commit release/promotion states. Agents additionally implements source-revalidated captured results and provider-pinned, read-only MCP App result views; generic confidence and cross-product artifact provenance remain unshipped. The MCP App host is a reviewed-provider POC; deployed-stack acceptance remains pending. Agents links assistant-cited platform objects only from transcript evidence (tool sources and attachments), and the host shell revalidates the cited UID as the viewer on every destination open, and returns to the citing message; App Studio's assistant does not yet cite."},"appliesTo":["app-studio","agents"],"owner":"design-system","canonicalSource":[{"path":"docs/design/ai/evidence-and-status.md#ai-evidence-and-status-truthfulness","role":"design"},{"path":"providers/app-studio/portal/src/assistantActionFeed.ts","role":"implementation"},{"path":"providers/app-studio/portal/src/assistantTrace.ts","role":"implementation"},{"path":"providers/app-studio/portal/src/assistantProgress.ts","role":"implementation"},{"path":"providers/app-studio/portal/src/previewState.ts","role":"implementation"},{"path":"providers/app-studio/portal/src/promotionState.ts","role":"implementation"},{"path":"providers/app-studio/portal/src/ReleasePipeline.vue","role":"implementation"},{"path":"providers/app-studio/portal/src/previewState.test.mjs","role":"reference"},{"path":"providers/app-studio/portal/src/promotionState.test.mjs","role":"reference"},{"path":"providers/app-studio/portal/src/assistantActionFeed.test.mjs","role":"reference"},{"path":"providers/app-studio/portal/src/assistantProgress.test.mjs","role":"reference"},{"path":"providers/agents/portal/src/artifactIntegrity.ts","role":"implementation"},{"path":"providers/agents/portal/src/mcpAppHost.ts","role":"implementation"},{"path":"providers/agents/portal/src/components/InlineMcpApp.vue","role":"implementation"},{"path":"providers/agents/portal/src/components/McpAppViewer.vue","role":"implementation"},{"path":"providers/agents/portal/src/views/AgentChat.vue","role":"implementation"},{"path":"providers/agents/portal/src/test/artifact-integrity.test.ts","role":"reference"},{"path":"providers/agents/portal/src/test/inline-mcp-app.test.ts","role":"reference"},{"path":"providers/agents/portal/src/test/mcp-app-host.test.ts","role":"reference"},{"path":"provider-sdk/agentkit/resourceCitations.ts","role":"implementation"},{"path":"provider-sdk/agentkit-vue/AIResourceReferences.vue","role":"implementation"},{"path":"provider-sdk/mcpsources/sources.go","role":"implementation"},{"path":"providers/agents/resulttypes/citation.go","role":"implementation"},{"path":"providers/agents/portal/src/views/ChatMessage.vue","role":"implementation"},{"path":"providers/agents/portal/src/test/resource-citations.test.ts","role":"reference"},{"path":"portal/src/composables/useExpectedObjectCheck.ts","role":"implementation"},{"path":"portal/src/providers/resourceNavigation.ts","role":"implementation"},{"path":"portal/src/providers/resourceNavigation.test.mjs","role":"reference"}],"verification":{"state":"partial","checks":[{"kind":"command","ref":"make verify-design-docs","status":"passing","evidence":"The design knowledge-base metadata, IDs, sources, and links validate."},{"kind":"test","ref":"providers/app-studio/portal/src/previewState.test.mjs","status":"not-run","evidence":"Portal dependencies are not installed in this worktree."},{"kind":"test","ref":"providers/app-studio/portal/src/promotionState.test.mjs","status":"not-run","evidence":"Portal dependencies are not installed in this worktree."},{"kind":"test","ref":"providers/app-studio/portal/src/assistantActionFeed.test.mjs","status":"not-run","evidence":"Portal dependencies are not installed in this worktree."},{"kind":"test","ref":"providers/app-studio/portal/src/assistantProgress.test.mjs","status":"not-run","evidence":"Portal dependencies are not installed in this worktree."},{"kind":"test","ref":"2026-10-23 MCP App review corrections","status":"passing","evidence":"35 focused tests across artifact integrity, attended MCP streaming, inline result journeys and the MCP host passed. This is local test evidence, not deployed-stack acceptance."},{"kind":"test","ref":"2026-12-03 resource citation live smoke","status":"passing","evidence":"On a local Tilt stack with a scripted OpenAI-compatible model standing in for the LLM: a get_edge_status source rendered as a link, prose-only and unread references stayed plain text, showing the transcript made zero resource reads, opening made one UID check, a recreated object raised the replaced confirmation, a deleted one raised a notice, and Back to agent thread returned to the citing message; light and dark captured. Not deployed-stack acceptance."}]},"relatedDocuments":[{"id":"design.ai.app-studio-conversation","relation":"see-also"},{"id":"design.ai.agents-autonomy-and-runs","relation":"see-also"},{"id":"design.patterns.resource-reads","relation":"extends"},{"id":"design.quality.review-checklist","relation":"see-also"}]}
---

# AI evidence and status truthfulness

App Studio assistant, preview, and release surfaces must say what the system observed, what is still running, and what
remains unverified. A route being reachable, a process being healthy, or a
workflow reporting success is evidence for that narrow boundary; it is not a
license to claim rendered behavior, interaction success, deployment, or access.

## App Studio shipped contract

### Progress and action evidence stay distinct

App Studio assistant progress is user-facing commentary. The action feed is a bounded,
server-owned activity record. The feed accepts an allowlisted vocabulary of
action kinds and statuses, including running, waiting, succeeded, skipped,
failed, rejected, canceled, retrying, and recovered. Plan items are not rendered
as action rows. Opaque successful `other` events stay hidden, while waiting and
failure states remain visible so a silent failure cannot look like success.

Only adjacent, ordinary successful file reads or edits may be grouped. Keep
commits, clarifications, diagnostics, execution disclosures, milestones, and
all non-success states separate. The trace orders progress and action items by
their server sequence; it must not reorder evidence into a more reassuring
story.

### Worked time respects pauses

The App Studio server snapshot is authoritative. A client may advance a running display
between snapshots, but it must freeze the estimate during approval/input pauses
and use the terminal snapshot for the final value. Reload or reconnect may not
double-count elapsed time or make a terminal run appear to have continued.

### Preview states name the evidence boundary

App Studio development preview labels have deliberately narrow meanings:

- **Pending** or **Starting** means there is not yet a usable preview URL.
- **Loading** means a URL exists but the current document has not connected.
- **Loaded** means the current document handshake connected.
- **Loaded unverified** means the frame is rendered but the document/evidence
  bridge is unavailable (or the preview is deliberately tokenless); it must not
  be called fully verified.
- **Error** means authorization/recovery failed, not merely that an advisory
  console or annotation bridge is unavailable after a rendered frame loaded.

URL reachability and runtime readiness do not prove rendered content, data flow,
accessibility, or interaction behavior. Use a native browser receipt or the
supported preview inspection path for those claims; do not invent an assertion
from arbitrary page text, console output, or a successful navigation.

### Release and production states are separate gates

The App Studio release pipeline presents commit, build, verify, deploy, and access as
separate steps. CI success is explanatory evidence until exact-commit component
images are observed. A workflow run explains the selected release only when its
reported head SHA matches the reviewed commit; stale or unpinned runs remain
inconclusive. Partial artifacts, delayed registry observations, unavailable
status, and terminal failures retain distinct states.

App Studio production is not **ready** merely because a rollout was requested or a
provider says `Ready`. The requested rollout revision must be observed, and the
deployed image values must match the selected release. External access is live
only when the publication is ready and a URL exists. Keep an old production
release visibly online while a newer release is still building or converging.

## Agents attended artifacts and MCP App results

Agents captures a successful tool result against its exact run, session, and
call receipt. Before returning source-backed data, recorded input, or app HTML,
the attended backend rechecks the current caller's required actions against
each exact source object UID. The portal treats artifact metadata as a pointer,
not evidence that bytes remain authorized, and performs a fresh attended read
before opening a result. Loading and failed reads do not retain an earlier
renderable result.

The browser verifies SHA-256 over the exact UTF-8 result string and, whenever
recorded input is supplied, requires and verifies its exact input digest. An
MCP App mounts only when the backend supplies an independent provider/resource/
HTML pin, the pin matches the App metadata, and the exact HTML bytes hash to
that pin. Missing or mismatched identity, digest, or bytes fail closed for the
App. An unavailable App does not prevent explicit captured JSON disclosure
when result identity and content checks still pass. Cached captures contain metadata only.

A mounted App is a presentation of the entire authorized result and recorded
arguments after limited credential-like key-name filtering. That filter cannot
guarantee arbitrary values contain no secrets; captured inputs, results, and
app HTML must not contain secrets. The portal grants no MCP capabilities and
does not treat an App's rendering as additional source evidence, freshness
evidence, or approval of the content. This boundary is specific to Agents'
reviewed-provider MCP App view; it does not establish generic artifact lineage
across AI products.

## Agents resource citations

An Agents reply links a platform object only when the transcript holds evidence
that the object was read: a provider tool result's sources or a resource the
user attached, each with its UID. The model cites a short reference derived
from that UID; the portal resolves it against the loaded transcript and the
provider's declared resource routes. An unknown, ambiguous, namespaced or
unroutable reference renders as the plain name, and so does every name that
only appears in prose. Never infer a link from text matching or a workspace
inventory, and never let link text name a different object than the evidence.

Showing a transcript reads no resources. A citation link carries the cited
object's UID, and the host shell checks it on the destination page, however the
page was opened: one read, as the viewer. A different UID under the same name is
reported as replaced, above the current object the page shows; a deleted or
unreadable object is reported in the same place. The notice is an
[inline notification](../components/inline-notification.md) owned by the host,
so a provider page cannot claim or hide it, and a read that fails for any other
reason shows nothing rather than a guess. A link is a pointer to an object at
the time it was read, not evidence that the object is unchanged now. The return
link names the citing message only when that message has a stored transcript
identity.

## Copy and implementation rules

Use the smallest truthful verb and include the missing boundary where it helps:
“Preview loaded; document verification is unavailable,” “Build succeeded;
verifying release images,” “Waiting for the requested rollout,” or “Production
is running. Resolving external access…” are materially different outcomes.
Never turn a stale, missing, partial, or unavailable observation into a green
terminal badge. Preserve the distinction between commit, CI, artifact, deploy,
access, route, runtime, rendered, and interaction evidence in summaries and
assistive text.

## Explicit exclusions and gaps

- App Studio has no shipped generic confidence or uncertainty vocabulary. Do not add
  confidence percentages, model-certainty badges, or vague “AI verified” copy
  where concrete evidence states are available.
- App Studio has no generic undo or reversal contract. Cancellation and denial stop or
  prevent an eligible action; they do not reverse an effect that already ran.
- App Studio has no general generated-artifact provenance contract. Exact commit/image
  evidence gates this release pipeline, but the product does not yet provide a
  universal lineage record from an assistant output through generated files to
  a deployed artifact.
- Raw error strings in current App Studio views are implementation
  observations under privacy/sanitization review. They are not normative copy;
  new surfaces should use bounded, structured error categories and safe next
  steps rather than blindly echoing backend messages.
