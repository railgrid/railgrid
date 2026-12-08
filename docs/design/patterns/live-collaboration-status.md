---
{"schema":1,"id":"design.patterns.live-collaboration-status","title":"Live collaboration status and presence","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"Shared SaveStatus and PresenceStack components live in PortalKit Vue."},"appliesTo":["provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/live-collaboration-status.md#live-collaboration-status-and-presence","role":"design"},{"path":"provider-sdk/portalkit-vue/SaveStatus.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/PresenceStack.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Cross-provider status and presence review","status":"not-run"}]},"relatedDocuments":[{"id":"design.patterns.authoring-workbench","relation":"related"},{"id":"design.components.status-badge","relation":"see-also"}]}
---

# Live collaboration status and presence

Document persistence and real-time sync are distinct from Kubernetes resource
health (`StatusBadge`). Use `SaveStatus` and `PresenceStack` inside
`EditorHeader`.

## SaveStatus state machine

`SaveStatus` renders as a quiet 12px monospace indicator with a crisp icon—not a
rounded KRM status pill:

| State | Copy | Semantic tone / action |
|---|---|---|
| `saved` | `Saved` (or relative timestamp) | Neutral, no action |
| `saving` | `Saving…` | Neutral `.k-spin`, no action |
| `unsaved` | `Unsaved` | Neutral, optional explicit Save |
| `live` | `Live editing` | Accent dot/icon, session live |
| `viewing-live` | `Viewing live` | Accent eye/wifi, read-only live |
| `reconnecting` | `Reconnecting…` | Warning `.k-spin` |
| `offline` | `Offline` | Warning |
| `view-only` | `View only` | Neutral |
| `error` | `Not saved` | Danger + `Retry` |
| `conflict` | `Edit conflict` | Warning + recovery choices |

## PresenceStack

Display up to 3 equal-width circular initials avatars (`22px` true circles) plus
a `+N` overflow badge. Activating the control opens an anchored popover listing
active viewers with **You** labeled on the local viewer, and explicit states
for `connecting` and `unavailable`.

## Conflict resolution

When an optimistic save conflicts with newer server revisions, offer explicit
non-destructive choices using `InlineNotification` `#actions`: **Merge onto
latest**, **Save as a copy**, and **Discard and reload**.
