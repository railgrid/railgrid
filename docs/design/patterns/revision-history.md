---
{"schema":1,"id":"design.patterns.revision-history","title":"Revision history and restore","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"Shared RevisionList standardizes grouped entries, timestamps, human attribution, and restore flow."},"appliesTo":["provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/revision-history.md#revision-history-and-restore","role":"design"},{"path":"provider-sdk/portalkit-vue/RevisionList.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/ConfirmDialog.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Revision history contract review","status":"not-run"}]},"relatedDocuments":[{"id":"design.patterns.authoring-workbench","relation":"related"},{"id":"design.components.inline-notification","relation":"related"},{"id":"design.components.confirm-dialog","relation":"related"}]}
---

# Revision history and restore

## Entry point and terminology

Expose history from the `History` toggle in `EditorHeader` and label the panel
**Version history**. Multi-view panels (`Activity`) use PortalKit `Tabs` to place
`Versions` beside `Views` or `Edits`.

## RevisionList and human attribution

Group revisions by date (`Today`, `Yesterday`, or calendar date). Each entry
displays:

- Human-friendly version title or change summary (never raw Kubernetes
  `metadata.generation` counters such as `Checkpoint #N` or opaque revision IDs).
- Resolved human author display name (never raw `railgrid:static:...` service
  principals) and `ResourceTimestamp`.
- `Current` badge on the active head revision; `Preview` and `Restore` actions
  on historical entries (never ship permanently disabled placeholder buttons).

## Preview and restore

Entering historical preview displays an `InlineNotification` banner (*Viewing
version from …*) with **Restore** and **Back to current** actions above the
read-only canvas or diff view. Providers own domain diff rendering (side-by-side
Markdown diff vs. visual slide/grid preview). Restoring confirms via
`ConfirmDialog` and creates a new head revision so prior history stays intact.
Backends should coalesce rapid micro-edits from the same author window rather
than emitting one revision per keystroke or cell edit.
