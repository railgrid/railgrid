---
{"schema":1,"id":"design.components.ask-control","title":"Ask control","kind":"component","status":"draft","authority":{"design":"normative","implementation":"canonical"},"implementation":{"state":"shipped","notes":"Implemented via PortalKit AskButton.vue and host askAgent/askAgentAvailable callbacks."},"appliesTo":["portal","provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/components/ask-control.md#ask-control","role":"design"},{"path":"provider-sdk/portalkit-vue/AskButton.vue","role":"implementation"},{"path":"portal/src/providers/providerContext.ts","role":"implementation"},{"path":"portal/src/components/AgentOverlay.vue","role":"implementation"}],"verification":{"state":"partial","checks":[{"kind":"command","ref":"make verify-design-docs","status":"passing","evidence":"Metadata, sources, and links validate."}]},"relatedDocuments":[{"id":"design.components.provider-agent-context","relation":"see-also","path":"docs/design/components/provider-agent-context.md"},{"id":"design.ai.agent-overlay","relation":"see-also","path":"docs/design/ai/agent-overlay.md"}]}
---

# Ask control

## Purpose

`AskButton` opens the workspace assistant with a pre-drafted, unsent question
about a resource that needs attention.

## Use when

- Next to a status that needs attention (for example a non-Ready service,
  disconnected edge, or upgrade-available agent).
- In a detail header when the resource itself is degraded or has an available
  upgrade.

## Avoid when

- On every healthy row in a table or card grid.
- When `ctx.askAgentAvailable !== true` or `ctx.askAgent` is absent.

## Anatomy and variants

- `row`: compact ghost button (`k-btn k-btn--ghost k-btn--sm`) labeled `Ask why`.
- `header`: ghost button (`k-btn k-btn--ghost`) with the assistant `Hexagon`
  glyph labeled `Ask`.
- At most one Ask control per row.

## Behavior

Clicking `AskButton` calls `ctx.askAgent({ question, resource, surface })`,
which opens the assistant panel in a new conversation, drafts the plain-text
question into the composer, and focuses the composer without sending. If page
context is turned on, `resource` is prepended to the context envelope.

## Content

- Row variant copy: `Ask why`.
- Header variant copy: `Ask`.
- Question text is single-line plain text up to 500 characters.

## Layout and responsive behavior

Fits inline in header action groups and row action cells using standard ghost
button sizing without wrapping or truncating the label.

## Accessibility

Uses a native `<button type="button">` with `aria-label="Ask the assistant: {question}"`
and `aria-hidden="true"` on the decorative header icon.

## Code and evidence

- Canonical component: `provider-sdk/portalkit-vue/AskButton.vue`
- Host bridge: `portal/src/components/AgentOverlay.vue`, `portal/src/stores/agentOverlay.ts`

## Related guidance

- [Provider-published Agents context](provider-agent-context.md)
- [Workspace agent overlay prototype](../ai/agent-overlay.md)
