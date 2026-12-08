---
{"schema":1,"id":"design.ai.selection-handoff-and-proposals","title":"Selection hand-off and proposal review","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"requestAgentComposer and ProposalReview bridge provider selections to the workspace agent overlay without auto-sending."},"appliesTo":["portal","provider-portals","portalkit","agentkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/ai/selection-handoff-and-proposals.md#selection-hand-off-and-proposal-review","role":"design"},{"path":"provider-sdk/portalkit/agent-context.ts","role":"implementation"},{"path":"portal/src/providers/providerContext.ts","role":"implementation"},{"path":"portal/src/components/AgentOverlay.vue","role":"implementation"},{"path":"provider-sdk/agentkit-vue/ProposalReview.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Selection handoff and proposal review contract","status":"not-run"}]},"relatedDocuments":[{"id":"design.ai.agent-overlay","relation":"related"},{"id":"design.components.provider-agent-context","relation":"related"}]}
---

# Selection hand-off and proposal review

## Selection hand-off (`requestAgentComposer`)

In addition to passive `publishAgentContext`, authoring providers expose **Ask
Agent** on active selections (slide objects, spreadsheet ranges, document text).
Calling `railgridContext.requestAgentComposer(selection, options)`:

1. Validates and freezes a bounded `AgentComposerSelection` payload (`resource`,
   optional `revision`, `text`, `label`, `range`, `pageInstructions`, `metadata`).
2. Opens and expands the Workspace Agent overlay.
3. Prefills the composer prompt and attaches the bounded selection context,
   keeping user confirmation explicit (**never auto-sends a turn**).
4. Returns `{ accepted: true }` or `{ accepted: false, reason }` without
   throwing when no overlay or active context is mounted.

## Proposal review (`ProposalReview`)

When an agent returns an edit proposal back inside a provider (`AgentKit`
`ProposalReview.vue`), display saved vs. proposed changes clearly with **Apply**
(through the provider's normal conditional/optimistic save path), **Dismiss**,
and explicit stale-target warning (`InlineNotification`) if the head revision
moved since the proposal was generated. Use shared `.k-spin` during active runs.
