# Add-on UI & Visual Guide

Railgrid add-on pages render directly in the Console's light DOM. The Console
default theme is **light** (`html.light`), using the sharp **"Violet Circuit"**
token set (`6px` cards, `4px` controls, `3px` square badges — never rounded
pill cards, never dark hex fallbacks on light pages, and never invented token
names like `--color-border`).

---

## 1. Canonical CSS Tokens

Always reference semantic `var(--color-*, <light-fallback>)` variables so your
styles track both Light (default) and Dark Console themes seamlessly:

| Role | Token | Light Default | Dark Base | Notes |
| --- | --- | --- | --- | --- |
| Page canvas | `--color-surface` | `#f1f1f6` | `#0a0b12` | Page background behind cards |
| Card / panel fill | `--color-surface-raised` | `#ffffff` | `#111320` | Use on cards, panels, sidebars |
| Recessed / pill fill | `--color-surface-overlay` | `#eaeaf2` | `#171927` | Hover wells, muted badges, headers |
| Hover fill | `--color-surface-hover` | `#e3e3ee` | `#1e2033` | Interactive row/chip hover |
| Subtle border | `--color-border-subtle` | `#e7e6f1` | `rgba(255,255,255,0.07)` | Cards, dividers, table rules (**never `--color-border`**) |
| Control border | `--color-border-default` | `#dfdeeb` | `rgba(255,255,255,0.11)` | Inputs, selects, ghost buttons, chips |
| Primary text | `--color-text-primary` | `#14152a` | `#e9e9f2` | Headings, body copy |
| Secondary text | `--color-text-secondary` | `#454866` | `#a7a9c2` | Labels, subtitles, descriptions |
| Muted text | `--color-text-muted` | `#60637b` | `#8587a1` | Timestamps, metadata captions |
| Accent | `--color-accent` | `#6b48e8` | `#8b6bff` | Primary CTA, selected filter/chip |
| Accent subtle fill | `--color-accent-subtle` | `rgba(107,72,232,0.1)` | `rgba(139,107,255,0.14)` | Tinted active state |
| Text on accent | `--color-on-accent` | `#ffffff` | `#0a0b12` | Foreground on `.k-btn--primary` |
| Status colors | `--color-success`, `--color-warning`, `--color-danger` | `#067246`, `#8f5500`, `#b22a32` | `#2fd6a0`, `#f0a63a`, `#ff5d5d` | Match `StatusBadge` semantics |
| Sky add-on tint | `--addon-tint-sky`, `--addon-tint-sky-bg` | `#075985`, `rgba(7,89,133,0.11)` | `#38bdf8`, `rgba(56,189,248,0.15)` | Use `--addon-tint-sky` for foreground/border and `--addon-tint-sky-bg` for subtle fill — never solid `--addon-tint-sky` behind text |

---

## 2. Header Icon, Section Tabs & Core `k-*` Recipes

- **Add-on Header Icon (`Spec.Logo`):** `AddonPage.vue` renders
  `<AddonLogo :logo="addon.logo" active />`, which tints inline base64 SVG
  masks in `--color-accent` (`text-accent`). Leaving `Spec.Logo` empty shows
  the muted gray fallback `<Blocks>` icon. Set a 24×24 stroke-only SVG in
  `main.go` with `addon.SVGLogo(...)` (validated by `Addon.validate()` and
  preserved by `PublishAddon` when omitted):

  ```go
  Spec: extensionsv1alpha1.AddonSpec{
      Description: "Monitor operational health and incidents.",
      Logo: addon.SVGLogo(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#8b6bff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" width="24" height="24"><circle cx="12" cy="12" r="10" /><polyline points="12 6 12 12 16 14" /></svg>`),
  },
  ```

- **Section Navigation (`<Tabs>`):** `AddonPage.vue` never renders a tab bar
  from `UI.Pages` — `UI.Pages` only populates the left sidebar. Every
  multi-section built-in add-on (`ai`, `code`, `infrastructure`, `agents`)
  renders `<Tabs>` (`@portal/portalkit/Tabs.vue`) inside its own `App.vue` on
  top-level section views and hides it on detail/create routes. Always use the
  default primary variant (never `secondary` or `compact` for top-level add-on
  sections), include `lucide-vue-next` icons and `href` (for middle-click /
  new-tab support), keep tab IDs/labels synced with `UI.Pages`, and never put
  section-switching buttons in `<ResourcePage>` `#actions`:

  ```vue
  <script setup lang="ts">
  import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
  import { Clock, Users } from 'lucide-vue-next'
  import { computed } from 'vue'

  const tabs = computed<PortalTabItem[]>(() => [
    { id: 'on-call', label: 'On call', icon: Clock, href: href('on-call') },
    { id: 'rotas', label: 'Rotas', icon: Users, href: href('rotas') },
  ])
  const showTabs = computed(() => route.value.page === 'on-call' || route.value.page === 'list')
  </script>

  <template>
    <div class="qs-app">
      <Tabs v-if="showTabs" :tabs="tabs" :active="activeTab" aria-label="On-call sections" @select="(id: string) => go(id)" />
      <!-- section views -->
    </div>
  </template>
  ```

  Ensure your root wrapper (e.g. `.qs-app`) sets `min-width: 0;` so horizontal
  tab overflow works cleanly inside flex layouts.

- **Buttons always need a modifier:** Bare `.k-btn` sets `border: 1px solid transparent` and `background: transparent`, making controls look like floating unbordered text. Always pair `.k-btn` with one of:
  - `.k-btn--primary` (main action)
  - `.k-btn--ghost` (bordered secondary action or toggle chip)
  - `.k-btn--text` (borderless inline action)
  - `.k-btn--danger` / `.k-btn--danger-solid` (destructive action)
- **Use `.k-card` or `ResourceSectionCard` for panels:** Cards use `--color-surface-raised`, `--color-border-subtle`, and `border-radius: 6px`. Never paint dark `#171827` or `#2c2d43` card borders/fills.
- **Selects, pickers, badges, typography:** For agent & conversation pickers or full-page chat chrome, use `<AgentThreadWorkspace>`, `<AgentPicker>`, and `<AgentSessionPicker>` from `@portal/agentkit/` rather than hand-wiring `<FormSelect>` into headers. Use `<FormSelect>` (`@portal/portalkit/FormSelect.vue`) for other dropdown pickers (workspace kinds, filters, forms) so menus match native Console styling rather than raw `<select>` controls. Use `.k-input` on text `<input>` / `<textarea>`, `.k-badge` for tags (`border-radius: 3px`), `.k-eyebrow` + `.k-kpi` for metric summary tiles, and wrap data tables in `.k-table` or `<ResourceTable>`.
- **Empty & first-run states (`<FirstRunGuide>`):** Use `@portal/portalkit/FirstRunGuide.vue` when a collection or workspace has zero records instead of rendering an empty searchable `<ResourceTable>`, fake `100%` KPIs, or empty charts. Pass `:steps="[]"` for a centered single-action empty state, or pass `FirstRunStep[]` with `:current-step` for a guided multi-step onboarding flow, and hide any duplicate header `.k-btn--primary` button while the guide is visible (gate on `loaded` so it never flashes before the first read completes).
- **Responsive layouts with `@container` queries:** Add-on views render beside the 220px Console sidebar (`1060px` usable width at `1280×800`), so viewport `@media` breakpoints trigger too late. Put `container-type: inline-size` on your content root and switch grid columns and toolbars with `@container` queries instead of `@media`.
- **Scoped styles in teleported `<ModalDialog>`:** `<ModalDialog>` teleports to `body`, which escapes an add-on's root wrapper class and drops scoped CSS rules. Call `provideModalPanelClass('<your-addon-root-class>')` (from `@portal/portalkit/modal-scope`) once in `App.vue` so every descendant `<ModalDialog>` merges that class onto its panel automatically, and use `panel-class` for dialog-specific overrides.

### Add-on UI Archetypes

Choose one of the three standardized shells before building pages:

| Archetype | Use when | Outer chrome & header | `UI.Pages` / `UI.ResourceRoutes` |
| --- | --- | --- | --- |
| **1. Standard CRUD / Resource** | Managing lists, forms, configs, and object details | `AddonPage` header + primary `<Tabs>` + `<ResourcePage>` / `<ResourceTable>` | `FullBleed: false` (default) |
| **2. Chat-Native Full-Bleed** | Dedicated conversational assistants (`Uses: agents`) | `<AgentThreadWorkspace>` (56px `AIConversationHeader`, hides host FAB) | `FullBleed: true` on thread route(s) |
| **3. Non-Chat Full-Bleed Workbench** | Editors, canvases, visual studios, timelines, builders | `<WorkbenchHeader>` (48px) + `<ToolbarButton>` / `<PanelToggle>` / `<SaveStatus>` + `provideWorkbenchChrome` | `FullBleed: true` on editor routes or studio pages |

Archetype 3 supports **two navigation modes** using the same `<WorkbenchHeader>`:

- **Library → Full-Bleed Editor (default for multi-item tools like Docs/Sheets/Slides):** Collection routes stay on Archetype 1 (`AddonPage` header + `<Tabs>` + `<ResourcePage variant="collection">`). Opening an item calls `ctx.setFullBleed?.(true)` and mounts `<WorkbenchHeader>` with `back-label` (`<- Documents`) — automatically claiming `agentThreadReturn` — plus an inline-editable `title`, `<SaveStatus>`, calm panel toggles, and at most one primary CTA (`primary-label`). Set `FullBleed: true` on the item's `UI.ResourceRoutes` entry so deep links render a neutral `48px` workbench skeleton with zero header flash.
- **Top-Level Persistent Workbench (for studio/canvas apps where users live in the workspace):** Set `FullBleed: true` on the top-level `UI.Pages` entry, omit `back-label` so `<WorkbenchHeader>` automatically renders the `< 768px` mobile drawer button (`mobile-nav="auto"`, calling `ctx.openNavigation()`), place a compact switcher or section tabs in `#center`, and pass `:focus-mode` when entering distraction-free mode (restore affordance such as `Esc` or a canvas button remains caller-owned).

### `<WorkbenchHeader>` & "Button-Calm" Topbar Contract

Call `provideWorkbenchChrome(() => props.ctx)` once in `App.vue` (from `@portal/portalkit/workbenchChrome`) to wire `agentThreadReturn`, workspace dock buttons, and `ctx.openNavigation()` into descendant headers without prop drilling. Never hand-build a custom `.my-topbar` or manual `<button @click="ctx.openNavigation()">`.

- **Geometry & tokens:** `48px` minimum height, `--color-surface-raised`, `1px solid var(--color-border-subtle)` bottom hairline, `13px / 600` title, `@container workbench-header (max-width: 640px)` collapse, and automatic `ResizeObserver`-driven compact mode (icon-only back link).
- **Button-calm hierarchy:** Group icon-only or compact `32px` borderless `<ToolbarButton>` / `<PanelToggle>` controls inside `<div class="k-workbench-header__group">` (auto-divided by `1px` vertical hairlines), render **at most one** `.k-btn--primary` button via `primary-label` / `primary-icon` (or `#primary`), and fold secondary actions into the quiet `<ActionMenu>` via `overflow-items` — never a row of bordered `.k-btn--ghost` boxes.
- **Back-link event contract:** `<WorkbenchHeader>` emits `back: []` with **zero arguments**. When using `<ResourceBackLink>` directly, write `@back="go('items')"` — never forward its already-`preventDefault()`ed `$event` into an `isPlainClick()`-guarded `go(path, $event)` handler, or clicks are silently swallowed.

```vue
<script setup lang="ts">
import WorkbenchHeader from '@portal/portalkit/WorkbenchHeader.vue'
import PanelToggle from '@portal/portalkit/PanelToggle.vue'
import SaveStatus from '@portal/portalkit/SaveStatus.vue'
import { History, MessageSquare, Share2 } from 'lucide-vue-next'
</script>

<template>
  <WorkbenchHeader
    :title="doc.title"
    back-label="Projects"
    :back-href="href('projects')"
    editable-title
    primary-label="Share"
    :primary-icon="Share2"
    :overflow-items="overflowItems"
    dock-subject="project"
    @back="go('projects')"
    @rename="renameProject"
    @primary="openShare"
    @select-overflow="handleOverflow"
  >
    <template #status>
      <SaveStatus :state="saveState" />
    </template>
    <template #actions>
      <div class="k-workbench-header__group" role="group" aria-label="Panels">
        <PanelToggle :icon="MessageSquare" label="Comments" :active="commentsOpen" :count="openCount" @click="toggleComments" />
        <PanelToggle :icon="History" label="History" :active="historyOpen" @click="toggleHistory" />
      </div>
    </template>
  </WorkbenchHeader>
</template>
```

- **Declarative `FullBleed` metadata:** Declare `FullBleed: true` on `extensionsv1alpha1.AddonPage` (for top-level full-bleed sections) or `extensionsv1alpha1.AddonResourceRoute` (for full-bleed deep-linked item editors) in `main.go`. `AddonPage.vue` uses this before the bundle mounts to hide standard padded chrome and display a neutral `48px` workbench skeleton.
- **Full-bleed workspace pages:** For dedicated conversational pages or split-pane workbenches that should fill the viewport edge-to-edge (hiding the redundant outer padding and top add-on header bar, just like **Agents → Threads**), use `<AgentThreadWorkspace :thread="thread" ...>` (`full-bleed` by default) or pass `full-bleed` to `<AgentThread :thread="thread" full-bleed ...>` (or call `props.ctx?.setFullBleed?.(true)` on mount and reset `false` on unmount for custom non-thread workbenches). Framed (non-full-bleed) `<AgentThread>` panels work best when embedded below page filters or summary cards (`height: calc(100vh - 168px); min-height: 540px; max-height: 860px;`).
- **Floating assistant & `publishViewState`:** The Console floats the Assistant trigger in the bottom-right corner. **Do not add generic `"Ask the assistant"` buttons to page headers or toolbars** — publish bounded passive context with `ctx.publishViewState?.({ mode, location })` (clearing to `null` on unmount) so the floating Workspace Assistant overlay knows what the person is looking at. Reserve `ctx.askAssistant(...)` for explicit, contextual domain actions (such as quoting a selected range or diagnosing a failed action). On chat-native pages (`<AgentThreadWorkspace>` / `<AgentThread full-bleed>` or custom views calling `ctx.setAssistantOverlay?.('hidden')`), the host hides its floating Workspace Assistant overlay automatically (resetting to `'default'` on unmount), eliminating competing chat triggers and reclaiming the `72px` bottom reserve; framed non-full-bleed views also keep the FAB available for workspace questions. On older hosts without `setAssistantOverlay`, reserve clearance (`margin-bottom: 64px` or `padding-bottom: 72px`) on standard outer wrappers rather than inside framed `<AgentThread>`.

---

## 3. Conversational Views (`Uses: agents`) with `@portal/agentkit`

Do **not** hand-roll raw `POST .../session-list` / `POST .../item-list` loops, regex Markdown, or `JSON.stringify(item)` cards when wrapping Railgrid `agents`. Import the headless engine and slotted components from the vendored `@portal/agentkit` package:

- **Recommended (Full-Page Conversational Workspaces) — `<AgentThreadWorkspace>` + `useWorkspaceAgents` (`@portal/agentkit/AgentThreadWorkspace.vue` + `@portal/agentkit/thread`):**
  - `useWorkspaceAgents(() => props.ctx)` lists workspace `Agent` CRs (`agents.ai.railgrid.ai/v1alpha1`) and tracks `agents`, `selectedName`, `selected`, `loading`, and `error`.
  - `useAgentThread(() => props.ctx, { agent: workspaceAgents.selectedName, autoSelectLatest: true, returnTo: () => props.ctx?.subPath })` manages sessions, atomic snapshots, SSE reconnects (`lastSeq`), optimistic user turns, Approval/Ask-User responses (`respond`), `send`, `steer`, `interrupt`, `renameSession`, `deleteSession`, `citationIndex`, and `uiArtifacts`.
  - `<AgentThreadWorkspace>` renders the canonical **Agents → Threads** shell automatically: a collapsible left threads rail (with search, `+ New thread`, rename dialog, and delete confirmation), a clean header with rail toggle, active thread title, and `<AgentPicker>`, plus full-bleed layout (`fullBleed = true`, scope-isolated via optional `rail-storage-scope` and `overlay-target`) and host assistant-overlay suppression (`hideHostOverlay` defaults to `undefined`, matching `<AgentThread>`'s `hideHostOverlay ?? fullBleed`). Customize via `#header-actions`, `#icon`, `#title`, `#context` (or `#header` to replace the entire bar) plus all `<AgentThread>` domain slots (`#empty`, `#composer-before`, `#composer-actions`, `#composer`, `#message-actions`, `#turn`, `#user-message`, `#tool-call`, `#tool-details`, `#assistant-message`, `#tool-ui`, `#request`):

  ```vue
  <script setup lang="ts">
  import type { AddonContext } from '@portal/addons/addonContext'
  import AgentThreadWorkspace from '@portal/agentkit/AgentThreadWorkspace.vue'
  import { useAgentThread, useWorkspaceAgents } from '@portal/agentkit/thread'

  const props = defineProps<{ ctx: AddonContext }>()
  const workspaceAgents = useWorkspaceAgents(() => props.ctx)
  const thread = useAgentThread(() => props.ctx, {
    agent: workspaceAgents.selectedName,
    autoSelectLatest: true,
    returnTo: () => props.ctx.subPath,
  })
  </script>

  <template>
    <AgentThreadWorkspace
      :thread="thread"
      :agents="workspaceAgents.agents.value"
      :agents-loading="workspaceAgents.loading.value"
      v-model:agent-name="workspaceAgents.selectedName.value"
      title="Assistant"
      placeholder="Ask about your data…"
    >
      <template #header-actions>
        <button class="k-btn k-btn--ghost" type="button" @click="openSaved">Saved</button>
      </template>
      <template #empty="{ send, busy }">
        <div class="k-ai-thread__empty">
          <h2 class="k-ai-thread__empty-title">What would you like to know?</h2>
          <div class="k-ai-chip-row k-ai-chip-row--centered">
            <button class="k-ai-chip" type="button" :disabled="busy" @click="send('Top revenue drivers')">
              Top revenue drivers
            </button>
          </div>
        </div>
      </template>
      <template #composer-before="{ send, busy }">
        <div v-if="thread.messages.value.length" class="k-ai-chip-row">
          <button class="k-ai-chip" type="button" :disabled="busy" @click="send('Summarize as table')">
            Summarize as table
          </button>
        </div>
      </template>
      <template #composer-actions="{ busy }">
        <button class="k-ai-chip" type="button" :disabled="busy" @click="toggleMode">Mode</button>
      </template>
      <template #message-actions="{ message, references }">
        <button v-if="message.content" class="k-btn k-btn--ghost" type="button" @click="saveInsight(message, references)">
          Save as Insight
        </button>
      </template>
    </AgentThreadWorkspace>
  </template>
  ```

- **Compact / Embedded Conversational Panels — `<AgentThread>` + `<AgentPicker>` + `<AgentSessionPicker>`:**
  - When embedding an assistant pane beside tables/cards or inside a custom split view where the persistent threads rail isn't wanted, mount `<AgentThread :thread="thread">` (`framed` by default, or pass `full-bleed` on custom full-page shells) and place `<AgentPicker :agents="workspaceAgents.agents.value" v-model="workspaceAgents.selectedName.value" />` and `<AgentSessionPicker :thread="thread" />` inside `#header`.
  - For copilot drawers opened from data-heavy views, render `<AgentThread>` as a **fixed right slide-over overlay** (`position: fixed; top: 0; right: 0; bottom: 0; width: 420px; max-width: 92vw; z-index: 60`) with a backdrop and `Esc` dismiss so it never crushes tables or grids.
  - Both modes provide GFM tables, hardened Markdown (`<AgentMarkdown>`), resolved `[name](#resource=o_...)` citations + `<AIResourceReferences>`, interactive Approval/Question cards (`<AgentRequestCard>`), sandboxed `render_ui` widgets (`<AgentGenerativeUIView>`), and an `<AIPrimaryAction>` composer. Use `.k-ai-chip` inside `.k-ai-chip-row` for starter/follow-up prompt chips and gate `#composer-before` follow-up chips behind `v-if="thread.messages.value.length"`.

- **Standalone building blocks & low-level client:**
  - `<AgentMarkdown>` (hardened `marked` + `DOMPurify` + citation clicks + code copy), `<AgentRequestCard>` (Approval / Ask-User UI), and `<AgentGenerativeUIView>` (sandboxed iframe host) can also be composed directly inside custom layouts.
  - `@portal/agentkit/agentClient` (`createAgentChatClient`, `projectAgentTurns`, `formatStructuredValue`) and `@portal/agentkit/markdown` (`renderAssistantReply`, `sanitizedMarkdown`) remain available when you need lower-level control.

- **Workspace member directory (`@portal/portalkit/workspaceDirectory`):** For `@mentions`, owner pickers, comment author names, or presence labels, use `useWorkspaceDirectory(() => props.ctx)` or `fetchWorkspaceDirectory(ctx)` instead of calling `memberships` directly. It fetches the read-only effective workspace directory (`GET .../workspaces/<cluster>/directory`, including implied org admins and personal workspaces), caches per `(transport, cluster)` with in-flight deduplication, exposes `lookupDisplayName` and `isFormerMember` (for clean former-member handling without raw principal leaks), short-circuits automatically on `ctx.publicShare` routes, and degrades gracefully on older Console hosts (falling back to `ctx.members()` if present).

---

## 4. UI & Visual Quality Review Checklist

Before reporting any `portal/` change as complete, audit every CSS and Vue file you touched:

1. **No invented CSS tokens or dark fallbacks:** Search `portal/src/style.css` and `portal/src/views/*.vue` — reject `--color-border)` (must be `--color-border-subtle` or `--color-border-default`) and reject `#171827`, `#2c2d43`, `#111320`, or `#e9e9f2` fallbacks unless inside an explicit dark-theme override.
2. **No bare `.k-btn` elements:** Every `.k-btn` element or chip carries a variant class (`.k-btn--primary`, `.k-btn--ghost`, `.k-btn--text`, or `.k-btn--danger`) or dedicated chip class with `1px solid var(--color-border-default, #dfdeeb)`.
3. **Readable source formatting:** Keep `style.css` and Vue templates properly formatted and multi-line (never minified one-line dumps).
4. **No raw transcript leakage:** Verify no raw `JSON.stringify(item)` message dumps or empty commentary `ASSISTANT` cards can render; format structured tool arguments/outputs inside collapsed disclosures.
5. **Pickers & selects for referenced workspace kinds:** Agent/session chrome uses `<AgentThreadWorkspace>`, `<AgentPicker>`, or `<AgentSessionPicker>`. Other forms referencing workspace resources (`SemanticModel`, etc.) use `<FormSelect>` (or `<select class="k-input">` when a native element is specifically needed, with a fallback note when none are Ready) over raw free-text inputs.
6. **Header icon & section tabs:** Verify `main.go` sets a custom 24×24 stroke-only SVG via `Spec.Logo: addon.SVGLogo(...)`, and whenever the add-on declares 2+ top-level `UI.Pages`, `App.vue` renders primary `<Tabs>` (`@portal/portalkit/Tabs.vue`, with Lucide icons and `href`) hidden on detail/create/editor routes.
7. **Full-bleed workbench topbars:** Every non-chat full-bleed editor or studio uses `<WorkbenchHeader>` (`@portal/portalkit/WorkbenchHeader.vue`) with `provideWorkbenchChrome(() => props.ctx)`, button-calm controls (`<ToolbarButton>`, `<PanelToggle>`, `<SaveStatus>`, max 1 primary CTA, `<ActionMenu>` overflow), `FullBleed: true` declared on its `UI.Pages` / `UI.ResourceRoutes` entry, and no hand-rolled `.my-topbar` or manual `openNavigation()` buttons.
8. **No generic `"Ask the assistant"` header buttons & safe `@back` handlers:** Use passive `ctx.publishViewState(...)` for the floating Assistant overlay (reserve `ctx.askAssistant(...)` for explicit contextual domain actions). Never forward `ResourceBackLink`'s already-prevented `$event` into `isPlainClick()`-guarded `go(path, $event)` handlers.
9. **Live sanity check:** Confirm `make portal-test` and `make portal` pass, verify on the live development add-on in the Console when available, and check for bottom-right FAB clearance and zero console/network errors.
