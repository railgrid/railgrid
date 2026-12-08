---
{"schema":1,"id":"design.patterns.anchored-comments","title":"Anchored comments and discussion threads","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"Shared CommentThread and CommentsPanel primitives handle filtering, display names, replies, and resolve semantics while each provider keeps its domain anchor rendering."},"appliesTo":["provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/anchored-comments.md#anchored-comments-and-discussion-threads","role":"design"},{"path":"provider-sdk/portalkit-vue/CommentThread.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/CommentsPanel.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Cross-provider comments contract review","status":"not-run"}]},"relatedDocuments":[{"id":"design.patterns.authoring-workbench","relation":"related"},{"id":"design.components.timestamp","relation":"see-also"}]}
---

# Anchored comments and discussion threads

## Anchor ownership boundary

Each provider owns where a comment attaches on its canvas (slide coordinate or
object pin, sheet cell/range marker + hover card, document text highlight or
floating margin thread). PortalKit `CommentsPanel` and `CommentThread` own the
discussion panel anatomy and thread lifecycle.

## Thread and panel anatomy

- **`CommentsPanel`:** provides `Open`, `Resolved`, and `All` filter controls,
  optional search, and an explicit **New comment** button in both the panel
  header and empty state (never bury thread creation behind an unlabeled `⋯`
  menu).
- **`CommentThread`:** renders human author display names (never raw
  `railgrid:static:...` principals), `ResourceTimestamp`, anchor jump badge,
  comment body, emoji/text reactions, human replies, resolve/reopen toggle, and
  optional **Ask Agent** handoff.
- **Orphaned anchors:** when an underlying block, cell, or slide object is
  deleted or edited away, mark the thread clearly as orphaned/drifted rather
  than silently discarding discussion history.
- **Updates digest:** workspace-wide mentions and followed-thread activity
  continue to route to the workspace `Updates` feed where available.
