## Pages (the UI)

The add-on's pages run inside the railgrid console, in the console's own
document, and look like the platform's own add-ons because they are built
from the same parts. `portal/` is a Vite + Vue + TypeScript project that
builds ONE classic script, `portal/dist/main.js`. The binary embeds it
(`//go:embed all:portal/dist` in `main.go`) and serves it as the `ui`
resource of the add-on's API; the console loads it and shows the element it
defines. `UI` in `main.go` lists the pages in the console's navigation
(`Pages`) and the page of one object (`ResourceRoutes`, where an object the
assistant cites links to).

Rules:

1. **All requests go through `ctx.fetch`** (`api.ts`). It signs them as the
   person using the page and reaches only `/clusters/<ctx.cluster>/...`
   (the workspace: your kinds, `kubeVerbPath` for your verbs) and the
   bundle's own files. Never call the global `fetch`, `XMLHttpRequest` or any
   other address, never store or ask for a token. Lists, creates, updates
   and deletes are the kube client (`createKubeClient` in `api.ts`); verbs
   are a POST to `kube.verbPath(...)` with `{"input": ...}`.
2. **Reuse the console's components, add no visual vocabulary.** Import
   from `@portal/portalkit/...`: `ResourcePage` (every page's frame),
   `ResourceTable`, `StatusBadge`, `ConditionsPanel`, `ResourceSectionCard`,
   `ResourceBackLink`, `InlineNotification`, `ConfirmDialog` with
   `confirmDialog` (never `window.confirm`), `<ToastHost owner="fallback" />`
   with `toast`, `provideAgentThreadReturn` from `@portal/portalkit/agentThreadReturn`
   (wire `() => props.ctx?.agentThreadReturn` in `App.vue`), `FormSelect`
   (never native `<select>`), `useWatchedCollection` / `useWatchRefresh`
   (live data, no timers). Style with the console's `k-*` classes (`k-card`,
   `k-table`, `k-input`, `k-create-*` with `.k-create-body` wrapping
   `.k-create-fields`, `k-badge`, `k-eyebrow`, `k-kpi`); always pair `.k-btn`
   with a variant (`.k-btn--primary`, `.k-btn--ghost`, `.k-btn--text`,
   `.k-btn--danger`)—bare `.k-btn` has a transparent border and background.
   Keep `style.css` formatted and scoped under `.qs-app` (or your root class),
   using exact console tokens (light theme is default; never invent
   `--color-border` or dark `#171827`/`#2c2d43` fallbacks):
   - Surfaces: `--color-surface` (canvas), `--color-surface-raised` (cards),
     `--color-surface-overlay` (recessed fills), `--color-surface-hover`
   - Borders: `--color-border-subtle` (cards/dividers),
     `--color-border-default` (inputs/ghost buttons)
   - Text & accents: `--color-text-primary`, `--color-text-secondary`,
     `--color-text-muted`, `--color-accent`, `--color-accent-subtle`,
     `--color-on-accent`, `--color-success`, `--color-warning`, `--color-danger`
   - Radii: cards `6px`, controls `4px`, badges `3px`. Add
     `padding-bottom: 72px` on chat/page shells so bottom-right controls stay
     clear of the console's floating assistant button. Icons: `lucide-vue-next`.
   For conversational pages (`Uses: agents`), prefer `useAgentThread` from
   `@portal/agentkit/thread` + `<AgentThread>` from
   `@portal/agentkit/AgentThread.vue` (with `#composer`, `#tool-call`,
   `#message-actions`, `#request`, and `#empty` slots — handling snapshots, SSE
   reconnects, GFM Markdown, `[name](#resource=o_...)` citations, approvals,
   and `render_ui` widgets automatically). `<AgentMarkdown>`,
   `<AgentRequestCard>`, `<AgentGenerativeUIView>`, `@portal/agentkit/markdown`,
   and `@portal/agentkit/agentClient` are also vendored for custom views.
3. **The element's name is the console's.** `main.ts` defines
   `elementTag(document.currentScript)`: the name in the `<script>`'s
   `data-railgrid-element` attribute (an organization's add-on is named by
   the hub, per build). Never hardcode a tag or call
   `customElements.define` anywhere else. `BUILD_NAME` is only the fallback.
4. **Vendored code.** `portal/src/portalkit`, `portal/src/agentkit`,
   `portal/src/addons` and `portal/src/lib` are copies of railgrid's console
   source, imported as `@portal/...`. Never edit them: a newer scaffold
   replaces them. If a component is missing something, build it in your own
   `views/`.
5. **Source vs build.** Source: `portal/src/**`, `package.json`,
   `package-lock.json`, `vite.config.ts`, `tsconfig.json`, `env.d.ts`,
   `portal/dist/.gitkeep`. Build output, never written by hand nor synced:
   `portal/dist/main.js`, `portal/node_modules`.
6. **Dependencies.** Avoid new ones: vue, lucide-vue-next and portalkit
   cover pages. If one is unavoidable, `npm install` writes source, so in
   the sandbox run it in a copy and write the result with the file tools:
   `apps__exec_development` with `argv: ["sh","-c","rm -rf /tmp/p && cp -r portal /tmp/p && cd /tmp/p && npm install --package-lock-only <pkg> >/dev/null && cat package.json && echo === && cat package-lock.json"]`.

Add a page: a view in `portal/src/views/`, a case in `routes.ts`
(`parseRoute`, `routePath`), its branch in `App.vue`, and, for a section of
the navigation, an entry in `UI.Pages` in `main.go`. Add a kind's pages:
its resource ref and type in `addon.ts`, its calls in `api.ts`, and a
`UI.ResourceRoutes` entry whose `PathTemplate` is the path `routes.ts`
parses (`<plural>/{name}`).

A dock (`UI.Dock: true` in `main.go`): the console also mounts the same
element once over every page of a workspace that binds the add-on, and keeps
it mounted while the person moves between pages. There `ctx.dock` is set
(`@portal/addons/dockContext.ts`): `App.vue` renders a launcher and floating
windows instead of a page, with `position: fixed` and `pointer-events: auto`
on what it draws (the console's layer under it lets clicks through), kept
clear of `ctx.dock.insets` (`{ top, right, bottom, left, bottomRight }`:
`top` to `left` are the console's own full-height or full-width chrome at
each edge, never what a dock reserved; `bottomRight` is the width the
console's corner button, the Agents launcher, takes at the right end of the
bottom edge, 0 when it is not shown). A dock may also attach panels to the
left or right edge itself, a left one starting at `insets.left` and a right
one ending at `insets.right`, and say how wide they are with
`ctx.dock.reserve?.({ left, right })` (0 for none): the console then lays
the page out beside them, keeping it a minimum width, moves its launcher
left of them, and forgets the reservation when the dock goes away. Panels
ignore `bottomRight`; what the dock lines up along the bottom (a launcher,
chips, windows) keeps that much clear, measured from `insets.right` plus
its own right panel. `ctx.subPath` is empty and `ctx.navigate` does
nothing there: keep the dock's views in its own state, and go to a page with
`ctx.navigateTo`. `ctx.dock.pageContext()` is the page under it (read it
again whenever a new context arrives), and `ctx.dock.pendingOpen` a request
a page made with `ctx.openDock('<add-on>', payload)`: act on it once, then
call `ctx.dock.consumeOpen(id)`. An empty payload, `ctx.openDock('<add-on>', {})`,
asks the dock to open for the page the person is on: every dock handles it.
On every context, page or dock, `ctx.members?.()` lists the workspace's
members (for @mentions and pickers; it may reject), and `ctx.docks?.()` the
docks mounted in the workspace (`{ addon, displayName }`), so a page can offer
a button for each, sending the empty payload, without naming any add-on.
`ctx.dockAvailable?.('<add-on>')` asks about one. All of these are absent on
an older console.
