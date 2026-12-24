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

const listeners = new Map()
globalThis.window = {
  location: { origin: 'http://localhost' },
  addEventListener: (type, fn) => { listeners.set(type, [...(listeners.get(type) ?? []), fn]) },
  removeEventListener: (type, fn) => { listeners.set(type, (listeners.get(type) ?? []).filter(item => item !== fn)) },
  dispatchEvent: (event) => {
    for (const fn of [...(listeners.get(event.type) ?? [])]) fn(event)
    return true
  },
}
globalThis.CustomEvent = class CustomEvent { constructor(type) { this.type = type } }

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-session-recovery'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})

const { installContextGuard } = await vite.ssrLoadModule('/src/router/contextGuard.ts')
const { routes } = await vite.ssrLoadModule('/src/router/routes.ts')
const { useAuthStore } = await vite.ssrLoadModule('/src/stores/auth.ts')
const { useRouteContextStore } = await vite.ssrLoadModule('/src/stores/routeContext.ts')
const { saveAuth, refreshToken } = await vite.ssrLoadModule('/src/auth/token.ts')
const { rememberPortalNext } = await vite.ssrLoadModule('/src/auth/portalNext.ts')
const { SESSION_EXPIRED_EVENT, getBearerToken, resetSessionExpired } = await vite.ssrLoadModule('/src/auth/session.ts')

test.after(() => vite.close())

const ORG = '11111111-1111-4111-8111-111111111111'
const WS1 = '22222222-2222-4222-8222-222222222221'
const WS2 = '22222222-2222-4222-8222-222222222222'

function json(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function setupPortal({ failLoginChunk = false, recoverNavigation = () => true } = {}) {
  values.clear()
  listeners.clear()
  resetSessionExpired()
  let expired = false

  globalThis.fetch = async (url) => {
    const target = String(url)
    if (target === '/config.json') return json({})
    if (target.endsWith('/services/authentication/config')) return json({ oidc: true, tokenLogin: false })
    if (target.includes('.well-known/openid-configuration')) return json({ token_endpoint: 'https://idp.test/token' })
    if (target === 'https://idp.test/token') return new Response('invalid_grant', { status: 400 })
    if (target.endsWith('/users/me')) return expired ? new Response('', { status: 401 }) : json({ metadata: { name: 'u1' }, spec: { email: 'a@b.c', rbacIdentity: 'u1' } })
    if (target.endsWith(`/organizations/${ORG}`)) return expired ? new Response('', { status: 401 }) : json({ metadata: { name: ORG }, spec: { displayName: 'Org' } })
    if (target.endsWith(`/workspaces/${WS1}`)) return expired ? new Response('', { status: 401 }) : json({ metadata: { name: WS1 }, spec: { displayName: 'WS1', type: 'Team' }, status: { clusterName: 'c1' } })
    if (target.endsWith(`/workspaces/${WS2}`)) return expired ? new Response('', { status: 401 }) : json({ metadata: { name: WS2 }, spec: { displayName: 'WS2', type: 'Team' }, status: { clusterName: 'c2' } })
    if (target.endsWith('/addons')) return expired ? new Response('', { status: 401 }) : json({ items: [] })
    return new Response('', { status: 404 })
  }

  const page = { render: () => null }
  const stub = r => ({
    ...r,
    ...(r.component ? {
      component: async () => {
        if (failLoginChunk && r.name === 'login') {
          throw new TypeError('Failed to fetch dynamically imported module: /assets/LoginPage-old.js')
        }
        return page
      },
    } : {}),
    ...(r.children ? { children: r.children.map(stub) } : {}),
  })

  saveAuth({
    idToken: 'tok1',
    refreshToken: 'ref1',
    expiresAt: Math.floor(Date.now() / 1000) + 3600,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'a@b.c',
    userId: 'u1',
    clusterName: 'c1',
  })
  setActivePinia(createPinia())
  const router = createRouter({ history: createMemoryHistory(), routes: routes.map(stub) })
  installContextGuard(router, { recoverNavigation })
  const auth = useAuthStore()
  const context = useRouteContextStore()

  let expiredEvents = 0
  window.addEventListener(SESSION_EXPIRED_EVENT, () => {
    expiredEvents++
    const destination = context.destination || router.currentRoute.value.fullPath
    rememberPortalNext(destination)
    context.invalidate()
    auth.logout()
    void router.replace({ name: 'login', query: { returnTo: destination } }).catch(() => {})
  })

  return {
    router,
    auth,
    context,
    expireNow() {
      const stored = JSON.parse(values.get('railgrid-auth'))
      stored.expiresAt = Math.floor(Date.now() / 1000) - 3600
      values.set('railgrid-auth', JSON.stringify(stored))
      expired = true
    },
    getExpiredEvents: () => expiredEvents,
  }
}

test('stale LoginPage chunk during expired-session navigation triggers hard login recovery instead of stranding in idle', async () => {
  const recovered = []
  const portal = setupPortal({
    failLoginChunk: true,
    recoverNavigation: (href, options) => {
      recovered.push({ href, options })
      return true
    },
  })

  await portal.router.push(`/${ORG}/${WS1}`)
  portal.expireNow()
  await portal.router.push(`/${ORG}/${WS2}`).catch(() => {})
  await new Promise(resolve => setTimeout(resolve, 20))

  assert.equal(recovered.length, 1)
  assert.equal(recovered[0].href, `/login?returnTo=/${ORG}/${WS2}`)
  assert.deepEqual(recovered[0].options, { replace: true })
  assert.equal(portal.auth.token, null)
})

test('when hard login recovery is suppressed after logout, restoreCommittedContext does not double-recover, preserves portalNext, settles to error, and wires Retry', async () => {
  const recovered = []
  const replacedLocations = []
  const prevReplace = globalThis.window.location.replace
  globalThis.window.location.replace = (url) => { replacedLocations.push(url) }
  try {
    const portal = setupPortal({
      failLoginChunk: true,
      recoverNavigation: (href, options) => {
        recovered.push({ href, options })
        return false
      },
    })

    await portal.router.push(`/${ORG}/${WS1}`)
    portal.expireNow()
    await portal.router.push(`/${ORG}/${WS2}`).catch(() => {})
    await new Promise(resolve => setTimeout(resolve, 20))

    assert.equal(recovered.length, 1, 'restoreCommittedContext must not retry recovery after router.onError already attempted /login')
    assert.equal(recovered[0].href, `/login?returnTo=/${ORG}/${WS2}`)
    assert.equal(values.get('railgrid.portal-next'), `/${ORG}/${WS2}`)
    assert.equal(portal.auth.token, null)
    assert.equal(portal.context.state, 'error')
    assert.match(portal.context.message, /session has expired/i)

    portal.context.retry()
    assert.deepEqual(replacedLocations, [`/login?returnTo=/${ORG}/${WS2}`])
  } finally {
    globalThis.window.location.replace = prevReplace
  }
})

test('syncFromStorage preserves clusterName when requested and reports exact change kind', async () => {
  const portal = setupPortal()
  assert.equal(portal.auth.clusterName, 'c1')

  // Same account, cluster-only change in another tab.
  const otherCluster = {
    idToken: 'tok1',
    refreshToken: 'ref1',
    expiresAt: Math.floor(Date.now() / 1000) + 3600,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'a@b.c',
    userId: 'u1',
    clusterName: 'c-other',
  }
  values.set('railgrid-auth', JSON.stringify(otherCluster))
  assert.equal(portal.auth.syncFromStorage({ preserveCluster: true }), 'unchanged')
  assert.equal(portal.auth.clusterName, 'c1')
  assert.equal(portal.auth.token, 'tok1')

  // Same account, token refreshed in another tab.
  values.set('railgrid-auth', JSON.stringify({ ...otherCluster, idToken: 'tok-refreshed' }))
  assert.equal(portal.auth.syncFromStorage({ preserveCluster: true }), 'refreshed')
  assert.equal(portal.auth.clusterName, 'c1')
  assert.equal(portal.auth.token, 'tok-refreshed')

  // Different account signed in.
  values.set('railgrid-auth', JSON.stringify({ ...otherCluster, idToken: 'tok-bob', userId: 'u2', email: 'bob@b.c', clusterName: 'c-bob' }))
  assert.equal(portal.auth.syncFromStorage({ preserveCluster: true }), 'account-changed')
  assert.equal(portal.auth.user?.userId, 'u2')
  assert.equal(portal.auth.clusterName, 'c-bob')

  // Storage cleared.
  values.delete('railgrid-auth')
  assert.equal(portal.auth.syncFromStorage({ preserveCluster: true }), 'signed-out')
  assert.equal(portal.auth.token, null)
  assert.equal(portal.auth.clusterName, null)
})

test('cross-tab storage clear followed by getValidToken dispatches SESSION_EXPIRED_EVENT and redirects to /login', async () => {
  const portal = setupPortal()
  await portal.router.push(`/${ORG}/${WS1}`)
  assert.equal(portal.context.state, 'ready')

  // Simulate another tab clearing auth storage while this tab still holds auth.token.
  values.delete('railgrid-auth')
  await assert.rejects(() => portal.auth.getValidToken(), /Session expired/)
  await new Promise(resolve => setTimeout(resolve, 20))

  assert.equal(portal.getExpiredEvents(), 1)
  assert.equal(portal.auth.token, null)
  assert.equal(portal.router.currentRoute.value.name, 'login')
})

test('refreshToken returns null and preserves localStorage when IdP response omits id_token', async () => {
  values.clear()
  const initial = {
    idToken: 'tok-old',
    refreshToken: 'ref-old',
    expiresAt: Math.floor(Date.now() / 1000) - 60,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'a@b.c',
    userId: 'u1',
    clusterName: 'c1',
  }
  saveAuth(initial)
  globalThis.fetch = async (url) => {
    const target = String(url)
    if (target.includes('.well-known/openid-configuration')) return json({ token_endpoint: 'https://idp.test/token' })
    if (target === 'https://idp.test/token') return json({ expires_in: 3600 })
    return new Response('', { status: 404 })
  }

  const result = await refreshToken(initial)
  assert.equal(result, null)
  assert.deepEqual(JSON.parse(values.get('railgrid-auth')), initial)
})

test('refreshToken validates discovery token_endpoint, falls back to JWT exp, preserves clusterName, and does not resurrect cleared session', async () => {
  // 1. Missing token_endpoint returns null.
  values.clear()
  const initial = {
    idToken: 'tok-old',
    refreshToken: 'ref-old',
    expiresAt: Math.floor(Date.now() / 1000) - 60,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'a@b.c',
    userId: 'u1',
    clusterName: 'c1',
  }
  saveAuth(initial)
  globalThis.fetch = async (url) => {
    if (String(url).includes('.well-known/openid-configuration')) return json({})
    throw new Error(`unexpected fetch: ${url}`)
  }
  assert.equal(await refreshToken(initial), null)

  // 2. Omitted expires_in decodes JWT exp and preserves mid-flight clusterName update.
  const futureExp = Math.floor(Date.now() / 1000) + 7200
  const b64url = (obj) => btoa(JSON.stringify(obj)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
  const jwt = `${b64url({ alg: 'RS256' })}.${b64url({ exp: futureExp })}.sig`
  globalThis.fetch = async (url) => {
    const target = String(url)
    if (target.includes('.well-known/openid-configuration')) return json({ token_endpoint: 'https://idp.test/token' })
    if (target === 'https://idp.test/token') {
      values.set('railgrid-auth', JSON.stringify({ ...initial, clusterName: 'c-updated' }))
      return json({ id_token: jwt })
    }
    return new Response('', { status: 404 })
  }
  const refreshed = await refreshToken(initial)
  assert.equal(refreshed?.idToken, jwt)
  assert.equal(refreshed?.expiresAt, futureExp)
  assert.equal(refreshed?.clusterName, 'c-updated')
  assert.equal(JSON.parse(values.get('railgrid-auth')).clusterName, 'c-updated')

  // 3. Clearing localStorage mid-refresh does not resurrect the session.
  globalThis.fetch = async (url) => {
    const target = String(url)
    if (target.includes('.well-known/openid-configuration')) return json({ token_endpoint: 'https://idp.test/token' })
    if (target === 'https://idp.test/token') {
      values.delete('railgrid-auth')
      return json({ id_token: jwt, expires_in: 3600 })
    }
    return new Response('', { status: 404 })
  }
  assert.equal(await refreshToken({ ...initial, refreshToken: 'ref-2' }), null)
  assert.equal(values.get('railgrid-auth'), undefined)
})

test('mid-flight account switch in another tab causes refreshToken and getBearerToken to abort without expiring or overwriting the new account', async () => {
  values.clear()
  listeners.clear()
  resetSessionExpired()
  let expiredEvents = 0
  window.addEventListener(SESSION_EXPIRED_EVENT, () => { expiredEvents++ })

  const alice = {
    idToken: 'tok-alice',
    refreshToken: 'ref-alice',
    expiresAt: Math.floor(Date.now() / 1000) - 60,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'alice@b.c',
    userId: 'u-alice',
    clusterName: 'c-alice',
  }
  const bob = {
    idToken: 'tok-bob',
    refreshToken: 'ref-bob',
    expiresAt: Math.floor(Date.now() / 1000) + 3600,
    issuerUrl: 'https://idp.test',
    clientId: 'cid',
    email: 'bob@b.c',
    userId: 'u-bob',
    clusterName: 'c-bob',
  }
  saveAuth(alice)
  globalThis.fetch = async (url) => {
    const target = String(url)
    if (target.includes('.well-known/openid-configuration')) return json({ token_endpoint: 'https://idp.test/token' })
    if (target === 'https://idp.test/token') {
      // Simulate another tab signing in as Bob while Alice's refresh is in flight.
      values.set('railgrid-auth', JSON.stringify(bob))
      return json({ id_token: 'tok-alice-new', expires_in: 3600 })
    }
    return new Response('', { status: 404 })
  }

  await assert.rejects(() => refreshToken(alice), { name: 'AbortError' })
  assert.deepEqual(JSON.parse(values.get('railgrid-auth')), bob)
  assert.equal(expiredEvents, 0)

  // Reset storage back to Alice (expired) and run through getBearerToken() too.
  saveAuth(alice)
  await assert.rejects(() => getBearerToken(), { name: 'AbortError' })
  assert.deepEqual(JSON.parse(values.get('railgrid-auth')), bob)
  assert.equal(expiredEvents, 0)
})

test('anonymous initial load of a public share link from START_LOCATION never redirects to /login on chunk or non-chunk failure', async () => {
  for (const mode of ['chunk-loop-guarded', 'non-chunk']) {
    values.clear()
    listeners.clear()
    resetSessionExpired()
    const recovered = []
    globalThis.fetch = async (url) => {
      const target = String(url)
      if (target === '/config.json') return json({})
      if (target.endsWith('/services/authentication/config')) return json({ oidc: true, tokenLogin: false })
      return new Response('', { status: 404 })
    }
    const page = { render: () => null }
    const stub = r => ({
      ...r,
      ...(r.component ? {
        component: async () => {
          if (r.name === 'public-addon-share') {
            if (mode === 'chunk-loop-guarded') {
              throw new TypeError('Failed to fetch dynamically imported module: /assets/PublicAddonSharePage-old.js')
            }
            throw new Error('Unexpected initialization failure')
          }
          return page
        },
      } : {}),
      ...(r.children ? { children: r.children.map(stub) } : {}),
    })
    setActivePinia(createPinia())
    const router = createRouter({ history: createMemoryHistory(), routes: routes.map(stub) })
    installContextGuard(router, {
      recoverNavigation: (href, options) => {
        recovered.push({ href, options })
        return false
      },
    })
    const context = useRouteContextStore()

    await router.push('/s/agents/abcdefghijklmnop').catch(() => {})
    await new Promise(resolve => setTimeout(resolve, 20))

    assert.equal(values.get('railgrid.portal-next'), undefined, mode)
    assert.equal(recovered.some(item => item.href.startsWith('/login')), false, mode)
    assert.equal(context.state, 'idle', mode)
  }
})
