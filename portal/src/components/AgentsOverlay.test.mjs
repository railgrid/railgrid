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

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setup({ open = true, routeName = 'dashboard' } = {}) {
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
    overlayFailed: false,
    pendingDraft: null,
    pendingSend: null,
    dashboardOrigin: null,
    select() {},
    setPanelWidthPref(w) { overlay.panelWidthPref = w },
    setSidePanel() {},
    setSidePanelClosing() {},
    setChatLauncherVisible() {},
    loadAgents: async () => {},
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
  const auth = { user: { userId: 'u-1', email: 'a@example.com' }, getValidToken: async () => 'tok' }
  const tenant = { orgUUID: 'org-1', activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1', displayName: 'Workspace 1' } }
  const addons = { withPages: [{ name: 'agents' }] }
  const terminal = { isVisible: false, sessions: [], panelState: { height: 0, isMinimized: false, isFullscreen: false } }
  const insets = reactive({ left: '56px', right: '0px', bottom: '0px', navigationWidth: 56, navigationTop: '0px', navigationRight: '0px' })

  const wrapped = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'useRoute', 'useRouter', 'Hexagon', 'Loader2', 'AIPaneDivider',
    'createAddonFetch', 'resolveAddonTarget', 'resourceRouteCatalog',
    'coreAddonScript', 'loadAddonScript', 'offerAssistantEvent',
    'pageResource',
    'gettingStartedFocused', 'useLayoutInsets', 'useScopedNavigation',
    'toastBottomOffsetPx', 'maxSidePanelWidth', 'resizeSidePanel',
    'portalRoutePath', 'InlineNotification', 'useAddonsStore',
    'AGENTS_ADDON', 'useAgentsOverlayStore', 'useAuthStore', 'useTenantStore',
    'useTerminalSessionsStore', 'useThemeStore', 'document', 'window', 'requestAnimationFrame', 'cancelAnimationFrame', 'mountElArg',
    `${compiled}
    mount.value = mountElArg
    panel.value = { offsetWidth: 440, focus() {} }
    return { offered, panelVisible, launcherVisible, viewportWidth, minPanelWidth, panelWidth, maxPanelWidth, resizing, resize, attach, detach, context, getElement: () => element, getEpoch: () => epoch }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    () => route, () => router, {}, {}, {},
    () => {
      const id = ++fetchCount
      const fn = async () => new Response()
      fn.fetchID = id
      return fn
    },
    () => null, () => [],
    () => ({ tag: 'railgrid-addon-agents' }), async () => {}, () => false,
    () => null,
    ref(false), () => insets, () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => 16, maxSidePanelWidth, resizeSidePanel,
    p => p, {}, () => addons,
    'agents', () => overlay, () => auth, () => tenant,
    () => terminal, () => theme, createdDocument, { innerWidth: 1280, addEventListener() {}, removeEventListener() {} }, () => 1, () => {}, mountEl,
  )

  return { ...wrapped, overlay, theme, route, insets, mountEl, createdDocument, elements, getFetchCount: () => fetchCount }
}

test('AgentsOverlay keeps container mounted across offered transitions and uses canonical AIPaneDivider', () => {
  assert.match(template, /v-if="overlay\.available"\s+v-show="offered"/)
  assert.match(template, /<AIPaneDivider[\s\S]*:aria-valuenow="panelWidth"[\s\S]*:aria-valuemin="minPanelWidth"[\s\S]*:aria-valuemax="maxPanelWidth"/)
  assert.match(style, /\.agents-overlay-panel \.agents-overlay-resize[\s\S]*user-select:\s*none/)
  assert.match(style, /\.agents-overlay-panel \.agents-overlay-resize:focus-visible[\s\S]*outline:\s*2px solid var\(--color-accent\)/)
  assert.match(script, /if \(element && \(!element\.isConnected \|\| \(mountEl && element\.parentNode !== mountEl\)\)\)/)
  assert.match(script, /\[role="alertdialog"\]/)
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
  assert.equal(onDash.offered.value, true)
  assert.equal(onDash.panelVisible.value, false)
  assert.equal(onDash.launcherVisible.value, false)

  const onAddon = setup({ open: false, routeName: 'addon' })
  assert.equal(onAddon.launcherVisible.value, true)
})

test('AgentsOverlay reuses a single fetch instance per attach epoch and re-attaches if element disconnects', async () => {
  const s = setup()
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
  s.route.name = 'dashboard'
  s.route.params = {}
  s.overlay.openOverlay()
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 0))

  assert.ok(s.getElement())
  assert.equal(s.getElement().isConnected, true)
  assert.notEqual(s.getElement().railgridContext.fetch, initialFetch)
})
