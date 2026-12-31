import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'

const source = readFileSync(new URL('./AgentsOverlay.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const templateStart = source.indexOf('<template>')
const templateEnd = source.lastIndexOf('</template>')
const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
const styleStart = source.indexOf('<style scoped>')
const styleEnd = source.lastIndexOf('</style>')
const style = styleStart >= 0 && styleEnd > styleStart ? source.slice(styleStart, styleEnd) : ''

const resizeSource = readFileSync(new URL('../lib/overlayResize.ts', import.meta.url), 'utf8')
const resizeMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(resizeSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(resizeMod, resizeMod.exports)
const { maxSidePanelWidth, resizeSidePanel } = resizeMod.exports
const contextUserSource = readFileSync(new URL('../addons/useAddonContextUser.ts', import.meta.url), 'utf8')
const contextUserMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(contextUserSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(contextUserMod, contextUserMod.exports, id => (id === 'vue' ? { computed, watch } : undefined))
const { useAddonContextUser } = contextUserMod.exports
const consolePageSource = readFileSync(new URL('../composables/useConsolePage.ts', import.meta.url), 'utf8')
const consolePageJS = ts.transpileModule(consolePageSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText

// consolePage is the overlay's page context and targets (useConsolePage.ts)
// over the test's route, workspace and catalog.
function consolePage({ route, tenant, addons }) {
  const mod = { exports: {} }
  const modules = {
    'vue-router': { useRoute: () => route },
    '@/addons/addonNavigation': { resolveAddonTarget: () => null },
    '@/addons/addonResourceRoutes': { resourceRouteCatalog: () => [] },
    '@/addons/assistantEvents': { offerAssistantEvent: () => false },
    '@/addons/pageContext': { pageResource: () => undefined },
    '@/addons/viewStateRegistry': { getActiveAddonViewState: () => undefined },
    '@/composables/useScopedNavigation': { useScopedNavigation: () => ({ scopePath: p => `/org-1/ws-1${p}` }) },
    '@/portalkit/navigation': { portalRoutePath: p => p },
    '@/stores/addons': { useAddonsStore: () => addons },
    '@/stores/tenant': { useTenantStore: () => tenant },
  }
  new Function('module', 'exports', 'require', consolePageJS)(mod, mod.exports, id => modules[id] ?? {})
  return mod.exports.useConsolePage
}

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setup({ open = true, routeName = 'dashboard', workspaceRoute = true, suspended = false, ...overrides } = {}) {
  const props = reactive({ workspaceRoute, suspended })
  const overlay = reactive({
    available: true,
    open,
    scope: 'org-1:ws-1',
    cluster: 'c-1',
    agent: 'helper',
    agents: [{ name: 'helper', displayName: 'Helper' }],
    agentsScope: 'org-1:ws-1',
    agentsLoading: false,
    panelWidthPref: 440,
    sidePanelWidth: 0,
    sidePanelFullscreen: false,
    chatLauncherVisible: false,
    overlayFailed: false,
    addonOverlayMode: 'default',
    pendingDraft: null,
    pendingSend: null,
    activeSession: null,
    dashboardOrigin: null,
    select() {},
    setPanelWidthPref(w) { overlay.panelWidthPref = w },
    setSidePanel(w, fullscreen = false) {
      overlay.sidePanelWidth = w > 0 ? Math.round(w) : 0
      overlay.sidePanelFullscreen = fullscreen
    },
    setSidePanelClosing() {},
    setChatLauncherVisible(visible) { overlay.chatLauncherVisible = visible },
    setActiveSession(session) { overlay.activeSession = session },
    loadAgents: overrides.loadAgents ?? (async () => {}),
    openOverlay() { overlay.open = true },
    consumeDraft(id) { if (overlay.pendingDraft?.id === id) overlay.pendingDraft = null },
    consumeSend(id) { if (overlay.pendingSend?.id === id) overlay.pendingSend = null },
    close() { overlay.open = false },
  })
  const theme = reactive({ resolved: 'dark' })
  const mountEl = {
    children: [],
    appendChild(child) {
      child.isConnected = true
      child.parentNode = this
      this.children.push(child)
    },
  }
  const elements = []
  let fetchCount = 0
  const createdDocument = {
    body: { style: { userSelect: '', cursor: '' } },
    createElement(tag) {
      const el = {
        tagName: tag,
        railgridContext: null,
        isConnected: false,
        parentNode: null,
        remove() {
          this.isConnected = false
          this.parentNode = null
        },
      }
      elements.push(el)
      return el
    },
    getElementById: () => null,
  }

  const route = reactive({ name: routeName, params: {}, path: '/org-1/ws-1' })
  const router = { resolve: target => ({ href: typeof target === 'string' ? target : target.path }), push: async () => {}, replace: async () => {} }
  const auth = overrides.auth ?? { user: { userId: 'u-1', email: 'a@example.com' }, getValidToken: async () => 'tok' }
  const tenant = { orgUUID: 'org-1', activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1', displayName: 'Workspace 1' } }
  const addons = { withPages: [{ name: 'agents' }] }
  const terminal = { isVisible: false, sessions: [], panelState: { height: 0, isMinimized: false, isFullscreen: false } }
  const insets = reactive({ left: '56px', right: '0px', bottom: '0px', navigationWidth: 56, navigationTop: '0px', navigationRight: '0px' })
  const reservation = ref({ left: 0, right: 0 })
  const docks = reactive({
    mounted: [],
    available: name => docks.mounted.includes(name),
    mountedDocks: () => docks.mounted.map(addon => ({ addon, displayName: `${addon} dock` })),
    open() {},
    listMembers: async () => [{ user: 'ada' }],
  })

  const wrapped = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch', 'withDefaults', 'defineProps',
    'useRoute', 'useRouter', 'Hexagon', 'Loader2', 'AIPaneDivider',
    'createAddonFetch', 'resourceRouteCatalog', 'useAddonContextUser',
    'coreAddonScript', 'loadAddonScript',
    'notifySessionExpired', 'gettingStartedFocused', 'useConsolePage', 'useDockInsets', 'useLayoutInsets', 'useScopedNavigation',
    'toastBottomOffsetPx', 'maxSidePanelWidth', 'resizeSidePanel',
    'portalRoutePath', 'InlineNotification', 'useAddonDocksStore', 'useAddonsStore',
    'AGENTS_ADDON', 'useAgentsOverlayStore', 'useAuthStore', 'useTenantStore', 'addonTrack',
    'useTerminalSessionsStore', 'useThemeStore', 'document', 'window', 'requestAnimationFrame', 'cancelAnimationFrame', 'mountElArg',
    `${compiled}
    mount.value = mountElArg
    panel.value = { offsetWidth: 440, focus() {} }
    return { offered, panelVisible, launcherVisible, launcherRight, viewportWidth, minPanelWidth, panelWidth, maxPanelWidth, resizing, resize, attach, detach, context, getElement: () => element, getEpoch: () => epoch }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch, (_p, _d) => props, () => props,
    () => route, () => router, {}, {}, {},
    () => {
      const id = ++fetchCount
      const fn = async () => new Response()
      fn.fetchID = id
      return fn
    },
    () => [], useAddonContextUser,
    () => ({ tag: 'railgrid-addon-agents' }), overrides.loadAddonScript ?? (async () => {}),
    () => {}, ref(false), consolePage({ route, tenant, addons }), () => ({ reservation }), () => insets, () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => 16, maxSidePanelWidth, resizeSidePanel,
    p => p, {}, () => docks, () => addons,
    'agents', () => overlay, () => auth, () => tenant, () => () => {},
    () => terminal, () => theme, createdDocument, { innerWidth: 1280, addEventListener() {}, removeEventListener() {} }, () => 1, () => {}, mountEl,
  )

  return { ...wrapped, props, overlay, theme, route, insets, reservation, docks, mountEl, createdDocument, elements, getFetchCount: () => fetchCount }
}

test('AgentsOverlay keeps container mounted across offered transitions and uses canonical AIPaneDivider', () => {
  assert.match(template, /v-if="overlay\.available"\s+v-show="offered"/)
  assert.match(template, /<AIPaneDivider[\s\S]*:aria-valuenow="panelWidth"[\s\S]*:aria-valuemin="minPanelWidth"[\s\S]*:aria-valuemax="maxPanelWidth"/)
  assert.match(style, /\.agents-overlay-panel \.agents-overlay-resize[\s\S]*user-select:\s*none/)
  assert.match(style, /\.agents-overlay-panel \.agents-overlay-resize:focus-visible[\s\S]*outline:\s*2px solid var\(--color-accent\)/)
  assert.match(script, /if \(element && \(!element\.isConnected \|\| \(mountEl && element\.parentNode !== mountEl\)\)\)/)
  assert.match(script, /\[role="alertdialog"\]/)
  assert.equal(typeof setup().context(0).track, 'function')
})

test('AgentsOverlay resize prevents text selection and restores body styles on finish', () => {
  const s = setup()
  const listeners = new Map()
  let captured = false
  let prevented = false
  const handle = {
    addEventListener(type, fn) { listeners.set(type, fn) },
    removeEventListener(type) { listeners.delete(type) },
    hasPointerCapture: () => captured,
    setPointerCapture: () => { captured = true },
    releasePointerCapture: () => { captured = false },
  }
  s.resize({
    button: 0,
    pointerId: 7,
    clientX: 800,
    currentTarget: handle,
    preventDefault() { prevented = true },
  })
  assert.equal(prevented, true)
  assert.equal(s.resizing.value, true)
  assert.equal(s.createdDocument.body.style.userSelect, 'none')
  assert.equal(s.createdDocument.body.style.cursor, 'col-resize')

  listeners.get('pointerup')?.({ pointerId: 7, type: 'pointerup', clientX: 740 })
  assert.equal(s.resizing.value, false)
  assert.equal(s.createdDocument.body.style.userSelect, '')
  assert.equal(s.createdDocument.body.style.cursor, '')
})

test('AgentsOverlay keeps ARIA min/value/max separator bounds ordered on narrow desktop viewports', () => {
  const s = setup()
  s.viewportWidth.value = 800
  s.insets.navigationWidth = 240
  assert.equal(s.maxPanelWidth.value, 200)
  assert.equal(s.minPanelWidth.value, 200)
  assert.equal(s.panelWidth.value, 200)
  assert.ok(s.minPanelWidth.value <= s.panelWidth.value)
  assert.ok(s.panelWidth.value <= s.maxPanelWidth.value)
})

test('AgentsOverlay initializes launcherVisible without TDZ ReferenceError when overlay starts closed', () => {
  const onDash = setup({ open: false, routeName: 'dashboard' })
  assert.equal(onDash.offered.value, false)
  assert.equal(onDash.panelVisible.value, false)
  assert.equal(onDash.launcherVisible.value, false)

  const onAddon = setup({ open: false, routeName: 'addon' })
  assert.equal(onAddon.offered.value, true)
  assert.equal(onAddon.launcherVisible.value, true)
})

test('AgentsOverlay moves its launcher left of what the docks reserved at the right, and back', () => {
  const s = setup({ open: false, routeName: 'addon' })
  assert.match(template, /'--overlay-right': launcherRight/)
  // Nothing reserved: the launcher sits where it always has, at the right
  // inset (the navigation rail, here none).
  assert.equal(s.launcherRight.value, '0px')
  // A dock attached a 360px panel at the right: the launcher moves into the
  // page's bottom corner, left of it.
  s.reservation.value = { left: 300, right: 360 }
  assert.equal(s.launcherRight.value, 'calc(0px + 360px)')
  s.insets.right = '56px'
  assert.equal(s.launcherRight.value, 'calc(56px + 360px)')
  // A left reservation alone does not move it.
  s.reservation.value = { left: 300, right: 0 }
  assert.equal(s.launcherRight.value, '56px')
})

test('AgentsOverlay reuses a single fetch instance per attach epoch and re-attaches if element disconnects', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  await s.attach()

  const el1 = s.getElement()
  assert.ok(el1)
  const initialFetch = el1.railgridContext.fetch
  assert.equal(s.getFetchCount(), 1)

  // Updating theme and pendingSend must keep the exact same fetch function.
  s.theme.resolved = 'light'
  s.overlay.pendingSend = { id: 1, agent: 'helper', text: 'hello' }
  await nextTick()
  assert.equal(el1.railgridContext.fetch, initialFetch)
  assert.equal(s.getFetchCount(), 1)

  // Simulating an unexpected disconnect should allow attach/watcher recovery cleanly
  // once returning to a page where the panel is reopened.
  el1.remove()
  s.route.name = 'addon'
  s.route.params = { addon: 'agents', subPath: ['agents', 'helper', 'chat'] }
  await nextTick()
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  s.overlay.openOverlay()
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 0))

  assert.ok(s.getElement())
  assert.equal(s.getElement().isConnected, true)
  assert.notEqual(s.getElement().railgridContext.fetch, initialFetch)
})

test('AgentsOverlay steps aside on Home and Threads without closing overlay.open and restores when returning', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  await s.attach()

  const el = s.getElement()
  assert.ok(el)
  assert.equal(s.offered.value, true)
  assert.equal(s.panelVisible.value, true)
  el.railgridContext.overlay.reportSession({ agent: 'helper', threadID: 't-42', title: 'Inspect build' })
  assert.deepEqual(s.overlay.activeSession, { agent: 'helper', threadID: 't-42', title: 'Inspect build' })

  // Visiting Home steps the overlay aside without closing overlay.open or detaching the element.
  s.route.name = 'dashboard'
  s.route.params = {}
  await nextTick()
  assert.equal(s.offered.value, false)
  assert.equal(s.panelVisible.value, false)
  assert.equal(s.launcherVisible.value, false)
  assert.equal(s.overlay.open, true)
  assert.equal(el.isConnected, true)
  assert.deepEqual(s.overlay.activeSession, { agent: 'helper', threadID: 't-42', title: 'Inspect build' })

  // Navigating back to a non-chat page restores the exact same overlay element open.
  s.route.name = 'addon'
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  await nextTick()
  assert.equal(s.offered.value, true)
  assert.equal(s.panelVisible.value, true)
  assert.equal(s.overlay.open, true)
  assert.equal(s.getElement(), el)

  // Any add-on suppressing the overlay steps it aside without closing overlay.open.
  s.route.params = { addon: 'agents', subPath: ['threads'] }
  s.overlay.addonOverlayMode = 'hidden'
  await nextTick()
  assert.equal(s.offered.value, false)
  assert.equal(s.overlay.open, true)
  s.overlay.addonOverlayMode = 'default'
  await nextTick()
  assert.equal(s.offered.value, true)

  s.detach()
  assert.equal(s.overlay.activeSession, null)
})

test('AgentsOverlay hides when addonOverlayMode is hidden and defaults to collapsed with project context on Projects detail pages', async () => {
  const onThreads = setup({ open: true, routeName: 'addon' })
  onThreads.route.params = { addon: 'agents', subPath: ['threads'] }
  onThreads.overlay.addonOverlayMode = 'hidden'
  await nextTick()
  assert.equal(onThreads.offered.value, false)
  assert.equal(onThreads.panelVisible.value, false)
  assert.equal(onThreads.launcherVisible.value, false)

  // Previously open overlay collapses when entering a full project preview,
  // while keeping project context ready when the user clicks the floating launcher.
  const onProject = setup({ open: true, routeName: 'addon' })
  onProject.route.params = { addon: 'agents', subPath: ['projects', 'pto-tracker'] }
  await nextTick()
  assert.equal(onProject.offered.value, true)
  assert.equal(onProject.overlay.open, false)
  assert.equal(onProject.panelVisible.value, false)
  assert.equal(onProject.launcherVisible.value, true)
  assert.equal(onProject.context(onProject.getEpoch()).overlay.project, 'pto-tracker')

  // Leaving a project detail page clears project context.
  onProject.route.params = { addon: 'agents', subPath: ['projects'] }
  await nextTick()
  assert.equal(onProject.context(onProject.getEpoch()).overlay.project, null)

  // Bare /agents/<name> and /agents/<name>/config keep the overlay offered, while /agents/<name>/chat hides same-agent overlay.
  onProject.route.params = { addon: 'agents', subPath: ['agents', 'helper'] }
  await nextTick()
  assert.equal(onProject.offered.value, true)
  assert.equal(onProject.launcherVisible.value, true)

  onProject.route.params = { addon: 'agents', subPath: ['agents', 'helper', 'config'] }
  await nextTick()
  assert.equal(onProject.offered.value, true)

  onProject.route.params = { addon: 'agents', subPath: ['agents', 'helper', 'chat'] }
  await nextTick()
  assert.equal(onProject.offered.value, false)
})

test('AgentsOverlay collapses on fullscreen project routes even when overlay.available becomes true after mount and preserves collapsed session', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.overlay.available = false
  await nextTick()
  s.overlay.open = true
  s.route.params = { addon: 'agents', subPath: ['', 'projects', 'pto-tracker'] }
  await nextTick()
  assert.equal(s.overlay.open, true)

  s.overlay.available = true
  await nextTick()
  assert.equal(s.overlay.open, false)

  // Any add-on route that sets overlay.addonOverlayMode = 'hidden' hides the floating overlay.
  s.route.params = { addon: 'agents', subPath: ['', 'threads'] }
  s.overlay.addonOverlayMode = 'hidden'
  await nextTick()
  assert.equal(s.offered.value, false)
  assert.equal(s.launcherVisible.value, false)

  s.route.params = { addon: 'ops-copilot', subPath: ['ask'] }
  await nextTick()
  assert.equal(s.offered.value, false)

  s.overlay.addonOverlayMode = 'default'
  await nextTick()
  assert.equal(s.offered.value, true)
  assert.equal(s.launcherVisible.value, true)
})

test('AgentsOverlay does not push activeProjectName into a collapsed mounted element on theme or agent changes', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  await s.attach()
  const el = s.getElement()
  assert.equal(el.railgridContext.overlay.project, null)

  // Enter fullscreen project view: panel collapses while keeping mounted element alive.
  s.route.name = 'addon'
  s.route.params = { addon: 'agents', subPath: ['projects', 'pto-tracker'] }
  await nextTick()
  assert.equal(s.panelVisible.value, false)
  assert.equal(el.railgridContext.overlay.project, null)

  // Theme or agent changes while collapsed must not leak 'pto-tracker' into the hidden element.
  s.theme.resolved = 'light'
  s.overlay.agent = 'other-agent'
  await nextTick()
  assert.equal(el.railgridContext.overlay.project, null)

  // Reopening immediately pushes fresh context including 'pto-tracker', updated theme, and updated agent.
  s.overlay.openOverlay()
  await nextTick()
  assert.equal(s.panelVisible.value, true)
  assert.equal(el.railgridContext.overlay.project, 'pto-tracker')
  assert.equal(el.railgridContext.theme, 'light')
  assert.equal(el.railgridContext.overlay.agent, 'other-agent')
})

test('AgentsOverlay aborts mounting if panelVisible flips false while loadAddonScript is in flight', async () => {
  let resolveScript
  const s = setup({
    open: true,
    routeName: 'addon',
    loadAddonScript: () => new Promise(resolve => { resolveScript = resolve }),
  })
  s.route.params = { addon: 'ops-copilot', subPath: ['dashboard'] }
  await nextTick()
  assert.equal(s.panelVisible.value, true)

  // Suppress overlay while script is still loading.
  s.overlay.addonOverlayMode = 'hidden'
  await nextTick()
  assert.equal(s.panelVisible.value, false)

  resolveScript?.()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(s.getElement(), null)
  assert.equal(s.elements.length, 0)
})

test('AgentsOverlay refreshes mounted context when route changes while open and hides protruding resize grip svg', async () => {
  assert.match(style, /\.agents-overlay-panel \.agents-overlay-resize :deep\(svg\)\s*\{\s*display:\s*none;\s*\}/)
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  s.route.path = '/org-1/ws-1/addons/agents/projects'
  await s.attach()
  const el = s.getElement()
  const initialContext = el.railgridContext
  const initialFetch = initialContext.fetch

  s.route.params = { addon: 'infrastructure', subPath: ['instances', 'checkout'] }
  s.route.path = '/org-1/ws-1/addons/infrastructure/instances/checkout'
  await nextTick()

  assert.notEqual(el.railgridContext, initialContext)
  assert.equal(el.railgridContext.fetch, initialFetch)
  assert.deepEqual(el.railgridContext.overlay.pageContext(), {
    workspace: 'Workspace 1',
    addon: 'infrastructure',
    path: '/org-1/ws-1/addons/infrastructure/instances/checkout',
    view: 'instances/checkout',
  })
})

test('AgentsOverlay context lists the mounted docks and the members, and is pushed again when a dock mounts', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'infrastructure', subPath: ['instances'] }
  s.route.path = '/org-1/ws-1/addons/infrastructure/instances'
  await s.attach()
  const el = s.getElement()
  const initialContext = el.railgridContext
  assert.deepEqual(initialContext.docks(), [])
  assert.deepEqual(await initialContext.members(), [{ user: 'ada' }])

  s.docks.mounted = ['notes']
  await nextTick()

  assert.notEqual(el.railgridContext, initialContext)
  assert.deepEqual(el.railgridContext.docks(), [{ addon: 'notes', displayName: 'notes dock' }])
  assert.equal(el.railgridContext.dockAvailable('notes'), true)

  s.detach()
  assert.deepEqual(initialContext.docks(), [])
  await assert.rejects(initialContext.members(), /closed/)
})

test('AgentsOverlay passes displayName from auth.self into AddonContext.user and refreshes when auth.self resolves', async () => {
  let fetchSelfCalls = 0
  const auth = reactive({
    isAuthenticated: true,
    token: 'tok-1',
    user: { userId: 'u-1', email: '  cdwilhite0601@example.com  ' },
    self: null,
    fetchSelf: async () => { fetchSelfCalls += 1 },
    getValidToken: async () => 'tok',
  })
  const s = setup({ open: true, routeName: 'addon', auth })
  s.route.params = { addon: 'infrastructure', subPath: ['instances'] }
  await s.attach()
  const el = s.getElement()

  assert.equal(fetchSelfCalls, 1)
  const initialCtx = el.railgridContext
  assert.deepEqual(initialCtx.user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
  })
  assert.equal('displayName' in initialCtx.user, false)

  // Resolving auth.self with blank displayName and matching email should not reassign railgridContext.
  auth.self = {
    user: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: '   ',
    rbacIdentity: 'oidc:cdwilhite0601@example.com',
  }
  await nextTick()
  assert.equal(el.railgridContext, initialCtx)

  auth.self = {
    user: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: 'Craig Wilhite',
    rbacIdentity: 'oidc:cdwilhite0601@example.com',
  }
  await nextTick()

  assert.notEqual(el.railgridContext, initialCtx)
  assert.deepEqual(el.railgridContext.user, {
    id: 'u-1',
    email: 'cdwilhite0601@example.com',
    displayName: 'Craig Wilhite',
  })

  // Rotating session token in-place (while isAuthenticated stays true) re-invokes fetchSelf.
  auth.token = 'tok-2'
  await nextTick()
  assert.equal(fetchSelfCalls, 2)
})

test('AgentsOverlay collapses and hides on /organizations while keeping the mounted element alive until scope changes', async () => {
  const s = setup({ open: true, routeName: 'addon' })
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  s.route.path = '/org-1/ws-1/addons/agents/projects'
  await s.attach()

  const el = s.getElement()
  assert.ok(el)
  const initialCtx = el.railgridContext
  el.railgridContext.overlay.reportSession({ agent: 'helper', threadID: 't-77', title: 'Draft reply' })
  assert.equal(s.offered.value, true)
  assert.equal(s.panelVisible.value, true)
  assert.ok(s.overlay.sidePanelWidth > 0)

  // Loading gate suspends first, then /organizations commits off-workspace.
  s.props.suspended = true
  await nextTick()
  assert.equal(s.offered.value, false)
  assert.equal(s.overlay.sidePanelWidth, 0)
  assert.equal(s.overlay.chatLauncherVisible, false)

  s.props.workspaceRoute = false
  s.route.name = 'organizations'
  s.route.params = {}
  s.route.path = '/organizations'
  s.props.suspended = false
  await nextTick()

  assert.equal(s.overlay.open, false)
  assert.equal(s.offered.value, false)
  assert.equal(s.panelVisible.value, false)
  assert.equal(s.launcherVisible.value, false)
  assert.equal(s.overlay.sidePanelWidth, 0)
  assert.equal(s.overlay.chatLauncherVisible, false)
  assert.equal(el.isConnected, true)
  assert.equal(s.getElement(), el)
  assert.deepEqual(s.overlay.activeSession, { agent: 'helper', threadID: 't-77', title: 'Draft reply' })
  assert.equal(el.railgridContext.overlay.open, false)
  assert.equal(el.railgridContext.overlay.project, initialCtx.overlay.project)
  assert.equal(el.railgridContext.overlay.agent, initialCtx.overlay.agent)
  assert.equal(el.railgridContext.theme, initialCtx.theme)
  assert.equal(el.railgridContext.basePath, initialCtx.basePath)

  // Opening while off a workspace route immediately collapses again.
  s.overlay.openOverlay()
  await nextTick()
  assert.equal(s.overlay.open, false)
  assert.equal(s.panelVisible.value, false)

  // Returning to the same workspace keeps it collapsed and reuses the same mounted element on reopen.
  s.props.workspaceRoute = true
  s.route.name = 'addon'
  s.route.params = { addon: 'agents', subPath: ['projects'] }
  s.route.path = '/org-1/ws-1/addons/agents/projects'
  await nextTick()
  assert.equal(s.overlay.open, false)
  assert.equal(s.offered.value, true)
  assert.equal(s.panelVisible.value, false)
  assert.equal(s.launcherVisible.value, true)

  s.overlay.openOverlay()
  await nextTick()
  assert.equal(s.panelVisible.value, true)
  assert.equal(s.getElement(), el)
  assert.equal(el.isConnected, true)

  // Switching to a different org clears availability/scope and detaches the element.
  s.overlay.available = false
  s.overlay.scope = ''
  await nextTick()
  assert.equal(el.isConnected, false)
  assert.equal(s.getElement(), null)
  assert.equal(s.overlay.activeSession, null)
})

test('AgentsOverlay skips loadAgents while off workspace route or suspended', async () => {
  let loadCalls = 0
  const s = setup({
    open: false,
    routeName: 'organizations',
    workspaceRoute: false,
    suspended: false,
    loadAgents: async () => { loadCalls += 1 },
  })
  s.overlay.agentsScope = ''
  await nextTick()
  assert.equal(loadCalls, 0)

  s.props.workspaceRoute = true
  s.props.suspended = true
  await nextTick()
  assert.equal(loadCalls, 0)

  s.props.suspended = false
  await nextTick()
  assert.equal(loadCalls, 1)
})
