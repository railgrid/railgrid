---
name: generative-ui
description: Render rich interactive HTML/CSS/JS widgets, diagrams, data visualizations, and high-fidelity UI prototype mocks inline in chat or full-height in the Workbench side pane. Use when a visual, interactive control, or clickable prototype mock communicates better than prose alone.
tags: [ui, design]
---

# Generative UI & Interactive Prototype Mocks

You can build and render custom, interactive HTML/CSS/JavaScript experiences directly in Railgrid using the `render_ui` tool—either **inline** in the chat stream or **full-height** in the **Workbench** side pane.

## Workflow

1. **Render with `render_ui`**:
   Call `render_ui` with:
   - `title`: concise human title shown on the clickable chat artifact card (or Workbench tab).
   - `placement`: `"workbench"` *(default)* or `"inline"`.
   - `html`: a complete, self-contained HTML document or fragment containing inline `<style>` and `<script>`.
   - `id` *(recommended)*: a stable lowercase slug (for example, `checkout-flow` or `latency-chart`). Reuse the same `id` when iterating on feedback so the Workbench tab and preview update cleanly in place instead of spawning duplicates.
   - `summary` *(optional, strongly recommended for `workbench`)*: a concise 1–3 sentence description of what the prototype demonstrates and its main interactive capabilities, shown on the clickable artifact card in chat.

2. **Never paste raw HTML in your reply**:
   `render_ui` persists and mounts your interactive UI automatically. After calling it, respond concisely in chat explaining how to use or test what you built.

3. **Inspect prior mocks with `read_ui`**:
   Call `read_ui(id)` whenever you need to inspect or iterate on an earlier mock from the conversation—or when turning an approved prototype mock into a full Railgrid web application (pair with `system:build-app`).

## Placement Rules (`workbench` default vs. `inline`)

- **Use `"workbench"` *(default)* for standalone artifacts and interactive mocks**: renders a clean clickable card (`</> Title` + summary) in the thread response that opens the HTML mock full-height in the Workbench side pane. Always use `"workbench"` for forms, hi-fi UI prototype mocks, multi-screen app wireframes, multi-tab dashboards, master-detail layouts, wide tables, search/filter views, scrolling lists, or anything taller than `450px`.
  - In Workbench mode, give the root container `background: var(--background)` and group panels using `var(--card)` with `1px solid var(--card-border)`.
- **Use `"inline"` ONLY when a compact widget belongs directly inside chat**: opt into `"inline"` strictly for single-purpose visuals or calculators with at most one compact control row (e.g., one slider, segmented switch, or compact SVG diagram) targeting `<= 450px` height.
  - Keep `<body class="flush">` (or `background: transparent; margin: 0; padding: 0;`) so it blends cleanly into the chat column with no outer card frame.
  - Inline frames cap at `450px` tall on mobile and `800px` on desktop. Never use `100vh`, `min-h-screen`, or top-level `height: 100%` in inline widgets—the frame auto-sizes from your content height, so viewport-relative heights collapse to a sliver.
  - Avoid nested `overflow-y: auto` scroll containers inside inline embeds.

## Sandbox, Self-Contained Assets & Live Theme Integration

- **Zero external CDNs or network calls**: The sandbox runs with `connect-src 'none'` and blocks external scripts, stylesheets, fonts, and remote URLs. All CSS, JavaScript, and SVG/icon graphics must be self-contained inside `html`. Do NOT add `<script src="https://...">`, external `<link>` tags, or `fetch()` calls.
- **Provided Semantic Theme Variables**: The host automatically sets `14px` sans typography, `box-sizing: border-box`, light/dark mode class (`html.light` vs dark base), and semantic CSS variables so mocks adapt seamlessly across Railgrid themes:
  - Surfaces & borders: `--background`, `--content`, `--card`, `--sidebar`, `--border`, `--card-border`
  - Text: `--foreground`, `--muted-foreground`, `--placeholder`, `--code-foreground`
  - Accents & status: `--primary`, `--primary-foreground`, `--secondary`, `--secondary-foreground`, `--accent`, `--link`, `--success`, `--warning`, `--error`
  - Chart series: `--chart-1` through `--chart-6`
- **Never override `:root` colors or hardcode theme backgrounds/text**: Always use `var(--card)`, `var(--foreground)`, `var(--muted-foreground)`, `var(--border)`, etc. Never use hardcoded `white`/`#000`/`bg-slate-900` colors for primary text or containers, and never reference internal `--vscode-*` or `--app-*` tokens.
- **Keep `>= 12px` text size** (including SVG `<text>` labels) for readability on desktop and mobile.
- **Canvas live theme sync**: Read `document.documentElement.classList.contains('light')` or `getComputedStyle(document.documentElement)` inside `<canvas>` draw functions, and subscribe to `window.addEventListener('themechange', draw)` so toggling light/dark theme repaints `<canvas>` without losing state.

## High-Fidelity Prototype & Mobile Quality

- Design responsive layouts that work cleanly on both desktop and narrow (`360px`) mobile screens: use CSS Grid/Flex with `min-width: 0`, wrap control bars cleanly (`flex-wrap: wrap`), use `overflow-x: auto` around wide tables/diagrams, and avoid hiding multi-column detail panels off-screen on narrow screens.
- For **hi-fi UI mocks** (`placement: "workbench"`): build real interactive state in JavaScript—working navigation tabs, filter pills, search filtering, selectable rows/inspectors, interactive modals/drawers, form validation, and realistic domain sample data (no "Lorem ipsum" placeholders).
- Keep SVG icons clean and inline (`viewBox="0 0 24 24"`, crisp strokes).

## Starter Boilerplate (Flush Inline Control + Visual)

```html
<!doctype html>
<html>
<head>
<style>
  .wrap { padding: 8px 0; display: grid; gap: 12px; }
  .bar {
    display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between;
    gap: 8px 16px; padding-bottom: 10px; border-bottom: 1px solid var(--card-border); font-size: 12px;
  }
  .control { display: inline-flex; align-items: center; gap: 8px; color: var(--muted-foreground); }
  .control input[type="range"] { accent-color: var(--primary); }
  .readout { font-family: ui-monospace, monospace; font-variant-numeric: tabular-nums; color: var(--foreground); }
</style>
</head>
<body>
  <div class="wrap">
    <div class="bar">
      <label class="control">Concurrency <input id="workers" type="range" min="1" max="32" value="8" /></label>
      <span id="readout" class="readout">8 workers</span>
    </div>
    <canvas id="chart" height="200" style="width:100%;display:block;"></canvas>
  </div>
  <script>
    const input = document.getElementById('workers');
    const readout = document.getElementById('readout');
    const canvas = document.getElementById('chart');
    function draw() {
      const cs = getComputedStyle(document.documentElement);
      const accent = cs.getPropertyValue('--chart-1').trim() || '#8b6bff';
      const muted = cs.getPropertyValue('--muted-foreground').trim() || '#8587a1';
      // Paint chart using theme variables...
    }
    input.addEventListener('input', () => { readout.textContent = input.value + ' workers'; draw(); });
    window.addEventListener('themechange', draw);
    draw();
  </script>
</body>
</html>
```
