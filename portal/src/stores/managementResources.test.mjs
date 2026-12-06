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

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-management-resources-store'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { useManagementResourcesStore } = await vite.ssrLoadModule('/src/stores/managementResources.ts')
const { useAuthStore } = await vite.ssrLoadModule('/src/stores/auth.ts')
test.after(() => vite.close())

const ORGS = '/services/management/apis/tenants.railgrid.ai/v1alpha1/organizations'
const USERS = '/services/management/apis/tenants.railgrid.ai/v1alpha1/users'
const ADDONS = '/services/management/apis/extensions.railgrid.ai/v1alpha1/addons'
const workspacesOf = org => `/services/management/clusters/${org}/apis/tenants.railgrid.ai/v1alpha1/workspaces`

function signIn(email = 'alice@example.test') {
  values.clear()
  values.set('railgrid-auth', JSON.stringify({ idToken: 'bearer-1', expiresAt: 0, email, userId: email, clusterName: '' }))
  setActivePinia(createPinia())
  return { auth: useAuthStore(), store: useManagementResourcesStore() }
}

function list(kind, items) {
  return new Response(JSON.stringify({ kind, items }), { status: 200 })
}

// hub answers by URL from a table of handlers and records every call.
function hub(routes) {
  const calls = []
  globalThis.fetch = async (url, init) => {
    calls.push({ url: String(url), authorization: new Headers(init?.headers).get('Authorization') })
    const handler = routes[String(url)]
    if (!handler) return new Response('', { status: 404 })
    return handler()
  }
  return calls
}

function deferred() {
  let resolve
  const promise = new Promise(done => { resolve = done })
  return { promise, resolve }
}

test('each list loads with the bearer into rows and marks itself loaded', async () => {
  const { store } = signIn()
  const calls = hub({
    [ORGS]: () => list('OrganizationList', [{ metadata: { name: 'org-a' }, spec: { displayName: 'Acme' } }]),
    [USERS]: () => list('UserList', [{ metadata: { name: 'user-a' }, spec: { email: 'a@example.test' } }]),
    [ADDONS]: () => list('AddonList', [{ metadata: { name: 'reports', annotations: { 'management.railgrid.ai/organization': 'org-a' } } }]),
  })
  assert.equal(store.organizations.loaded, false)
  const pending = store.loadOrganizations()
  assert.equal(store.organizations.loading, true)
  await Promise.all([pending, store.loadUsers(), store.loadAddons()])
  assert.deepEqual(calls.map(c => c.url).sort(), [ADDONS, ORGS, USERS].sort())
  assert.ok(calls.every(c => c.authorization === 'Bearer bearer-1'))
  for (const section of [store.organizations, store.users, store.addons]) {
    assert.equal(section.loaded, true)
    assert.equal(section.loading, false)
    assert.equal(section.error, null)
    assert.equal(section.rows.length, 1)
  }
  assert.equal(store.organizationNames.get('org-a'), 'Acme')
  assert.equal(store.addons.rows[0].key, 'org-a//reports')
})

test('a failed read keeps the last rows and reports the hub\'s reason', async () => {
  const { store } = signIn()
  let fail = false
  hub({
    [USERS]: () => fail
      ? new Response(JSON.stringify({ kind: 'Status', message: 'storage unavailable' }), { status: 503 })
      : list('UserList', [{ metadata: { name: 'user-a' } }]),
  })
  await store.loadUsers()
  fail = true
  await store.loadUsers()
  assert.equal(store.users.error, 'storage unavailable')
  assert.equal(store.users.loaded, true, 'still loaded: the rows shown are the last good ones')
  assert.equal(store.users.rows.length, 1)
  assert.equal(store.users.loading, false)

  const fresh = signIn()
  hub({})
  globalThis.fetch = async () => { throw new TypeError('network down') }
  await fresh.store.loadAddons()
  assert.match(fresh.store.addons.error, /Could not reach the hub/)
  assert.equal(fresh.store.addons.loaded, false)

  const forbidden = signIn()
  hub({ [ORGS]: () => new Response('', { status: 403 }) })
  await forbidden.store.loadOrganizations()
  assert.match(forbidden.store.organizations.error, /Only platform managers/)
})

test('an older response cannot overwrite a newer one', async () => {
  const { store } = signIn()
  const first = deferred()
  let call = 0
  globalThis.fetch = async () => {
    call++
    if (call === 1) { await first.promise; return list('OrganizationList', [{ metadata: { name: 'old' } }]) }
    return list('OrganizationList', [{ metadata: { name: 'new' } }])
  }
  const stale = store.loadOrganizations()
  await new Promise(resolve => setTimeout(resolve, 0))
  await store.loadOrganizations()
  assert.deepEqual(store.organizations.rows.map(r => r.uuid), ['new'])
  first.resolve()
  await stale
  assert.deepEqual(store.organizations.rows.map(r => r.uuid), ['new'], 'the superseded answer is dropped')
  assert.equal(store.organizations.loading, false)
})

test('logout and an account change forget every list, and a stale answer cannot restore it', async () => {
  const { auth, store } = signIn()
  hub({ [ORGS]: () => list('OrganizationList', [{ metadata: { name: 'org-a' } }]), [workspacesOf('org-a')]: () => list('WorkspaceList', [{ metadata: { name: 'ws' } }]) })
  await store.loadOrganizations()
  await store.loadWorkspaces('org-a')
  auth.logout()
  assert.equal(store.organizations.loaded, false, 'cleared synchronously')
  assert.deepEqual(store.organizations.rows, [])
  assert.deepEqual(Object.keys(store.workspaces), [])

  const next = signIn('bob@example.test')
  const answer = deferred()
  globalThis.fetch = async () => { await answer.promise; return list('UserList', [{ metadata: { name: 'bob-sees-this' } }]) }
  const pending = next.store.loadUsers()
  await new Promise(resolve => setTimeout(resolve, 0))
  next.auth.user = { email: 'carol@example.test', userId: 'carol' }
  answer.resolve()
  await pending
  assert.deepEqual(next.store.users.rows, [])
  assert.equal(next.store.users.loaded, false)
  assert.equal(next.store.users.loading, false)
})

test('workspaces load per organization, once, unless forced', async () => {
  const { store } = signIn()
  const calls = hub({
    [workspacesOf('org-a')]: () => list('WorkspaceList', [{ metadata: { name: 'ws-1' }, spec: { displayName: 'default', type: 'Team' }, status: { phase: 'Ready' } }]),
    [workspacesOf('org-b')]: () => new Response('', { status: 500 }),
  })
  assert.equal(store.workspaces['org-a'], undefined, 'nothing is read until asked')
  await Promise.all([store.loadWorkspaces('org-a'), store.loadWorkspaces('org-a')])
  await store.loadWorkspaces('org-a')
  assert.equal(calls.length, 1, 'concurrent and later callers share the first read')
  assert.deepEqual(store.workspaces['org-a'].rows.map(w => [w.uuid, w.orgUUID, w.phase]), [['ws-1', 'org-a', 'Ready']])
  await store.loadWorkspaces('org-a', { force: true })
  assert.equal(calls.length, 2)

  await store.loadWorkspaces('org-b')
  assert.equal(store.workspaces['org-b'].error, 'Failed to load workspaces (HTTP 500).')
  await store.loadWorkspaces('org-b')
  assert.equal(calls.length, 4, 'a failed read is tried again the next time it is shown')
})

test('ensureOrganizations reads once and never retries a failure on its own', async () => {
  const { store } = signIn()
  const calls = hub({ [ORGS]: () => new Response('', { status: 500 }) })
  await store.ensureOrganizations()
  await store.ensureOrganizations()
  assert.equal(calls.length, 1)
  assert.ok(store.organizations.error)
})
