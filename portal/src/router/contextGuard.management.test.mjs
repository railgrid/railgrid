import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'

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
  cacheDir: join(tmpdir(), 'railgrid-vite-management-guard'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { installContextGuard } = await vite.ssrLoadModule('/src/router/contextGuard.ts')
const { routes } = await vite.ssrLoadModule('/src/router/routes.ts')
const { useRouteContextStore } = await vite.ssrLoadModule('/src/stores/routeContext.ts')
test.after(() => vite.close())

// The portal's own route table, with every page replaced by a stub: the guard
// and the route matching are real, and no page has to be compiled.
const page = { render: () => null }
const stub = route => ({
  ...route,
  ...(route.component ? { component: page } : {}),
  ...(route.children ? { children: route.children.map(stub) } : {}),
})

// portal signs a caller in (or not) and answers the hub's requests: the access
// probe with accessStatus, everything else as a hub that knows no tenants.
function portal({ signedIn = true, accessStatus }) {
  values.clear()
  if (signedIn) values.set('railgrid-auth', JSON.stringify({ idToken: 'bearer-1', expiresAt: 0, email: 'alice@example.test', userId: 'alice', clusterName: '' }))
  const calls = []
  globalThis.fetch = async (url) => {
    calls.push(String(url))
    if (String(url) === '/services/management/access') return new Response(accessStatus === 200 ? '{"user":"alice"}' : '', { status: accessStatus })
    if (String(url).endsWith('/config')) return new Response('{"oidc":false,"tokenLogin":true}', { status: 200 })
    return new Response('', { status: 500 })
  }
  setActivePinia(createPinia())
  const router = createRouter({ history: createMemoryHistory(), routes: routes.map(stub) })
  installContextGuard(router)
  return { router, calls, probes: () => calls.filter(url => url === '/services/management/access').length }
}

test('management paths are their own routes, outside any tenant scope', () => {
  const { router } = portal({ accessStatus: 200 })
  for (const section of ['addons', 'organizations', 'users', 'metering']) {
    const resolved = router.resolve(`/management/${section}`)
    assert.equal(resolved.name, `management-${section}`)
    assert.equal(resolved.meta.management, true)
    assert.deepEqual(resolved.params, {}, 'not captured as an organization or workspace')
    assert.equal(resolved.matched.length, 2, 'rendered inside the management shell')
  }
  assert.equal(router.resolve('/management').meta.management, true)
})

test('a platform manager reaches the management area, on its first section', async () => {
  const { router, probes } = portal({ accessStatus: 200 })
  await router.push('/management')
  assert.equal(router.currentRoute.value.path, '/management/addons')
  assert.equal(useRouteContextStore().state, 'idle', 'no tenant scope is resolved and the loading gate is released')
  await router.push('/management/users')
  assert.equal(router.currentRoute.value.path, '/management/users')
  assert.equal(probes(), 1, 'access is confirmed once, not per navigation')
})

test('a caller who is not a platform manager is sent to landing before the shell mounts', async () => {
  const { router, probes } = portal({ accessStatus: 403 })
  await router.push('/management/organizations')
  const route = router.currentRoute.value
  assert.equal(route.meta.management, undefined)
  assert.equal(route.matched.some(record => record.path.startsWith('/management')), false)
  // Landing itself forwards a caller with no organization to the chooser.
  assert.equal(route.name, 'organizations')
  assert.equal(probes(), 1)
})

test('a signed-out visitor goes through login and is not probed', async () => {
  const { router, probes } = portal({ signedIn: false, accessStatus: 200 })
  await router.push('/management/metering')
  assert.equal(router.currentRoute.value.name, 'login')
  assert.equal(router.currentRoute.value.query.returnTo, '/management/metering')
  assert.equal(probes(), 0)
})
