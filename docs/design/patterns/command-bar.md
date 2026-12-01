---
{"schema":1,"id":"design.patterns.command-bar","title":"Command Bar & Composer Slash Commands","kind":"pattern","status":"draft","authority":{"design":"normative","implementation":"canonical"},"implementation":{"state":"shipped","notes":"Implemented across host CommandBar, commands registry, DashboardPage slash actions, and AgentKit slash command palette."},"appliesTo":["portal","provider-portals","portalkit","agentkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/patterns/command-bar.md#command-bar","role":"design"},{"path":"portal/src/components/CommandBar.vue","role":"implementation"},{"path":"portal/src/lib/commands.ts","role":"implementation"},{"path":"provider-sdk/agentkit-vue/AICommandPalette.vue","role":"implementation"}],"verification":{"state":"partial","checks":[{"kind":"command","ref":"make test-portal","status":"passing"}]},"relatedDocuments":[{"id":"design.patterns.navigation-and-feedback","relation":"see-also","path":"docs/design/patterns/navigation-and-feedback.md"},{"id":"design.ai.agent-overlay","relation":"see-also","path":"docs/design/ai/agent-overlay.md"}]}
---

# Command bar

The command bar (`⌘K` / `Ctrl+K`) and composer `/` menus share a single command catalog across the Railgrid portal.

## Entry points

- **Global command bar**: `⌘K` (macOS) or `Ctrl+K` (Linux/Windows) anywhere outside editable inputs, or the `"Search and run"` footer button in the navigation rail.
- **Home composer `/`**: typing `/` at the start of the Home composer opens an inline **Actions** list (replacing the legacy `"Go to"` shortcut drawer). Selecting an action runs it and clears the draft; `Escape` dismisses without clearing.
- **Overlay composer `/`**: typing `/` in the assistant side-panel composer surfaces host **Actions** above AgentKit's built-in `/skill` and `/resource` commands, dispatching `railgrid-overlay-command` back to the host.

## Command model & ranking

- Commands are grouped into **Recent** (up to 5 per viewer and workspace in `localStorage`), **Actions**, and **Go to**.
- Search matches across `title`, `keywords`, `description`, and `source`, ranking title prefixes > word prefixes > substrings, and ordering **Actions** ahead of **Go to**.
- Non-empty queries in the global command bar also offer an **Ask the assistant** row at the bottom when the assistant overlay is available.

## Provider contributions (`spec.serving.ui.commands`)

Providers declare action commands under `spec.serving.ui.commands` in `manifest.yaml` (and its Helm chart copy):
- Static commands specify `name`, `title`, optional `description`, `keywords`, `subPath` or `hash`, and `adminOnly`.
- `forEach` commands name a resource in `spec.export.resources[]` and expand `{name}` per accessible resource instance (capped at 50 items, refreshed at most once per minute).
