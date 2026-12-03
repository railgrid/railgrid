---
{"schema":1,"id":"design.patterns.threads","title":"Threads","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"canonical"},"implementation":{"state":"shipped","notes":"Implemented across AgentOverlay cross-agent drawer, useThreadsStore, PortalKit threads normalizer, and Agents threads verb + handoff."},"appliesTo":["portal","provider-portals","portalkit","agents"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/threads.md#threads","role":"design"},{"path":"portal/src/components/AgentOverlay.vue","role":"implementation"},{"path":"portal/src/stores/threads.ts","role":"implementation"},{"path":"provider-sdk/portalkit/threads.ts","role":"implementation"}],"verification":{"state":"partial","checks":[{"kind":"command","ref":"make test-portal","status":"passing"}]},"relatedDocuments":[{"id":"design.patterns.navigation-and-feedback","relation":"see-also","path":"docs/design/patterns/navigation-and-feedback.md"},{"id":"design.ai.agent-overlay","relation":"see-also","path":"docs/design/ai/agent-overlay.md"}]}
---

# Threads

Threads is the single workspace-scoped place showing what agents need from the
caller (**Needs you**) and what they have said since the caller last looked
(**Unread** and **Recent**).

## Sections and actions

- **Needs you:** pending approvals and questions across enabled agents. Plain
  tool approvals expose quick-action buttons (`Approve`, `Deny`); structured
  questions and grant-scoped approvals open the agent's own thread.
- **Unread:** conversations where an agent posted after the caller's per-user
  `lastReadAt` timestamp, showing a plain-text preview.
- **Recent:** collapsed by default, listing conversations active in the last 14
  days without previews.

## One page assistant, specialists in Agents

The side panel remains the single **Workspace assistant** for the page in view.
When a request belongs to a specialist agent, the assistant offers a
platform-rendered **hand-off card** (`Open its thread`) from a validated `handoff`
tool result, opening a new thread with that agent and the message pre-filled as
an unsent draft.
