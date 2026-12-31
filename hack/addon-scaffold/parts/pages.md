## Pages (the UI)

Pages run in the railgrid console document using shared console components.
`portal/` (Vite + Vue + TS) builds one classic script, `portal/dist/main.js`,
embedded via `//go:embed all:portal/dist` (`main.go`) and served as the `ui`
resource. `UI` in `main.go` lists sidebar sections (`Pages`) and object citation
routes (`ResourceRoutes`).

Rules:

1. **Use `ctx.fetch` (`api.ts`) for all requests.** It reaches only
   `/clusters/<ctx.cluster>/...` (`kubeVerbPath` for verbs) and bundle files.
   Never call global `fetch`, `XMLHttpRequest`, or other URLs, or handle
   tokens. Use `createKubeClient` for kinds and POST `{"input": ...}` to
   `kube.verbPath(...)` for verbs.
2. **Reuse console components and tokens.** Import from `@portal/portalkit/...`:
   `ResourcePage`, `Tabs`, `ResourceTable`, `StatusBadge`, `ConditionsPanel`,
   `ResourceSectionCard`, `ResourceBackLink`, `InlineNotification`,
   `WorkbenchHeader`, `ToolbarButton`, `PanelToggle`, `SaveStatus`,
   `provideWorkbenchChrome` (`@portal/portalkit/workbenchChrome`),
   `ConfirmDialog`/`confirmDialog` (no `window.confirm`),
   `<ToastHost owner="fallback" />`/`toast`, `provideAgentThreadReturn`
   (`@portal/portalkit/agentThreadReturn`, `() => props.ctx?.agentThreadReturn`
   in `App.vue`), `FormSelect` (no native `<select>`), and
   `useWatchedCollection`/`useWatchRefresh` (no timers). Use `k-card`,
   `k-table`, `k-input`, `k-create-*` (`.k-create-body` > `.k-create-fields`),
   `k-badge`, `k-eyebrow`, `k-kpi`; always pair `.k-btn` with `--primary`,
   `--ghost`, `--text`, or `--danger` (bare `.k-btn` is borderless). Keep
   `style.css` formatted and scoped under `.qs-app` (or your root class). Light
   theme is default; never use `--color-border` or `#171827`/`#2c2d43`
   fallbacks:
   - Surfaces: `--color-surface`, `--color-surface-raised`,
     `--color-surface-overlay`, `--color-surface-hover`
   - Borders: `--color-border-subtle` (cards/dividers),
     `--color-border-default` (inputs/ghost buttons)
   - Text/accents: `--color-text-primary`, `--color-text-secondary`,
     `--color-text-muted`, `--color-accent`, `--color-accent-subtle`,
     `--color-on-accent`, `--color-success`, `--color-warning`, `--color-danger`
   - Radii: cards `6px`, controls `4px`, badges `3px`. Keep `padding-bottom: 72px`
     to clear the floating assistant button. Icons: `lucide-vue-next`.
   For `Uses: agents` chat UI, use `useAgentThread` (`@portal/agentkit/thread`)
   + `<AgentThread>` (`@portal/agentkit/AgentThread.vue`, slots `#composer`,
   `#tool-call`, `#message-actions`, `#request`, `#empty`: snapshots, SSE
   reconnects, GFM, `[name](#resource=o_...)` citations, approvals,
   `render_ui`). `<AgentMarkdown>`, `<AgentRequestCard>`,
   `<AgentGenerativeUIView>`, `@portal/agentkit/markdown`, and
   `@portal/agentkit/agentClient` are also vendored.
3. **Console element name.** `main.ts` defines
   `elementTag(document.currentScript)` (`data-railgrid-element`). Never
   hardcode a tag or call `customElements.define` elsewhere; `BUILD_NAME` is
   only the fallback.
4. **Never edit vendored code:** `portal/src/portalkit`, `portal/src/agentkit`,
   `portal/src/addons`, `portal/src/lib` (`@portal/...`). Build gaps in `views/`.
5. **Source vs build.** Edit `portal/src/**`, `package.json`,
   `package-lock.json`, `vite.config.ts`, `tsconfig.json`, `env.d.ts`,
   `portal/dist/.gitkeep`. Never write `portal/dist/main.js` or `node_modules`.
6. **Avoid new deps.** If unavoidable, run in a temp copy via
   `apps__exec_development`:
   `argv: ["sh","-c","rm -rf /tmp/p && cp -r portal /tmp/p && cd /tmp/p && npm install --package-lock-only <pkg> >/dev/null && cat package.json && echo === && cat package-lock.json"]`.

Add a page: add a view in `portal/src/views/`, update `routes.ts`, `App.vue`,
and `UI.Pages` in `main.go`. Add a kind: update `addon.ts`, `api.ts`, and
`UI.ResourceRoutes` (`<plural>/{name}`).

- **Section tabs (`<Tabs>`):** `UI.Pages` only populates the left sidebar; the
  console renders no in-page tab bar. Add-ons with 2+ top-level sections must
  render `<Tabs>` (`@portal/portalkit/Tabs.vue`, primary variant,
  `lucide-vue-next` icons, `href`) in `App.vue` on top-level routes matching
  `UI.Pages`, hidden on detail/create views (`build-addon/ui-guide.md`). Never
  put section switchers in `ResourcePage` `#actions`.
- **Full-bleed workbenches (`<WorkbenchHeader>`):** For editors, canvases, or
  studios calling `ctx.setFullBleed?.(true)`, use `<WorkbenchHeader>` (48px,
  `provideWorkbenchChrome(() => props.ctx)`) with `<ToolbarButton>`,
  `<PanelToggle>`, `<SaveStatus>`, and set `FullBleed: true` on the matching
  `UI.Pages` or `UI.ResourceRoutes` entry in `main.go`. `<WorkbenchHeader>`
  emits `back: []` with no event payload; on `<ResourceBackLink>`, write
  `@back="go('items')"` instead of forwarding `$event` into `isPlainClick()`.
- **Header icon (`Spec.Logo`):** Set `Spec.Logo: addon.SVGLogo(...)` in
  `main.go` with a 24×24 stroke-only SVG so the header and sidebar show an
  accent icon instead of muted fallback blocks.

Dock (`UI.Dock: true` in `main.go`): console mounts the element over every page
with `ctx.dock` set (`@portal/addons/dockContext.ts`). Render `position: fixed`
with `pointer-events: auto`, inside `ctx.dock.insets`; call
`ctx.dock.reserve?.({ left, right })` for edge panels. Use `ctx.navigateTo`
(`ctx.subPath` is empty, `ctx.navigate` is a no-op). `ctx.dock.pageContext()`
describes the page; `ctx.dock.pendingOpen` carries `ctx.openDock('<add-on>',
payload)` (empty means current page) — handle once, then
`ctx.dock.consumeOpen(id)`. `ctx.members?.()` and `ctx.docks?.()` exist on
every context (all optional on older consoles).
