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
   `confirmDialog` (never `window.confirm`), `toast`, `useWatchedCollection`
   / `useWatchRefresh` (live data, no timers). Style with the console's
   `k-*` classes (`k-btn`, `k-btn--primary`, `k-input`, `k-create-*`); keep
   `style.css` to layout under `.qs-app`. Icons: `lucide-vue-next`.
3. **The element's name is the console's.** `main.ts` defines
   `elementTag(document.currentScript)`: the name in the `<script>`'s
   `data-railgrid-element` attribute (an organization's add-on is named by
   the hub, per build). Never hardcode a tag or call
   `customElements.define` anywhere else. `BUILD_NAME` is only the fallback.
4. **Vendored code.** `portal/src/portalkit`, `portal/src/addons` and
   `portal/src/lib` are copies of railgrid's console source, imported as
   `@portal/...`. Never edit them: a newer scaffold replaces them. If a
   component is missing something, build it in your own `views/`.
5. **Source vs build.** Source: `portal/src/**`, `package.json`,
   `package-lock.json`, `vite.config.ts`, `tsconfig.json`, `env.d.ts`,
   `portal/dist/.gitkeep`. Build output, never written by hand nor synced:
   `portal/dist/main.js`, `portal/node_modules`.
6. **Dependencies.** Avoid new ones: vue, lucide-vue-next and portalkit
   cover pages. If one is unavoidable, `npm install` writes source, so in
   the sandbox run it in a copy and write the result with the file tools:
   `exec_command ["sh","-c","rm -rf /tmp/p && cp -r portal /tmp/p && cd /tmp/p && npm install --package-lock-only <pkg> >/dev/null && cat package.json && echo === && cat package-lock.json"]`.

Add a page: a view in `portal/src/views/`, a case in `routes.ts`
(`parseRoute`, `routePath`), its branch in `App.vue`, and, for a section of
the navigation, an entry in `UI.Pages` in `main.go`. Add a kind's pages:
its resource ref and type in `addon.ts`, its calls in `api.ts`, and a
`UI.ResourceRoutes` entry whose `PathTemplate` is the path `routes.ts`
parses (`<plural>/{name}`).
