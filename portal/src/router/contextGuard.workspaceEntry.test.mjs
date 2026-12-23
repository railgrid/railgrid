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
  cacheDir: join(tmpdir(), 'railgrid-vite-workspace-entry-guard'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})

const { installContextGuard } = await vite.ssrLoadModule('/src/router/contextGuard.ts')
const { preferredWorkspace, selectWorkspaceEntry } = await vite.ssrLoadModule('/src/router/workspaceEntry.ts')
const { routes } = await vite.ssrLoadModule('/src/router/routes.ts')
const { useAuthStore } = await vite.ssrLoadModule('/src/stores/auth.ts')
const { useRouteContextStore } = await vite.ssrLoadModule('/src/stores/routeContext.ts')
const { useTenantStore } = await vite.ssrLoadModule('/src/stores/tenant.ts')
const { readLandingScope, rememberLandingScope } = await vite.ssrLoadModule('/src/router/landingPreference.ts')
const { saveAuth } = await vite.ssrLoadModule('/src/auth/token.ts')

test.after(() => vite.close())

const ORG_A = '11111111-1111-4111-8111-111111111111'
const WS_1 = '22222222-2222-4222-8222-222222222221'
const WS_2 = '22222222-2222-4222-8222-222222222222'
const WS_ADDON = '22222222-2222-4222-8222-222222222223'
const USER = { email: 'alice@example.test', userId: 'alice' }

const page = { render: () => null }
const stub = route => ({
  ...route,
  ...(route.component ? { component: page } : {}),
  ...(route.children ? { children: route.children.map(stub) } : {}),
})

function json(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function orgObject(uuid, { displayName = 'Acme', role = 'admin', initialWorkspacePending = false } = {}) {
  return {
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    kind: 'Organization',
    metadata: {
      name: uuid,
      annotations: {
        'tenants.railgrid.ai/role': role,
        ...(initialWorkspacePending ? { 'tenants.railgrid.ai/initial-workspace-pending': 'true' } : {}),
      },
    },
    spec: { displayName, personal: false },
  }
}

function wsObject(uuid, { displayName = 'Workspace', clusterName = 'root:c1', type = 'Team', role = 'admin' } = {}) {
  return {
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    kind: 'Workspace',
    metadata: { name: uuid, annotations: { 'tenants.railgrid.ai/role': role } },
    spec: { displayName, type },
    status: clusterName ? { phase: 'Ready', clusterName } : { phase: 'Provisioning' },
  }
}

function setupPortal(fetchImpl, guardOptions = { pollIntervalMs: 10, provisioningTimeoutMs: 80 }) {
  values.clear()
  saveAuth({ idToken: 'bearer-1', expiresAt: 0, email: USER.email, userId: USER.userId, clusterName: '' })
  globalThis.fetch = async (url, init) => {
    const target = String(url)
    if (target === '/config.json') return json({})
    if (target.endsWith('/services/authentication/config')) return json({ oidc: false, tokenLogin: true })
    if (target.endsWith('/users/me')) {
      return json({ metadata: { name: 'alice' }, spec: { name: 'Alice', email: USER.email, rbacIdentity: 'alice' } })
    }
    return fetchImpl(target, init)
  }
  setActivePinia(createPinia())
  const router = createRouter({ history: createMemoryHistory(), routes: routes.map(stub) })
  installContextGuard(router, guardOptions)
  return {
    router,
    context: useRouteContextStore(),
    tenant: useTenantStore(),
  }
}

test('preferredWorkspace prioritizes remembered usable, then first ready Team, then any ready workspace', () => {
  const provisioning = { uuid: 'ws-p', orgUUID: ORG_A, type: 'Team' }
  const addon = { uuid: WS_ADDON, orgUUID: ORG_A, type: 'Addon', clusterName: 'root:addon' }
  const team1 = { uuid: WS_1, orgUUID: ORG_A, type: 'Team', clusterName: 'root:t1' }
  const team2 = { uuid: WS_2, orgUUID: ORG_A, type: 'Team', clusterName: 'root:t2' }

  assert.equal(preferredWorkspace([provisioning, addon, team1, team2], WS_2)?.uuid, WS_2)
  assert.equal(preferredWorkspace([provisioning, addon, team1, team2], 'ws-p')?.uuid, WS_1)
  assert.equal(preferredWorkspace([provisioning, addon, team1, team2], null)?.uuid, WS_1)
  assert.equal(preferredWorkspace([provisioning, addon], null)?.uuid, WS_ADDON)
  assert.equal(preferredWorkspace([provisioning], null), null)
  assert.equal(preferredWorkspace([], null), null)
})

test('selectWorkspaceEntry never falls back to another workspace when explicit retryWorkspace is unavailable', () => {
  const provisioning = { uuid: WS_2, orgUUID: ORG_A, type: 'Team' }
  const ready = { uuid: WS_1, orgUUID: ORG_A, type: 'Team', clusterName: 'root:t1' }

  assert.equal(selectWorkspaceEntry([ready, provisioning], WS_1, null)?.uuid, WS_1)
  assert.equal(selectWorkspaceEntry([ready, provisioning], null, WS_1)?.uuid, WS_1)
  assert.equal(selectWorkspaceEntry([ready, provisioning], WS_1, WS_2), null)
  assert.equal(selectWorkspaceEntry([ready], WS_1, 'ws-deleted'), null)
})

test('landing auto-picks the first ready Team workspace when multiple exist and none is remembered', async () => {
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith('/organizations')) return json({ items: [orgObject(ORG_A)] })
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
    if (url.endsWith('/workspaces')) {
      return json({
        items: [
          wsObject(WS_ADDON, { type: 'Addon', clusterName: 'root:addon' }),
          wsObject(WS_1, { displayName: 'Production', type: 'Team', clusterName: 'root:t1' }),
          wsObject(WS_2, { displayName: 'Staging', type: 'Team', clusterName: 'root:t2' }),
        ],
      })
    }
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  await router.push('/')
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.orgID, ORG_A)
  assert.equal(router.currentRoute.value.params.workspaceID, WS_1)
  assert.equal(context.state, 'ready')
})

test('org switch to /:orgID/workspaces redirects directly to preferred workspace without committing chooser', async () => {
  const committed = []
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
    if (url.endsWith('/workspaces')) {
      return json({
        items: [
          wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }),
          wsObject(WS_2, { displayName: 'Staging', clusterName: 'root:t2' }),
        ],
      })
    }
    if (url.endsWith(`/workspaces/${WS_2}`)) return json(wsObject(WS_2, { displayName: 'Staging', clusterName: 'root:t2' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })
  rememberLandingScope(USER, { orgUUID: ORG_A, workspaceUUID: WS_2 })
  router.afterEach((to) => committed.push(to.name))

  await router.push(`/${ORG_A}/workspaces`)
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_2)
  assert.equal(committed.includes('workspace-chooser'), false)
  assert.equal(context.state, 'ready')
})

test('provisioning org polls inside guard under Preparing workspace label and lands straight on dashboard', async () => {
  let orgReads = 0
  const labels = []
  const committed = []
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      orgReads += 1
      return json(orgObject(ORG_A, { initialWorkspacePending: orgReads < 3 }))
    }
    if (url.endsWith('/workspaces')) {
      return json({
        items: orgReads < 3
          ? [wsObject(WS_1, { clusterName: '' })]
          : [wsObject(WS_1, { clusterName: 'root:ready' })],
      })
    }
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { clusterName: 'root:ready' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })
  const { watch } = await import('vue')
  const stop = watch(() => context.loadingLabel, (val) => { if (val) labels.push(val) }, { flush: 'sync' })
  router.afterEach((to) => committed.push(to.name))

  await router.push(`/${ORG_A}/workspaces?preparing=1`)
  stop()
  // 3 org polls in resolveOrganizationEntry (pending, pending, ready) + 1 authoritative dashboard resolve.
  assert.equal(orgReads, 4)
  assert.equal(labels.includes('Preparing workspace…'), true)
  assert.equal(committed.includes('workspace-chooser'), false)
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_1)
  assert.equal(context.state, 'ready')
})

test('provisioning poll cancels cleanly when navigating away', async () => {
  let orgReads = 0
  const { router } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      orgReads += 1
      return json(orgObject(ORG_A, { initialWorkspacePending: true }))
    }
    if (url.endsWith('/workspaces')) return json({ items: [] })
    if (url.endsWith('/organizations')) return json({ items: [orgObject(ORG_A)] })
    return new Response('', { status: 404 })
  }, { pollIntervalMs: 30, provisioningTimeoutMs: 5000 })

  const pending = router.push(`/${ORG_A}/workspaces?preparing=1`)
  await new Promise((resolve) => setTimeout(resolve, 15))
  await router.push('/organizations')
  await pending.catch(() => {})
  const readsAtCancel = orgReads
  await new Promise((resolve) => setTimeout(resolve, 90))
  assert.equal(router.currentRoute.value.name, 'organizations')
  assert.equal(orgReads, readsAtCancel)
})

test('provisioning timeout settles RouteContextState to pending and retry resumes into dashboard', async () => {
  let ready = false
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      return json(orgObject(ORG_A, { initialWorkspacePending: !ready }))
    }
    if (url.endsWith('/workspaces')) {
      return json({ items: ready ? [wsObject(WS_1, { clusterName: 'root:ready' })] : [] })
    }
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { clusterName: 'root:ready' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  }, { pollIntervalMs: 10, provisioningTimeoutMs: 25 })

  await router.push(`/${ORG_A}/workspaces?preparing=1`)
  assert.equal(router.currentRoute.value.name, 'workspace-chooser')
  assert.equal(context.state, 'pending')

  ready = true
  context.retry()
  for (let i = 0; i < 40 && router.currentRoute.value.name !== 'dashboard'; i++) {
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_1)
  assert.equal(context.state, 'ready')
})

test('genuinely empty org commits pre-hydrated workspace-chooser with ready context', async () => {
  const { router, context, tenant } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      return json(orgObject(ORG_A, { initialWorkspacePending: false }))
    }
    if (url.endsWith('/workspaces')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  await router.push(`/${ORG_A}/workspaces`)
  assert.equal(router.currentRoute.value.name, 'workspace-chooser')
  assert.equal(context.state, 'ready')
  assert.equal(tenant.activeOrg?.uuid, ORG_A)
  assert.equal(tenant.workspaceLoadStateByOrg[ORG_A], 'ready')
  assert.deepEqual(tenant.workspacesByOrg[ORG_A], [])
})

test('org 403 settles unavailable and 500 settles error with working retry', async () => {
  let orgStatus = 403
  const forbidden = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) return new Response('', { status: orgStatus })
    if (url.endsWith('/workspaces')) return json({ items: [wsObject(WS_1, { clusterName: 'root:ready' })] })
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { clusterName: 'root:ready' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })
  await forbidden.router.push(`/${ORG_A}/workspaces`)
  assert.equal(forbidden.context.state, 'unavailable')

  let serverError = true
  const failing = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      return serverError ? new Response('', { status: 500 }) : json(orgObject(ORG_A))
    }
    if (url.endsWith('/workspaces')) return json({ items: [wsObject(WS_1, { clusterName: 'root:ready' })] })
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { clusterName: 'root:ready' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })
  await failing.router.push(`/${ORG_A}/workspaces`)
  assert.equal(failing.context.state, 'error')

  serverError = false
  failing.context.retry()
  for (let i = 0; i < 40 && failing.router.currentRoute.value.name !== 'dashboard'; i++) {
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
  assert.equal(failing.router.currentRoute.value.name, 'dashboard')
  assert.equal(failing.context.state, 'ready')
})

test('org entry honors history.state.retryWorkspace and clears it from history state', async () => {
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
    if (url.endsWith('/workspaces')) {
      return json({
        items: [
          wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }),
          wsObject(WS_2, { displayName: 'Staging', clusterName: 'root:t2' }),
        ],
      })
    }
    if (url.endsWith(`/workspaces/${WS_2}`)) return json(wsObject(WS_2, { displayName: 'Staging', clusterName: 'root:t2' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  const clearedStates = []
  const origReplace = router.options.history.replace.bind(router.options.history)
  router.options.history.replace = (to, data) => {
    clearedStates.push({ to, data })
    return origReplace(to, data)
  }
  router.options.history.replace(`/${ORG_A}/workspaces`, { retryWorkspace: WS_2 })
  await router.push(`/${ORG_A}/workspaces`)
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_2)
  assert.equal(clearedStates.some(entry => entry.to === `/${ORG_A}/workspaces` && entry.data?.retryWorkspace === null), true)
  assert.equal(router.options.history.state.retryWorkspace ?? null, null)
  assert.equal(context.state, 'ready')
})

test('org entry commits pre-hydrated chooser instead of falling back when retryWorkspace is deleted or provisioning', async () => {
  for (const scenario of [
    { label: 'deleted', target: 'ws-deleted', rows: [wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' })] },
    {
      label: 'provisioning',
      target: WS_2,
      rows: [
        wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }),
        wsObject(WS_2, { displayName: 'Staging', clusterName: '' }),
      ],
    },
  ]) {
    const { router, context, tenant } = setupPortal(async (url) => {
      if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
      if (url.endsWith('/workspaces')) return json({ items: scenario.rows })
      if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }))
      if (url.endsWith('/addons')) return json({ items: [] })
      return new Response('', { status: 404 })
    })

    const clearedStates = []
    const origReplace = router.options.history.replace.bind(router.options.history)
    router.options.history.replace = (to, data) => {
      clearedStates.push({ to, data })
      return origReplace(to, data)
    }
    router.options.history.replace(`/${ORG_A}/workspaces`, { retryWorkspace: scenario.target })
    await router.push(`/${ORG_A}/workspaces`)
    assert.equal(router.currentRoute.value.name, 'workspace-chooser', scenario.label)
    assert.equal(context.state, 'ready', scenario.label)
    assert.equal(tenant.workspaceLoadStateByOrg[ORG_A], 'ready', scenario.label)
    assert.equal(tenant.workspacesByOrg[ORG_A].length, scenario.rows.length, scenario.label)
    assert.equal(clearedStates.some(entry => entry.to === `/${ORG_A}/workspaces` && entry.data?.retryWorkspace === null), true, scenario.label)
  }
})

test('navigating to /:orgID/workspaces while already on its target dashboard releases gate cleanly', async () => {
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
    if (url.endsWith('/workspaces')) {
      return json({ items: [wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' })] })
    }
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  await router.push(`/${ORG_A}/${WS_1}`)
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(context.state, 'ready')

  await router.push(`/${ORG_A}/workspaces`)
  for (let i = 0; i < 40 && context.state !== 'ready'; i++) {
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_1)
  assert.equal(context.state, 'ready')
})

test('navigating away cancels a long provisioning poll timer immediately', async () => {
  const { router } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A, { initialWorkspacePending: true }))
    if (url.endsWith('/workspaces')) return json({ items: [] })
    if (url.endsWith('/organizations')) return json({ items: [orgObject(ORG_A)] })
    return new Response('', { status: 404 })
  }, { pollIntervalMs: 60_000, provisioningTimeoutMs: 120_000 })

  const started = Date.now()
  const pending = router.push(`/${ORG_A}/workspaces?preparing=1`)
  await new Promise((resolve) => setTimeout(resolve, 20))
  await router.push('/organizations')
  await pending.catch(() => {})
  const elapsed = Date.now() - started
  assert.ok(elapsed < 1000, `expected immediate cancellation, took ${elapsed}ms`)
  assert.equal(router.currentRoute.value.name, 'organizations')
})

test('retry is a no-op after sign-out and persists landing scope on empty org recovery', async () => {
  let orgReads = 0
  let failOrg = true
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      orgReads += 1
      return failOrg ? new Response('', { status: 500 }) : json(orgObject(ORG_A, { initialWorkspacePending: false }))
    }
    if (url.endsWith('/workspaces')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  await router.push(`/${ORG_A}/workspaces`)
  assert.equal(context.state, 'error')
  const readsBeforeSignOut = orgReads
  useAuthStore().logout()
  context.retry()
  await new Promise((resolve) => setTimeout(resolve, 20))
  assert.equal(orgReads, readsBeforeSignOut)

  // Now recover a fresh session into a genuinely empty org and confirm landing scope is saved.
  const recovery = setupPortal(async (url) => {
    if (url.endsWith(`/organizations/${ORG_A}`)) {
      return failOrg ? new Response('', { status: 500 }) : json(orgObject(ORG_A, { initialWorkspacePending: false }))
    }
    if (url.endsWith('/workspaces')) return json({ items: [] })
    return new Response('', { status: 404 })
  })
  await recovery.router.push(`/${ORG_A}/workspaces`)
  assert.equal(recovery.context.state, 'error')
  failOrg = false
  recovery.context.retry()
  for (let i = 0; i < 40 && recovery.context.state !== 'ready'; i++) {
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
  assert.equal(recovery.context.state, 'ready')
  assert.deepEqual(readLandingScope(USER), { orgUUID: ORG_A, workspaceUUID: null })
})

test('router.push from /organizations to /:orgID/workspaces resolves without NavigationFailure', async () => {
  const { router, context } = setupPortal(async (url) => {
    if (url.endsWith('/organizations')) return json({ items: [orgObject(ORG_A)] })
    if (url.endsWith(`/organizations/${ORG_A}`)) return json(orgObject(ORG_A))
    if (url.endsWith('/workspaces')) {
      return json({ items: [wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' })] })
    }
    if (url.endsWith(`/workspaces/${WS_1}`)) return json(wsObject(WS_1, { displayName: 'Production', clusterName: 'root:t1' }))
    if (url.endsWith('/addons')) return json({ items: [] })
    return new Response('', { status: 404 })
  })

  await router.push('/organizations')
  const failure = await router.push(`/${ORG_A}/workspaces`)
  assert.equal(failure, undefined)
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.params.workspaceID, WS_1)
  assert.equal(context.state, 'ready')
})
