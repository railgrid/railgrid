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
