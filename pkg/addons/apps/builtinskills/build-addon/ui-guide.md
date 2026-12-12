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
| Secondary text | `--color-text-secondary` | `#565975` | `#8a8ca6` | Labels, subtitles, descriptions |
| Muted text | `--color-text-muted` | `#60637b` | `#8587a1` | Timestamps, metadata captions |
| Accent | `--color-accent` | `#6b48e8` | `#8b6bff` | Primary CTA, selected filter/chip |
| Accent subtle fill | `--color-accent-subtle` | `rgba(107,72,232,0.1)` | `rgba(139,107,255,0.14)` | Tinted active state |
| Text on accent | `--color-on-accent` | `#ffffff` | `#0a0b12` | Foreground on `.k-btn--primary` |
| Status colors | `--color-success`, `--color-warning`, `--color-danger` | `#067246`, `#8f5500`, `#b22a32` | `#2fd6a0`, `#f0a63a`, `#ff5d5d` | Match `StatusBadge` semantics |

---

## 2. Core `k-*` Recipes & Common Footguns

- **Buttons always need a modifier:** Bare `.k-btn` sets `border: 1px solid transparent` and `background: transparent`, making controls look like floating unbordered text. Always pair `.k-btn` with one of:
  - `.k-btn--primary` (main action)
  - `.k-btn--ghost` (bordered secondary action or toggle chip)
  - `.k-btn--text` (borderless inline action)
  - `.k-btn--danger` / `.k-btn--danger-solid` (destructive action)
- **Use `.k-card` or `ResourceSectionCard` for panels:** Cards use `--color-surface-raised`, `--color-border-subtle`, and `border-radius: 6px`. Never paint dark `#171827` or `#2c2d43` card borders/fills.
- **Selects, inputs, badges, typography:** Use `<FormSelect>` (`@portal/portalkit/FormSelect.vue`) for dropdown pickers (`Agent`, `Session`, workspace kinds) so menus match native Console styling rather than raw `<select>` controls. Use `.k-input` on text `<input>` / `<textarea>`, `.k-badge` for tags (`border-radius: 3px`), `.k-eyebrow` + `.k-kpi` for metric summary tiles, and wrap data tables in `.k-table` or `<ResourceTable>`.
- **Full-bleed workspace pages:** For dedicated conversational pages or split-pane workbenches that should fill the viewport edge-to-edge (hiding the redundant outer padding and top add-on header bar, just like **Agents → Threads**), pass `full-bleed` to `<AgentThread :thread="thread" full-bleed ...>` (or call `props.ctx?.setFullBleed?.(true)` on mount and reset `false` on unmount for custom non-thread workbenches). Framed (non-full-bleed) `<AgentThread>` panels work best when embedded below page filters or summary cards (`height: calc(100vh - 168px); min-height: 540px; max-height: 860px;`).
- **Floating assistant clearance:** The Console floats the Assistant trigger in the bottom-right corner. On chat-native pages (`<AgentThread full-bleed>` or custom views calling `ctx.setAssistantOverlay?.('hidden')`), the host hides its floating Workspace Assistant overlay automatically (resetting to `'default'` on unmount), eliminating competing chat triggers and reclaiming the `72px` bottom reserve; framed non-full-bleed views also keep the FAB available for workspace questions. On older hosts without `setAssistantOverlay`, reserve clearance (`margin-bottom: 64px` or `padding-bottom: 72px`) on standard outer wrappers rather than inside framed `<AgentThread>`.

---

## 3. Conversational Views (`Uses: agents`) with `@portal/agentkit`

Do **not** hand-roll raw `POST .../sessions` / `POST .../items` loops, regex Markdown, or `JSON.stringify(item)` cards when wrapping Railgrid `agents`. Import the headless engine and slotted components from the vendored `@portal/agentkit` package:

- **Recommended — Headless Engine + Slotted `<AgentThread>` (`@portal/agentkit/thread` + `@portal/agentkit/AgentThread.vue`):**
  - `useAgentThread(() => props.ctx, { agent: () => selectedAgent, autoSelectLatest: true, returnTo: () => props.ctx?.subPath })` manages sessions, atomic snapshots, SSE reconnects (`lastSeq`), optimistic user turns, Approval/Ask-User responses (`respond`), `send`, `steer`, `continueTurn`, `interrupt`, `citationIndex`, and `uiArtifacts`.
  - For dedicated chat pages, pass `full-bleed` (`<AgentThread :thread="thread" full-bleed ...>`): this negotiates `ctx.setFullBleed?.(true)` and (via `hide-host-overlay`, which defaults to `true` when `full-bleed` is set; pass `:hide-host-overlay="false"` to keep it or `:hide-host-overlay="true"` on framed pages) negotiates `ctx.setAssistantOverlay?.('hidden')` while mounted, removes the card border and redundant add-on header bar so the conversation fills the viewport like native **Agents → Threads**, and resets both on unmount when navigating back to standard collection/detail routes. Omit `full-bleed` to render as a bordered card (`framed` by default). Both modes provide GFM tables, hardened Markdown (`<AgentMarkdown>`), resolved `[name](#resource=o_...)` citations + `<AIResourceReferences>`, interactive Approval/Question cards (`<AgentRequestCard>`), sandboxed `render_ui` widgets (`<AgentGenerativeUIView>`), and an `<AIPrimaryAction>` composer — with scoped slots at every boundary (`#header`, `#empty`, `#turn`, `#user-message`, `#tool-call`, `#tool-details`, `#assistant-message`, `#tool-ui`, `#request`, `#message-actions`, `#composer-before`, `#composer`, `#composer-actions`). Place thread titles, `<FormSelect>` pickers, and thread controls inside `#header`, use `.k-ai-chip` inside `.k-ai-chip-row` for starter/follow-up prompt chips (instead of `.k-btn--ghost`), and gate `#composer-before` follow-up chips behind `v-if="thread.messages.value.length"`:

  ```vue
  <script setup lang="ts">
  import AgentThread from '@portal/agentkit/AgentThread.vue'
  import { useAgentThread } from '@portal/agentkit/thread'
  import FormSelect from '@portal/portalkit/FormSelect.vue'

  const props = defineProps<{ ctx: AddonContext; agentName: string }>()
  const thread = useAgentThread(() => props.ctx, {
    agent: () => props.agentName,
    returnTo: () => props.ctx.subPath,
  })
  </script>

  <template>
    <AgentThread :thread="thread" full-bleed placeholder="Ask about your data…">
      <template #header>
        <div>
          <p class="k-eyebrow">Assistant</p>
          <h1>Ask</h1>
        </div>
        <div class="controls">
          <FormSelect v-model="selectedSession" :options="sessionOptions" />
        </div>
      </template>
      <template #empty="{ send, busy }">
        <div class="k-ai-thread__empty">
          <h2 class="k-ai-thread__empty-title">What would you like to know?</h2>
          <div class="k-ai-chip-row k-ai-chip-row--centered">
            <button class="k-ai-chip" :disabled="busy" @click="send('Top revenue drivers')">
              Top revenue drivers
            </button>
          </div>
        </div>
      </template>
      <template #composer-before="{ send, busy }">
        <div v-if="thread.messages.value.length" class="k-ai-chip-row">
          <button class="k-ai-chip" :disabled="busy" @click="send('Summarize as table')">
            Summarize as table
          </button>
        </div>
      </template>
      <template #message-actions="{ message, references }">
        <button v-if="message.content" class="k-btn k-btn--ghost" @click="saveInsight(message, references)">
          Save as Insight
        </button>
      </template>
    </AgentThread>
  </template>
  ```

- **Standalone building blocks & low-level client:**
  - `<AgentMarkdown>` (hardened `marked` + `DOMPurify` + citation clicks + code copy), `<AgentRequestCard>` (Approval / Ask-User UI), and `<AgentGenerativeUIView>` (sandboxed iframe host) can also be composed directly inside custom layouts.
  - `@portal/agentkit/agentClient` (`createAgentChatClient`, `projectAgentTurns`, `formatStructuredValue`) and `@portal/agentkit/markdown` (`renderAssistantReply`, `sanitizedMarkdown`) remain available when you need lower-level control.

---

## 4. UI & Visual Quality Review Checklist

Before reporting any `portal/` change as complete, audit every CSS and Vue file you touched:

1. **No invented CSS tokens or dark fallbacks:** Search `portal/src/style.css` and `portal/src/views/*.vue` — reject `--color-border)` (must be `--color-border-subtle` or `--color-border-default`) and reject `#171827`, `#2c2d43`, `#111320`, or `#e9e9f2` fallbacks unless inside an explicit dark-theme override.
2. **No bare `.k-btn` elements:** Every `.k-btn` element or chip carries a variant class (`.k-btn--primary`, `.k-btn--ghost`, `.k-btn--text`, or `.k-btn--danger`) or dedicated chip class with `1px solid var(--color-border-default, #dfdeeb)`.
3. **Readable source formatting:** Keep `style.css` and Vue templates properly formatted and multi-line (never minified one-line dumps).
4. **No raw transcript leakage:** Verify no raw `JSON.stringify(item)` message dumps or empty commentary `ASSISTANT` cards can render; format structured tool arguments/outputs inside collapsed disclosures.
5. **Select controls for referenced workspace kinds:** Forms and thread headers referencing workspace resources (`Agent`, `Session`, `SemanticModel`, etc.) use `<FormSelect>` (or `<select class="k-input">` when a native element is specifically needed, with a fallback note when none are Ready) over raw free-text inputs.
6. **Live sanity check:** Confirm `make portal-test` and `make portal` pass, verify on the live development add-on in the Console when available, and check for bottom-right FAB clearance and zero console/network errors.
