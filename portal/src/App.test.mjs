import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { parse, compileScript, compileTemplate } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as Vue from 'vue'
import * as ServerRenderer from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'

const transpile = (source) => ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

const loadTS = (relPath, deps = {}) => {
  const source = readFileSync(new URL(relPath, import.meta.url), 'utf8')
  const exports = {}
  new Function('require', 'exports', transpile(source))((id) => {
    assert.ok(id in deps, `Unexpected import in ${relPath}: ${id}`)
    return deps[id]
  }, exports)
  return exports
}

const navigationExports = loadTS('./portalkit/navigation.ts')
const managementSectionsExports = loadTS('./pages/management/managementSections.ts')
const portalNextExports = loadTS('./auth/portalNext.ts')
const { routes: rawRoutes } = loadTS('./router/routes.ts', {
  '@/portalkit/navigation': navigationExports,
  '@/pages/management/managementSections': managementSectionsExports,
})

const { descriptor } = parse(readFileSync(new URL('./App.vue', import.meta.url), 'utf8'))
const script = compileScript(descriptor, { id: 'app-shell' })
const template = compileTemplate({
  id: 'app-shell',
  filename: 'App.vue',
  source: descriptor.template.content,
  ssr: true,
  ssrCssVars: [],
  compilerOptions: { bindingMetadata: script.bindings },
})
assert.deepEqual(template.errors, [])

const scriptCode = transpile(script.content)
const templateCode = transpile(template.code)

const ORG_ID = '11111111-1111-4111-8111-111111111111'
const WS_ID = '22222222-2222-4222-8222-222222222222'

const marker = (testId) => ({
  render: () => Vue.h('div', { 'data-testid': testId }),
})
const agentsOverlayStub = {
  props: ['workspaceRoute', 'suspended'],
  render() {
    return Vue.h('div', {
      'data-testid': 'agents-overlay',
      'data-workspace-route': String(this.workspaceRoute),
      'data-suspended': String(this.suspended),
    })
  },
}
const emptyComponent = { render: () => null }

const stubRoute = (record) => ({
  ...record,
  ...(record.component ? { component: emptyComponent } : {}),
  ...(record.children ? { children: record.children.map(stubRoute) } : {}),
})
const routeResolver = createRouter({
  history: createMemoryHistory(),
  routes: rawRoutes.map(stubRoute),
})

async function renderApp(url, stateOverrides = {}) {
  const resolved = routeResolver.resolve(url)
  const route = Vue.reactive({
    name: resolved.name,
    path: resolved.path,
    fullPath: resolved.fullPath,
    params: { ...resolved.params },
    query: { ...resolved.query },
    meta: { ...resolved.meta },
  })
  const auth = Vue.reactive({
    token: 'bearer-1',
    detectAuthMode: async () => {},
    logout() {},
    setClusterName() {},
  })
  const tenant = Vue.reactive({
    orgUUID: ORG_ID,
    workspaceMode: 'workspace',
    workspaceSelectionHydrated: true,
    workspaceLoadState: 'ready',
    activeWorkspace: { uuid: WS_ID, clusterName: 'root:org-ws' },
    bootstrapState: stateOverrides.bootstrapState ?? 'ready',
    bootstrapAttempts: 0,
    error: null,
    clearError() {},
  })
  const routeContext = Vue.reactive({
    destination: '',
    blocksRoute: () => Boolean(stateOverrides.scopeBlocked),
    invalidate() {},
  })
  const router = {
    isReady: async () => {},
    replace: async () => {},
  }
  const modules = {
    vue: Vue,
    'vue/server-renderer': ServerRenderer,
    'vue-router': { useRoute: () => route, useRouter: () => router },
    '@/composables/gettingStartedFocus': { gettingStartedFocused: Vue.ref(false) },
    '@/components/RouteContextState.vue': { default: emptyComponent },
    '@/stores/routeContext': { useRouteContextStore: () => routeContext },
    '@/auth/portalNext': { rememberPortalNext() {}, validPortalNext: (v) => v || null },
    '@/portalkit/navigation': navigationExports,
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/tenant': { useTenantStore: () => tenant },
    '@/auth/session': { SESSION_EXPIRED_EVENT: 'railgrid:session-expired', resetSessionExpired() {} },
    '@/lib/constants': { STORAGE_KEYS: { auth: 'railgrid-auth' } },
    '@/router/chunkRecovery': { recoverFromChunkError: () => false },
    '@/addons/addonScript': { setAddonsRelease() {} },
    '@/lib/api': { loadConsoleRelease: async () => '' },
    '@/composables/useLayoutInsets': {
      useLayoutInsets: () => Vue.reactive({ left: '0px', right: '0px', bottom: '0px', navigationTop: '0px' }),
    },
    '@/composables/useToastBottomOffset': {
      toastRightOffsetCss: () => '16px',
      toastTopOffsetPx: () => 16,
    },
    '@/components/ControlPlaneProvisioning.vue': { default: emptyComponent },
    '@/portalkit/ConfirmDialog.vue': { default: emptyComponent },
    '@/portalkit/InlineNotification.vue': { default: emptyComponent },
    '@/portalkit/ToastHost.vue': { default: emptyComponent },
    '@/components/TerminalDock.vue': { default: marker('terminal-dock') },
    '@/components/AgentsOverlay.vue': { default: agentsOverlayStub },
    '@/components/AddonDocks.vue': { default: marker('addon-docks') },
  }

  const load = (code) => {
    const exports = {}
    new Function('require', 'exports', code)((id) => {
      assert.ok(id in modules, `Unexpected import: ${id}`)
      return modules[id]
    }, exports)
    return exports
  }

  const component = load(scriptCode).default
  component.ssrRender = load(templateCode).ssrRender
  const baseSetup = component.setup
  component.setup = (props, context) => {
    const state = baseSetup(props, context)
    state.routerReady.value = true
    return state
  }

  const app = Vue.createSSRApp(component)
  app.component('router-view', {
    setup(_, { slots }) {
      return () => slots.default?.({ Component: emptyComponent })
    },
  })
  return { html: await ServerRenderer.renderToString(app), resolved }
}

function terminalDockTag(html) {
  return html.match(/<div\b[^>]*data-testid="terminal-dock"[^>]*>/)?.[0] ?? null
}

function agentsOverlayTag(html) {
  return html.match(/<div\b[^>]*data-testid="agents-overlay"[^>]*>/)?.[0] ?? null
}

function assertOverlaysHidden(html, label, { workspaceRoute = false, suspended = false } = {}) {
  const overlay = agentsOverlayTag(html)
  assert.ok(overlay, `${label}: AgentsOverlay should remain mounted when authenticated on a non-public route`)
  assert.match(overlay, new RegExp(`data-workspace-route="${workspaceRoute}"`), `${label}: unexpected workspaceRoute prop`)
  assert.match(overlay, new RegExp(`data-suspended="${suspended}"`), `${label}: unexpected suspended prop`)
  assert.equal(html.includes('data-testid="addon-docks"'), false, `${label}: AddonDocks must not render`)
  const terminal = terminalDockTag(html)
  assert.ok(terminal, `${label}: TerminalDock should remain mounted when authenticated on a non-public route`)
  assert.match(terminal, /style="[^"]*display:\s*none[^"]*"/, `${label}: TerminalDock must be hidden`)
}

function assertOverlaysVisible(html, label) {
  const overlay = agentsOverlayTag(html)
  assert.ok(overlay, `${label}: AgentsOverlay must render`)
  assert.match(overlay, /data-workspace-route="true"/, `${label}: AgentsOverlay workspaceRoute must be true`)
  assert.match(overlay, /data-suspended="false"/, `${label}: AgentsOverlay suspended must be false`)
  assert.equal(html.includes('data-testid="addon-docks"'), true, `${label}: AddonDocks must render`)
  const terminal = terminalDockTag(html)
  assert.ok(terminal, `${label}: TerminalDock must render`)
  assert.doesNotMatch(terminal, /display:\s*none/, `${label}: TerminalDock must be visible`)
}

test('App does not render workspace overlays on the org picker', async () => {
  const plain = await renderApp('/organizations')
  assert.equal(plain.resolved.name, 'organizations')
  assertOverlaysHidden(plain.html, '/organizations')

  const fromUrl = `/organizations?from=/${ORG_ID}/${WS_ID}/addons/infrastructure`
  const fromWorkspace = await renderApp(fromUrl)
  assert.equal(fromWorkspace.resolved.name, 'organizations')
  assertOverlaysHidden(fromWorkspace.html, fromUrl)
})

test('App does not render workspace overlays on other non-workspace authenticated routes', async () => {
  const cases = [
    ['/', 'landing'],
    ['/organizations/new', 'organization-create'],
    [`/${ORG_ID}/workspaces`, 'workspace-chooser'],
    [`/${ORG_ID}/settings/organizations`, 'settings-organization-overview'],
    ['/onboarding', 'onboarding'],
    ['/app-access', 'app-access'],
    ['/management/addons', 'management-addons'],
  ]
  for (const [url, expectedName] of cases) {
    const { html, resolved } = await renderApp(url)
    assert.equal(resolved.name, expectedName, `${url}: unexpected route name`)
    assertOverlaysHidden(html, url)
  }
})

test('App renders workspace overlays on workspace-scoped routes', async () => {
  const cases = [
    [`/${ORG_ID}/${WS_ID}`, 'dashboard'],
    [`/${ORG_ID}/${WS_ID}/addons/infrastructure`, 'addon'],
    [`/${ORG_ID}/${WS_ID}/mcp`, 'mcp'],
    [`/${ORG_ID}/${WS_ID}/addons`, 'addons'],
    [`/${ORG_ID}/${WS_ID}/settings/workspaces`, 'settings-workspaces'],
    [`/${ORG_ID}/${WS_ID}/settings/organizations`, 'settings-organizations'],
  ]
  for (const [url, expectedName] of cases) {
    const { html, resolved } = await renderApp(url)
    assert.equal(resolved.name, expectedName, `${url}: unexpected route name`)
    assertOverlaysVisible(html, url)
  }
})

test('App suspends AgentsOverlay and hides other overlays while scopeBlocked or provisioning', async () => {
  const url = `/${ORG_ID}/${WS_ID}/addons/infrastructure`
  const blocked = await renderApp(url, { scopeBlocked: true })
  assertOverlaysHidden(blocked.html, `${url} (scopeBlocked)`, { workspaceRoute: true, suspended: true })

  const provisioning = await renderApp(url, { bootstrapState: 'provisioning' })
  assertOverlaysHidden(provisioning.html, `${url} (provisioning)`, { workspaceRoute: true, suspended: true })
})

test('App does not render workspace overlays on public routes', async () => {
  const cases = [
    ['/login', 'login'],
    ['/s/agents/abcdefghijklmnop', 'public-addon-share'],
    [`/${ORG_ID}/${WS_ID}/unknown`, 'not-found'],
  ]
  for (const [url, expectedName] of cases) {
    const { html, resolved } = await renderApp(url)
    assert.equal(resolved.name, expectedName, `${url}: unexpected route name`)
    assert.equal(resolved.meta.public, true, `${url}: expected meta.public === true`)
    if (expectedName === 'not-found') {
      assert.equal(resolved.params.orgID, undefined)
      assert.equal(resolved.params.workspaceID, undefined)
      assert.ok(resolved.params.pathMatch, `${url}: expected pathMatch param`)
    }
    assert.equal(html.includes('data-testid="agents-overlay"'), false, `${url}: AgentsOverlay must not render`)
    assert.equal(html.includes('data-testid="addon-docks"'), false, `${url}: AddonDocks must not render`)
    assert.equal(terminalDockTag(html), null, `${url}: TerminalDock must not render`)
  }
})

function memoryStorage() {
  const map = new Map()
  return {
    getItem: key => map.get(key) ?? null,
    setItem: (key, value) => map.set(key, String(value)),
    removeItem: key => map.delete(key),
    clear: () => map.clear(),
  }
}

async function mountAppShell(url, overrides = {}) {
  const resolved = routeResolver.resolve(url)
  const route = Vue.reactive({
    name: resolved.name,
    path: resolved.path,
    fullPath: resolved.fullPath,
    params: { ...resolved.params },
    query: { ...resolved.query },
    meta: { ...resolved.meta },
  })
  const calls = {
    logout: 0,
    resetSessionExpired: 0,
    invalidate: 0,
    syncFromStorage: [],
    replace: [],
    recover: [],
    addedListeners: [],
    removedListeners: [],
  }
  const listeners = new Map()
  const local = memoryStorage()
  const session = memoryStorage()
  const mockWindow = {
    addEventListener(type, fn) {
      calls.addedListeners.push([type, fn])
      listeners.set(type, [...(listeners.get(type) ?? []), fn])
    },
    removeEventListener(type, fn) {
      calls.removedListeners.push([type, fn])
      listeners.set(type, (listeners.get(type) ?? []).filter(item => item !== fn))
    },
    dispatch(type, event = {}) {
      for (const fn of [...(listeners.get(type) ?? [])]) fn(event)
    },
  }
  const mockDocument = {
    hidden: false,
    documentElement: {
      classList: { toggle() {}, remove() {} },
      style: { setProperty() {}, removeProperty() {} },
    },
    addEventListener() {},
    removeEventListener() {},
  }
  const prevWindow = globalThis.window
  const prevDocument = globalThis.document
  const prevLocalStorage = globalThis.localStorage
  const prevSessionStorage = globalThis.sessionStorage
  globalThis.window = mockWindow
  globalThis.document = mockDocument
  globalThis.localStorage = local
  globalThis.sessionStorage = session

  const mountedHooks = []
  const unmountedHooks = []
  const auth = Vue.reactive({
    token: overrides.token !== undefined ? overrides.token : 'bearer-1',
    detectAuthMode: async () => {},
    logout() {
      calls.logout++
      auth.token = null
    },
    setClusterName() {},
    syncFromStorage(opts) {
      calls.syncFromStorage.push(opts)
      return overrides.syncResult ?? 'unchanged'
    },
  })
  const tenant = Vue.reactive({
    orgUUID: ORG_ID,
    workspaceMode: 'workspace',
    workspaceSelectionHydrated: true,
    workspaceLoadState: 'ready',
    activeWorkspace: { uuid: WS_ID, clusterName: 'root:org-ws' },
    bootstrapState: 'ready',
    bootstrapAttempts: 0,
    error: null,
    clearError() {},
  })
  const routeContext = Vue.reactive({
    destination: overrides.destination ?? '',
    blocksRoute: () => false,
    invalidate() { calls.invalidate++ },
  })
  const router = {
    isReady: async () => {},
    resolve: (target) => routeResolver.resolve(target),
    replace: async (target) => {
      calls.replace.push(target)
      if (overrides.rejectReplace) {
        throw new TypeError('Failed to fetch dynamically imported module: /assets/LoginPage-old.js')
      }
    },
  }
  const vueWithLifecycle = {
    ...Vue,
    onMounted: (fn) => mountedHooks.push(fn),
    onUnmounted: (fn) => unmountedHooks.push(fn),
    watchEffect: () => {},
    watch: () => {},
  }
  const modules = {
    vue: vueWithLifecycle,
    'vue/server-renderer': ServerRenderer,
    'vue-router': { useRoute: () => route, useRouter: () => router },
    '@/composables/gettingStartedFocus': { gettingStartedFocused: Vue.ref(false) },
    '@/components/RouteContextState.vue': { default: emptyComponent },
    '@/stores/routeContext': { useRouteContextStore: () => routeContext },
    '@/auth/portalNext': portalNextExports,
    '@/portalkit/navigation': navigationExports,
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/tenant': { useTenantStore: () => tenant },
    '@/auth/session': {
      SESSION_EXPIRED_EVENT: 'railgrid-session-expired',
      resetSessionExpired() { calls.resetSessionExpired++ },
    },
    '@/lib/constants': { STORAGE_KEYS: { auth: 'railgrid-auth' } },
    '@/router/chunkRecovery': {
      recoverFromChunkError(href, opts) {
        calls.recover.push({ href, opts })
        return true
      },
    },
    '@/addons/addonScript': { setAddonsRelease() {} },
    '@/lib/api': { loadConsoleRelease: async () => '' },
    '@/composables/useLayoutInsets': {
      useLayoutInsets: () => Vue.reactive({ left: '0px', right: '0px', bottom: '0px', navigationTop: '0px' }),
    },
    '@/composables/useToastBottomOffset': {
      toastRightOffsetCss: () => '16px',
      toastTopOffsetPx: () => 16,
    },
    '@/components/ControlPlaneProvisioning.vue': { default: emptyComponent },
    '@/portalkit/ConfirmDialog.vue': { default: emptyComponent },
    '@/portalkit/InlineNotification.vue': { default: emptyComponent },
    '@/portalkit/ToastHost.vue': { default: emptyComponent },
    '@/components/TerminalDock.vue': { default: marker('terminal-dock') },
    '@/components/AgentsOverlay.vue': { default: agentsOverlayStub },
    '@/components/AddonDocks.vue': { default: marker('addon-docks') },
  }

  const exports = {}
  new Function('require', 'exports', scriptCode)((id) => {
    assert.ok(id in modules, `Unexpected import: ${id}`)
    return modules[id]
  }, exports)
  exports.default.setup({}, { expose() {} })
  for (const fn of mountedHooks) await fn()

  return {
    calls,
    local,
    session,
    mockWindow,
    dispatchSessionExpired: () => mockWindow.dispatch('railgrid-session-expired'),
    dispatchStorage: (event = {}) => mockWindow.dispatch('storage', { key: 'railgrid-auth', storageArea: local, ...event }),
    unmount() {
      for (const fn of unmountedHooks) fn()
    },
    restore() {
      globalThis.window = prevWindow
      globalThis.document = prevDocument
      globalThis.localStorage = prevLocalStorage
      globalThis.sessionStorage = prevSessionStorage
    },
  }
}

test('App onStorage redirects on signed-out and account-changed, ignores refreshed/unchanged/unrelated keys and public routes', async () => {
  const target = `/${ORG_ID}/${WS_ID}`

  // signed-out on protected route
  {
    const shell = await mountAppShell(target, { syncResult: 'signed-out' })
    try {
      shell.dispatchStorage()
      assert.deepEqual(shell.calls.syncFromStorage, [{ preserveCluster: true }])
      assert.equal(shell.session.getItem('railgrid.portal-next'), target)
      assert.equal(shell.calls.invalidate, 1)
      assert.deepEqual(shell.calls.replace, [{ name: 'login', query: { returnTo: target } }])
    } finally {
      shell.restore()
    }
  }

  // account-changed on protected route (with fallback when router.replace rejects)
  {
    const shell = await mountAppShell(target, { syncResult: 'account-changed', rejectReplace: true })
    try {
      shell.dispatchStorage()
      await new Promise(resolve => setTimeout(resolve, 0))
      assert.deepEqual(shell.calls.replace, ['/'])
      assert.deepEqual(shell.calls.recover, [{ href: '/', opts: { replace: true } }])
    } finally {
      shell.restore()
    }
  }

  // refreshed / unchanged do not navigate
  for (const syncResult of ['refreshed', 'unchanged']) {
    const shell = await mountAppShell(target, { syncResult })
    try {
      shell.dispatchStorage()
      assert.equal(shell.calls.syncFromStorage.length, 1)
      assert.equal(shell.calls.replace.length, 0)
      assert.equal(shell.calls.invalidate, 0)
    } finally {
      shell.restore()
    }
  }

  // unrelated key or foreign storageArea is ignored
  {
    const shell = await mountAppShell(target, { syncResult: 'signed-out' })
    try {
      shell.dispatchStorage({ key: 'railgrid-theme' })
      shell.dispatchStorage({ storageArea: memoryStorage() })
      assert.equal(shell.calls.syncFromStorage.length, 0)
      assert.equal(shell.calls.replace.length, 0)
    } finally {
      shell.restore()
    }
  }

  // public routes do not redirect on signed-out or account-changed
  for (const pub of ['/login', '/s/agents/abcdefghijklmnop']) {
    for (const syncResult of ['signed-out', 'account-changed']) {
      const shell = await mountAppShell(pub, { syncResult })
      try {
        shell.dispatchStorage()
        assert.equal(shell.calls.replace.length, 0, `${pub} (${syncResult})`)
      } finally {
        shell.restore()
      }
    }
  }
})

test('App onSessionExpired handles login, auth-callback, public share, protected routes, replaceWithLogin fallback, and unmount cleanup', async () => {
  // login and auth-callback only log out without navigating
  for (const authRoute of ['/login', '/auth/callback']) {
    const shell = await mountAppShell(authRoute)
    try {
      shell.dispatchSessionExpired()
      assert.equal(shell.calls.logout, 1, authRoute)
      assert.equal(shell.calls.replace.length, 0, authRoute)
      assert.equal(shell.calls.invalidate, 0, authRoute)
    } finally {
      shell.restore()
    }
  }

  // public share resets latch without logging out or redirecting
  {
    const shell = await mountAppShell('/s/agents/abcdefghijklmnop')
    try {
      shell.dispatchSessionExpired()
      assert.equal(shell.calls.resetSessionExpired, 1)
      assert.equal(shell.calls.logout, 0)
      assert.equal(shell.calls.replace.length, 0)
    } finally {
      shell.restore()
    }
  }

  // protected route logs out, remembers portalNext, redirects, and falls back to recoverFromChunkError if replace rejects
  {
    const target = `/${ORG_ID}/${WS_ID}`
    const shell = await mountAppShell(target, { rejectReplace: true })
    try {
      shell.dispatchSessionExpired()
      await new Promise(resolve => setTimeout(resolve, 0))
      assert.equal(shell.calls.logout, 1)
      assert.equal(shell.calls.invalidate, 1)
      assert.equal(shell.session.getItem('railgrid.portal-next'), target)
      assert.deepEqual(shell.calls.replace, [{ name: 'login', query: { returnTo: target } }])
      assert.deepEqual(shell.calls.recover, [{ href: `/login?returnTo=${target}`, opts: { replace: true } }])

      shell.unmount()
      const removedTypes = shell.calls.removedListeners.map(([type]) => type)
      assert.ok(removedTypes.includes('railgrid-session-expired'))
      assert.ok(removedTypes.includes('storage'))
    } finally {
      shell.restore()
    }
  }
})
