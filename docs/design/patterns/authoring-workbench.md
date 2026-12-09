---
{"schema":1,"id":"design.patterns.authoring-workbench","title":"Authoring workbench shell","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"Shared EditorHeader, EditorToolbar, EditorDock, and ShareDialog recipes are added to PortalKit; provider adoption proceeds incrementally."},"appliesTo":["provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/authoring-workbench.md#authoring-workbench-shell","role":"design"},{"path":"provider-sdk/portalkit-vue/EditorHeader.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/EditorToolbar.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/EditorDock.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/ShareDialog.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Cross-provider authoring workbench alignment","status":"not-run"}]},"relatedDocuments":[{"id":"design.patterns.fluid-shell","relation":"prerequisite"},{"id":"design.patterns.live-collaboration-status","relation":"related"},{"id":"design.components.editing-toolbar","relation":"related"},{"id":"design.quality.exceptions","relation":"see-also"}]}
---

# Authoring workbench shell

Workplace authoring providers (Documents, Sheets, Slides) share one full-bleed
workbench shell requested via `railgrid-layout-change` (`fullBleed: true`) on
mount and every route transition.

## Row 1 · EditorHeader (48px)

`EditorHeader` owns identity, save/sync state, collaboration presence, and
workbench chrome—never bespoke domain formatting tools:

1. **Left cluster:** optional sidebar toggle, back link (`ResourceBackLink` shape,
   icon-only below tablet widths), kind icon, inline-editable title button
   (click or `F2` to edit inline; `Enter` commits, `Escape` cancels),
   `SaveStatus`.
2. **Right cluster:** `PresenceStack`, quiet inspector toggles (`Comments`,
   `History`, and any secondary inspector), one solid-accent primary **Share**
   button, and an overflow `ActionMenu`.

## Row 2 · EditorToolbar (optional)

Providers with persistent formatting or insert bars (Slides, Sheets) place them
in a dedicated second-row `EditorToolbar` (`role="toolbar"`), keeping calm
slash-first editors (Documents) free of permanent top tool chrome. On narrow
viewports (`<= 580px`), `EditorToolbar` stays a horizontally scrollable single
strip or collapses secondary controls into an overflow menu rather than wrapping
across many lines.

## Workspace track, EditorDock, and phone ordering

- **Optional left rail** (slide filmstrip or document page tree) sits beside the
  content canvas.
- **Content canvas** owns vertical/2D scroll and honors `--k-ai-dock-pad`
  (`76px` trailing clearance on fixed bottom bars such as Speaker Notes and
  Sheet status bars) so bottom-right controls never sit underneath the host
  Agent launcher.
- **`EditorDock`** (`320–440px`, keyboard- and pointer-resizable, persisted per
  provider) hosts one active inspector at a time (without top-level dock tabs).
  Multi-view inspectors (`Page activity`, `Activity`) use PortalKit `Tabs`
  inside the dock body.
- **Phone (`< 768px`) order:** compact two-row `EditorHeader`, horizontally
  scrollable `EditorToolbar` (when present), canvas, bottom rail strip, and
  `EditorDock` as a full-height sheet.
- **`ShareDialog`** opens as a native modal `<dialog>` (`k-modal-overlay`) and
  supports an in-dialog subview slot (such as Documents publication preview)
  so secondary flows never stack a second modal dialog on top.
