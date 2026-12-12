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
- **Selects, inputs, badges, typography:** Use `.k-input` on `<input>`, `<select>`, and `<textarea>`, `.k-badge` for tags (`border-radius: 3px`), `.k-eyebrow` + `.k-kpi` for metric summary tiles, and wrap data tables in `.k-table` or `<ResourceTable>`.
- **Floating assistant clearance:** The Console floats the Assistant trigger in the bottom-right corner. Add `padding-bottom: 72px` on main page/chat containers (and avoid pinning primary submit buttons directly flush to the bottom-right viewport edge).
- **Avoid nested scroll boxes where possible:** Let the page scroll naturally, or give thread containers comfortable height without cramped double scrollbars.

---

## 3. Conversational Views (`Uses: agents`) with `@portal/agentkit`

Do **not** hand-roll raw `POST .../sessions` / `POST .../items` loops or dump JSON when wrapping Railgrid `agents`. Import from the vendored `@portal/agentkit` package:

- **Client, SSE streaming, and turn projection (`@portal/agentkit/agentClient`):**
  - `createAgentChatClient(ctx, agentName)` provides:
    - `listSessions()` (unwraps `{ items }` cleanly)
    - `createSession()`
    - `getSnapshot(sessionID)` (returns `{ session, items, turns, requests, eventSeq }`)
    - `sendTurn(sessionID, content)`
    - `subscribeEvents(sessionID, afterSequence, onEvent)` (handles `ctx.fetch` SSE frames)
  - `projectAgentTurns(items, turns)` groups transcript items by `turnID` and:
    - filters out empty tool-dispatch commentary `agent_message` items (so the UI never renders blank `ASSISTANT` cards above tool calls),
    - parses and pretty-prints JSON-stringified `tool_call` arguments (`formatStructuredValue`) instead of showing escaped `"{\"foo\":...}"` strings, and
    - aggregates `data.sources` across all settled `tool_call` items in the turn so `[label](#resource=o_...)` citations in the final answer resolve cleanly.
- **Resource Citations (`@portal/agentkit/resourceCitations` & `@portal/agentkit/useResourceRouteCatalog`):**
  - Build a lookup map with `indexCitedObjects(turn.sources)` and resolve `[name](#resource=o_...)` anchors via `renderResourceCitations(sanitizedHTML, { index, catalog, ctx, returnTo })` or `AIResourceReferences.vue` chips so cited workspace resources open their native Console pages.
- **Native Conversation Components:** Use `AIMessage.vue`, `AIConversationTurn.vue`, `AITranscriptActivity.vue`, `AIActivityDisclosure.vue`, `AIResourceReferences.vue`, and `AIConversationComposer.vue` from `@portal/agentkit/...` rather than inventing custom message boxes.

---

## 4. UI & Visual Quality Review Checklist

Before reporting any `portal/` change as complete, audit every CSS and Vue file you touched:

1. **No invented CSS tokens or dark fallbacks:** Search `portal/src/style.css` and `portal/src/views/*.vue` — reject `--color-border)` (must be `--color-border-subtle` or `--color-border-default`) and reject `#171827`, `#2c2d43`, `#111320`, or `#e9e9f2` fallbacks unless inside an explicit dark-theme override.
2. **No bare `.k-btn` elements:** Every `.k-btn` element or chip carries a variant class (`.k-btn--primary`, `.k-btn--ghost`, `.k-btn--text`, or `.k-btn--danger`) or dedicated chip class with `1px solid var(--color-border-default, #dfdeeb)`.
3. **Readable source formatting:** Keep `style.css` and Vue templates properly formatted and multi-line (never minified one-line dumps).
4. **No raw transcript leakage:** Verify no raw `JSON.stringify(item)` message dumps or empty commentary `ASSISTANT` cards can render; format structured tool arguments/outputs inside collapsed disclosures.
5. **Select controls for referenced workspace kinds:** Forms referencing workspace resources (`Agent`, `SemanticModel`, etc.) prefer populated `<select class="k-input">` pickers (with a fallback note when none are Ready) over raw free-text inputs.
6. **Live sanity check:** Confirm `make portal-test` and `make portal` pass, verify on the live development add-on in the Console when available, and check for bottom-right FAB clearance and zero console/network errors.
