import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'

const values = new Map()
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}
globalThis.sessionStorage = globalThis.localStorage

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-route-context'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})

const { useAuthStore } = await vite.ssrLoadModule('/src/stores/auth.ts')
const { useAddonsStore } = await vite.ssrLoadModule('/src/stores/addons.ts')
const { useAgentsOverlayStore } = await vite.ssrLoadModule('/src/stores/agentsOverlay.ts')
const { useRouteContextStore } = await vite.ssrLoadModule('/src/stores/routeContext.ts')
const { saveAuth } = await vite.ssrLoadModule('/src/auth/token.ts')

test.after(() => vite.close())

const ORG_ID = '11111111-1111-4111-8111-111111111111'
const WS_ID = '22222222-2222-4222-8222-222222222222'
const CLUSTER = 'root:org-ws'

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function orgObject(uuid = ORG_ID, displayName = 'Acme') {
  return { metadata: { name: uuid }, spec: { displayName } }
}

function workspaceObject(uuid = WS_ID, clusterName = CLUSTER, type = 'Team') {
  return {
    metadata: { name: uuid },
    spec: { displayName: 'Main', type },
    status: clusterName ? { clusterName } : {},
  }
}

function addonCatalogItems(includeAgents = true) {
  return includeAgents
    ? [{
        metadata: {
          name: 'agents',
          annotations: { 'extensions.railgrid.ai/bound': 'true' },
        },
        spec: {
          displayName: 'Agents',
          ui: { group: 'agents.ai.railgrid.ai', version: 'v1alpha1', section: 'work' },
        },
      }]
    : []
}

function setupSession({ fetchImpl }) {
  values.clear()
  saveAuth({
    idToken: 'bearer-1',
    expiresAt: 0,
    email: 'alice@example.com',
    userId: 'u-1',
    clusterName: '',
  })
  globalThis.fetch = fetchImpl
  setActivePinia(createPinia())
  return {
    auth: useAuthStore(),
    addons: useAddonsStore(),
    overlay: useAgentsOverlayStore(),
    context: useRouteContextStore(),
  }
}

test('routeContext Wave 1 fetches org, workspace, self, and addons catalog in parallel before resolve returns', async () => {
  const calls = []
  const { auth, addons, context } = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      calls.push(target)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) return jsonResponse(workspaceObject())
      if (target.endsWith('/users/me')) {
        return jsonResponse({
          metadata: { name: 'u-1' },
          spec: { name: 'Alice Example', email: 'alice@example.com', rbacIdentity: 'u-1' },
        })
      }
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      return new Response('', { status: 404 })
    },
  })

  const ok = await context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  assert.equal(ok, true)
  assert.equal(context.state, 'ready')
  assert.equal(addons.loaded, true)
  assert.equal(addons.scope, `${ORG_ID}:${WS_ID}`)
  assert.equal(addons.withPages.length, 1)
  assert.equal(auth.self?.displayName, 'Alice Example')
  assert.equal(calls.some(u => u.endsWith('/users/me')), true)
  assert.equal(calls.some(u => u.endsWith('/addons')), true)
})

test('routeContext discards speculative catalog when org or workspace returns 403/404', async () => {
  const { addons, context } = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) return new Response('', { status: 403 })
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      return jsonResponse({})
    },
  })
  addons.commitCatalog(ORG_ID, 'other-ws', addonCatalogItems(true))

  const ok = await context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  assert.equal(ok, true)
  assert.equal(context.state, 'unavailable')
  assert.equal(addons.loaded, false)
  assert.deepEqual(addons.addons, [])
})

test('routeContext clears addons for Addon workspaces and provisioning workspaces without clusterName', async () => {
  const addonWs = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) return jsonResponse(workspaceObject(WS_ID, CLUSTER, 'Addon'))
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      return jsonResponse({})
    },
  })
  addonWs.addons.commitCatalog(ORG_ID, 'other-ws', addonCatalogItems(true))
  await addonWs.context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  assert.equal(addonWs.context.state, 'ready')
  assert.equal(addonWs.addons.loaded, false)

  const pendingWs = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) return jsonResponse(workspaceObject(WS_ID, '', 'Team'))
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      return jsonResponse({})
    },
  })
  pendingWs.addons.commitCatalog(ORG_ID, 'other-ws', addonCatalogItems(true))
  await pendingWs.context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  assert.equal(pendingWs.context.state, 'pending')
  assert.equal(pendingWs.addons.loaded, false)
})

test('routeContext keeps workspace ready when speculative catalog returns 500, skips repeat loading gate, and supports retry', async () => {
  let catalogStatus = 500
  let orgCalls = 0
  let wsCalls = 0
  let catalogCalls = 0
  const { addons, context } = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) {
        orgCalls += 1
        return jsonResponse(orgObject())
      }
      if (target.endsWith(`/workspaces/${WS_ID}`)) {
        wsCalls += 1
        return jsonResponse(workspaceObject())
      }
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        catalogCalls += 1
        return catalogStatus === 200
          ? jsonResponse({ items: addonCatalogItems(true) })
          : new Response('upstream error', { status: catalogStatus })
      }
      return jsonResponse({})
    },
  })

  const ok = await context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  assert.equal(ok, true)
  assert.equal(context.state, 'ready')
  assert.equal(addons.loaded, false)
  assert.equal(addons.scope, `${ORG_ID}:${WS_ID}`)
  assert.match(addons.error, /500/)
  assert.equal(orgCalls, 1)
  assert.equal(wsCalls, 1)
  // readDestination retries HTTP 500 twice (1 initial + 2 retries = 3).
  assert.equal(catalogCalls, 3)

  const statesSeen = []
  const { watch } = await import('vue')
  const stop = watch(() => context.state, (next) => { statesSeen.push(next) }, { flush: 'sync' })

  const secondOk = await context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  stop()
  assert.equal(secondOk, true)
  assert.equal(context.state, 'ready')
  assert.equal(statesSeen.includes('loading'), false, `repeat resolve must not re-enter loading: ${JSON.stringify(statesSeen)}`)
  assert.equal(orgCalls, 1)
  assert.equal(wsCalls, 1)
  assert.equal(catalogCalls, 3)

  catalogStatus = 200
  await addons.retry()
  assert.equal(addons.loaded, true)
  assert.equal(addons.error, '')
  assert.equal(addons.addons.length, 1)
  assert.equal(catalogCalls, 4)
})

test('routeContext clears addons synchronously on identity switch and fences in-flight responses', async () => {
  let resolveOrg
  const { auth, addons, context } = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) {
        return new Promise((resolve) => { resolveOrg = resolve })
      }
      if (target.endsWith(`/workspaces/${WS_ID}`)) return jsonResponse(workspaceObject())
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      return jsonResponse({})
    },
  })
  addons.commitCatalog(ORG_ID, WS_ID, addonCatalogItems(true))
  const inflight = context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID })
  await new Promise((resolve) => setTimeout(resolve, 0))

  saveAuth({ idToken: 'bearer-2', expiresAt: 0, email: 'bob@example.com', userId: 'u-2', clusterName: '' })
  auth.user = { email: 'bob@example.com', userId: 'u-2' }

  // Synchronous flush clears addons immediately before any next frame.
  assert.equal(addons.loaded, false)
  assert.deepEqual(addons.addons, [])

  resolveOrg(jsonResponse(orgObject()))
  const ok = await inflight
  assert.equal(ok, false)
  assert.equal(addons.loaded, false)
})

test('routeContext warmDashboard runs Wave 2 cluster calls only after clusterName is confirmed and bounds slow waits', async () => {
  const order = []
  let workspaceResolved = false
  const fast = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      order.push(target)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) {
        workspaceResolved = true
        return jsonResponse(workspaceObject())
      }
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      if (target.includes(`/clusters/${encodeURIComponent(CLUSTER)}/`)) {
        assert.equal(workspaceResolved, true, 'cluster reads must never run before authoritative workspace resolution')
        if (target.endsWith('/agents')) {
          return jsonResponse({ items: [{ metadata: { name: 'assistant' }, spec: { displayName: 'Assistant' } }] })
        }
        if (target.endsWith('/models')) {
          return jsonResponse({ items: [{ metadata: { name: 'gemini-4' }, spec: { providerRef: { name: 'google' } } }] })
        }
        if (target.endsWith('/modelproviders')) {
          return jsonResponse({ items: [{ metadata: { name: 'google' }, spec: { type: 'gemini' } }] })
        }
      }
      return jsonResponse({ items: [] })
    },
  })

  const ok = await fast.context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID }, false, { warmDashboard: true })
  assert.equal(ok, true)
  assert.equal(fast.context.state, 'ready')
  assert.equal(fast.overlay.agents.length, 1)
  assert.equal(fast.overlay.homeModelsSettled, true)
  assert.equal(fast.overlay.homeModels.length, 1)

  // Slow Wave 2 should resolve after the bounded timeout without blocking forever.
  let releaseSlowModels
  const slow = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target.endsWith(`/organizations/${ORG_ID}`)) return jsonResponse(orgObject())
      if (target.endsWith(`/workspaces/${WS_ID}`)) return jsonResponse(workspaceObject())
      if (target.endsWith('/apis/extensions.railgrid.ai/v1alpha1/addons')) {
        return jsonResponse({ items: addonCatalogItems(true) })
      }
      if (target.endsWith('/models')) {
        return new Promise((resolve) => { releaseSlowModels = resolve })
      }
      return jsonResponse({ items: [] })
    },
  })
  const start = Date.now()
  const okSlow = await slow.context.resolve({ orgUUID: ORG_ID, workspaceUUID: WS_ID }, false, { warmDashboard: true })
  const elapsed = Date.now() - start
  assert.equal(okSlow, true)
  assert.equal(slow.context.state, 'ready')
  assert.ok(elapsed >= 1350 && elapsed < 3000, `expected bounded wait ~1500ms, got ${elapsed}ms`)
  releaseSlowModels?.(jsonResponse({ items: [] }))
})

test('authenticated detectAuthMode does not block on slow /services/authentication/config while ensureAuthConfig resolves it', async () => {
  let resolveAuthConfig
  const { auth } = setupSession({
    fetchImpl: async (url) => {
      const target = String(url)
      if (target === '/config.json') return jsonResponse({})
      if (target.endsWith('/services/authentication/config')) {
        return new Promise((resolve) => { resolveAuthConfig = resolve })
      }
      return new Response('', { status: 404 })
    },
  })

  await auth.detectAuthMode()
  assert.equal(auth.initialized, true)
  assert.equal(auth.authMode, null)

  const configWait = auth.ensureAuthConfig()
  resolveAuthConfig(jsonResponse({ oidc: true, tokenLogin: true }))
  await configWait
  assert.equal(auth.authMode, 'both')
})
