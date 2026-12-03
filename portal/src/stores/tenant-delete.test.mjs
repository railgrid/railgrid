import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-tenant-delete'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { useTenantStore } = await vite.ssrLoadModule('/src/stores/tenant.ts')
test.after(() => vite.close())

function installStorage() {
  const values = new Map()
  globalThis.localStorage = {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
    clear: () => values.clear(),
  }
}

function response(status, body = '') {
  return new Response(body, {
    status,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
  })
}

const API = 'apis/tenants.railgrid.ai/v1alpha1'
// A delete answers 200 with a Status object, not an empty 204.
const deleted = () => response(200, JSON.stringify({ kind: 'Status', apiVersion: 'v1', status: 'Success' }))

function assertNoTenantHeaders(init) {
  const headers = new Headers(init.headers)
  assert.equal(headers.get('X-Railgrid-Org'), null)
  assert.equal(headers.get('X-Railgrid-Workspace'), null)
}

// The objects the hub serves for the store's rows.
function workspaceObject(row) {
  return {
    kind: 'Workspace',
    metadata: { name: row.uuid, annotations: { 'tenants.railgrid.ai/role': row.role } },
    spec: { displayName: row.displayName },
    status: { phase: 'Ready', clusterName: row.clusterName },
  }
}

function organizationObject(row) {
  return {
    kind: 'Organization',
    metadata: { name: row.uuid, annotations: { 'tenants.railgrid.ai/role': row.role } },
    spec: { displayName: row.displayName, personal: row.personal },
  }
}

function workspace(uuid) {
  return { uuid, orgUUID: 'org-a', displayName: uuid, clusterName: `cluster-${uuid}`, role: 'admin' }
}

const organization = { uuid: 'org-a', displayName: 'Organization A', personal: false, role: 'admin' }

function initializeStore() {
  installStorage()
  setActivePinia(createPinia())
  const store = useTenantStore()
  store.activateRouteContext(organization, workspace('ws-a'))
  store.workspacesByOrg = { 'org-a': [workspace('ws-a'), workspace('ws-b')] }
  return store
}

test('deleteWorkspace sends one plain DELETE, drops the row and keeps it out of a lagging list', async () => {
  const store = initializeStore()
  const realFetch = globalThis.fetch
  const requests = []
  globalThis.fetch = async (input, init = {}) => {
    requests.push({ url: String(input), init })
    if (init.method === 'DELETE') return deleted()
    // The list raced the delete and still carries the deleted workspace.
    return response(200, JSON.stringify({ kind: 'WorkspaceList', items: [workspace('ws-a'), workspace('ws-b')].map(workspaceObject) }))
  }

  try {
    assert.equal(await store.deleteWorkspace('org-a', 'ws-a'), true)
    assert.equal(requests[0].url, `/services/tenancy/clusters/org-a/${API}/workspaces/ws-a`)
    assert.equal(requests[0].init.method, 'DELETE')
    assert.equal(requests[1].url, `/services/tenancy/clusters/org-a/${API}/workspaces`)
    requests.forEach(({ init }) => assertNoTenantHeaders(init))
    assert.equal(requests.length, 2)
    assert.deepEqual(store.workspacesByOrg['org-a'].map((row) => row.uuid), ['ws-b'])
    assert.equal(store.activeWorkspace, null, 'the deleted workspace is no longer an operating target')
  } finally {
    globalThis.fetch = realFetch
  }
})

test('deleteWorkspace reports the hub message on rejection and leaves the row untouched', async () => {
  const store = initializeStore()
  const realFetch = globalThis.fetch
  globalThis.fetch = async () => response(403, JSON.stringify({ kind: 'Status', status: 'Failure', reason: 'Forbidden', code: 403, message: 'Workspace admin access is required.' }))

  try {
    assert.equal(await store.deleteWorkspace('org-a', 'ws-a'), false)
    assert.equal(store.error, 'failed to delete workspace: Workspace admin access is required.')
    assert.deepEqual(store.workspacesByOrg['org-a'].map((row) => row.uuid), ['ws-a', 'ws-b'])
  } finally {
    globalThis.fetch = realFetch
  }
})

test('deleteOrg sends DELETE, removes the organization and refetches the list', async () => {
  const store = initializeStore()
  const realFetch = globalThis.fetch
  const requests = []
  globalThis.fetch = async (input, init = {}) => {
    assertNoTenantHeaders(init)
    requests.push({ url: String(input), method: init.method ?? 'GET' })
    if (init.method === 'DELETE') return deleted()
    return response(200, JSON.stringify({ kind: 'OrganizationList', items: [organizationObject({ ...organization, uuid: 'org-b' })] }))
  }

  try {
    assert.equal(await store.deleteOrg('org-a'), true)
    assert.deepEqual(requests, [
      { url: `/services/tenancy/${API}/organizations/org-a`, method: 'DELETE' },
      { url: `/services/tenancy/${API}/organizations`, method: 'GET' },
    ])
    assert.deepEqual(store.orgs.map((org) => org.uuid), ['org-b'])
    assert.equal(store.activeOrg, null)
  } finally {
    globalThis.fetch = realFetch
  }
})

test('deleteOrg reports the hub refusal for a personal organization and keeps it listed', async () => {
  const store = initializeStore()
  const realFetch = globalThis.fetch
  globalThis.fetch = async () => response(400, JSON.stringify({ kind: 'Status', status: 'Failure', reason: 'BadRequest', code: 400, message: 'personal organizations cannot be deleted' }))

  try {
    assert.equal(await store.deleteOrg('org-a'), false)
    assert.equal(store.error, 'failed to delete org: personal organizations cannot be deleted')
    assert.deepEqual(store.orgs.map((org) => org.uuid), ['org-a'])
  } finally {
    globalThis.fetch = realFetch
  }
})
