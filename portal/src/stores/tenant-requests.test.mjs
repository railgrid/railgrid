import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'

// The request each tenant store action sends to the tenancy resource API:
// method, URL (which carries the scope), content type and body.
const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-tenant-requests'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { useTenantStore } = await vite.ssrLoadModule('/src/stores/tenant.ts')
test.after(() => vite.close())

const ROOT = '/services/tenancy'
const G = 'apis/tenants.railgrid.ai/v1alpha1'
const API_VERSION = 'tenants.railgrid.ai/v1alpha1'

function json(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

const success = () => json(200, { kind: 'Status', apiVersion: 'v1', status: 'Success' })

function organizationObject(name, annotations = { 'tenants.railgrid.ai/role': 'admin' }) {
  return { apiVersion: API_VERSION, kind: 'Organization', metadata: { name, annotations }, spec: { displayName: 'Acme', personal: false } }
}

// Runs one store action against a scripted hub and returns what it sent.
async function record(reply, run) {
  const values = new Map()
  globalThis.localStorage = {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  }
  setActivePinia(createPinia())
  const store = useTenantStore()
  store.activateRouteContext({ uuid: 'org-a', displayName: 'Acme', personal: false, role: 'admin' }, null)
  const requests = []
  const realFetch = globalThis.fetch
  globalThis.fetch = async (input, init = {}) => {
    const headers = new Headers(init.headers)
    const request = {
      method: init.method ?? 'GET',
      url: String(input),
      contentType: headers.get('Content-Type'),
      body: init.body ? JSON.parse(init.body) : undefined,
    }
    assert.equal(headers.get('X-Railgrid-Org'), null, 'scope is never a header')
    assert.equal(headers.get('X-Railgrid-Workspace'), null, 'scope is never a header')
    requests.push(request)
    return reply(request)
  }
  try {
    return { result: await run(store), requests, store }
  } finally {
    globalThis.fetch = realFetch
  }
}

test('createOrg posts an unnamed Organization with the request ID annotation and returns its row', async () => {
  const { result, requests } = await record(
    (request) => request.method === 'POST'
      ? json(201, organizationObject('org-new', { 'tenants.railgrid.ai/role': 'admin', 'tenants.railgrid.ai/initial-workspace-pending': 'true' }))
      : json(200, { kind: 'OrganizationList', items: [organizationObject('org-a'), organizationObject('org-new')] }),
    (store) => store.createOrg('Acme', '01939f6e-0000-7000-8000-000000000000'),
  )
  assert.deepEqual(requests[0], {
    method: 'POST',
    url: `${ROOT}/${G}/organizations`,
    contentType: 'application/json',
    body: {
      apiVersion: API_VERSION,
      kind: 'Organization',
      metadata: { annotations: { 'tenants.railgrid.ai/request-id': '01939f6e-0000-7000-8000-000000000000' } },
      spec: { displayName: 'Acme' },
    },
  })
  assert.deepEqual(requests.slice(1).map(({ method, url }) => ({ method, url })), [{ method: 'GET', url: `${ROOT}/${G}/organizations` }])
  assert.equal(result.uuid, 'org-new')
  assert.equal(result.role, 'admin')
  assert.equal(result.initialWorkspacePending, true)
})

test('createOrg shows the hub sentence when the organization cap refuses it', async () => {
  const { result, store } = await record(
    () => json(409, { kind: 'Status', status: 'Failure', reason: 'QuotaExceeded', code: 409, message: 'You have reached the limit of 3 organizations.' }),
    (store) => store.createOrg('Acme'),
  )
  assert.equal(result, null)
  assert.equal(store.error, 'You have reached the limit of 3 organizations.')
})

test('createWorkspace posts a Workspace in the organization scope and maps the reply', async () => {
  const workspace = {
    apiVersion: API_VERSION, kind: 'Workspace',
    metadata: { name: 'ws-new', annotations: { 'tenants.railgrid.ai/role': 'admin' } },
    spec: { displayName: 'staging' }, status: { phase: 'Ready', clusterName: 'cluster-new' },
  }
  const { result, requests, store } = await record(
    (request) => request.method === 'POST' ? json(201, workspace) : json(200, { kind: 'WorkspaceList', items: [workspace] }),
    (store) => store.createWorkspace('org-a', 'staging', { selectCreated: false }),
  )
  assert.deepEqual(requests[0], {
    method: 'POST',
    url: `${ROOT}/clusters/org-a/${G}/workspaces`,
    contentType: 'application/json',
    body: { apiVersion: API_VERSION, kind: 'Workspace', metadata: {}, spec: { displayName: 'staging' } },
  })
  const row = { uuid: 'ws-new', orgUUID: 'org-a', displayName: 'staging', type: 'Team', clusterName: 'cluster-new', role: 'admin' }
  assert.deepEqual(result, row)
  assert.deepEqual(store.workspacesByOrg['org-a'], [row])
})

test('a listed workspace that is still provisioning is not an operating target', async () => {
  const { store } = await record(
    () => json(200, { kind: 'WorkspaceList', items: [{ kind: 'Workspace', metadata: { name: 'ws-a' }, spec: { displayName: 'staging' }, status: { phase: 'Provisioning' } }] }),
    (store) => store.fetchWorkspaces('org-a'),
  )
  assert.deepEqual(store.workspacesByOrg['org-a'].map((row) => [row.uuid, row.orgUUID, row.clusterName]), [['ws-a', 'org-a', undefined]])
})

test('renames are merge patches of spec.displayName', async () => {
  const organization = await record(
    (request) => request.method === 'PATCH' ? json(200, organizationObject('org-a')) : json(200, { kind: 'OrganizationList', items: [organizationObject('org-a')] }),
    (store) => store.patchOrgDisplayName('org-a', 'Renamed'),
  )
  assert.equal(organization.result, true)
  assert.deepEqual(organization.requests[0], {
    method: 'PATCH',
    url: `${ROOT}/${G}/organizations/org-a`,
    contentType: 'application/merge-patch+json',
    body: { spec: { displayName: 'Renamed' } },
  })

  const workspace = await record(
    (request) => request.method === 'PATCH' ? json(200, {}) : json(200, { kind: 'WorkspaceList', items: [] }),
    (store) => store.patchWorkspaceDisplayName('org-a', 'ws-a', 'Renamed'),
  )
  assert.equal(workspace.result, true)
  assert.deepEqual(workspace.requests[0], {
    method: 'PATCH',
    url: `${ROOT}/clusters/org-a/${G}/workspaces/ws-a`,
    contentType: 'application/merge-patch+json',
    body: { spec: { displayName: 'Renamed' } },
  })
})

test('member lists map Membership objects in the scope that was called', async () => {
  const items = [
    { kind: 'Membership', metadata: { name: 'user-abc' }, spec: { user: 'user-abc', scope: 'org', role: 'admin' }, status: { email: 'a@b.c', displayName: 'Alice', rbacIdentity: 'railgrid:a@b.c' } },
    { kind: 'Membership', metadata: { name: 'user-pending' }, spec: { user: 'user-pending', scope: 'org', role: 'member' } },
  ]
  const organization = await record(() => json(200, { kind: 'MembershipList', items }), (store) => store.listOrgMembers('org-a'))
  assert.deepEqual(organization.requests.map(({ method, url }) => ({ method, url })), [{ method: 'GET', url: `${ROOT}/clusters/org-a/${G}/memberships` }])
  assert.deepEqual(organization.result, [
    { user: 'user-abc', role: 'admin', email: 'a@b.c', userDisplayName: 'Alice', rbacIdentity: 'railgrid:a@b.c', orgUUID: 'org-a', workspaceUUID: undefined },
    { user: 'user-pending', role: 'member', email: undefined, userDisplayName: undefined, rbacIdentity: undefined, orgUUID: 'org-a', workspaceUUID: undefined },
  ])

  const workspace = await record(() => json(200, { kind: 'MembershipList', items }), (store) => store.listWorkspaceMembers('org-a', 'ws-a'))
  assert.deepEqual(workspace.requests.map(({ method, url }) => ({ method, url })), [{ method: 'GET', url: `${ROOT}/clusters/org-a:ws-a/${G}/memberships` }])
  assert.deepEqual(workspace.result.map((row) => [row.user, row.orgUUID, row.workspaceUUID]), [['user-abc', 'org-a', 'ws-a'], ['user-pending', 'org-a', 'ws-a']])
})

test('adding a member posts a Membership to the organization or workspace scope', async () => {
  const body = { apiVersion: API_VERSION, kind: 'Membership', metadata: {}, spec: { user: 'a@b.c', role: 'member' } }
  const organization = await record(
    () => json(201, { metadata: { name: 'user-abc' }, spec: { user: 'user-abc', role: 'member' }, status: { email: 'a@b.c' } }),
    (store) => store.addOrgMember('org-a', 'a@b.c', 'member'),
  )
  assert.equal(organization.result?.user, 'user-abc')
  assert.equal(organization.result?.pending, undefined)
  assert.deepEqual(organization.requests, [{ method: 'POST', url: `${ROOT}/clusters/org-a/${G}/memberships`, contentType: 'application/json', body }])

  const inviteBody = { apiVersion: API_VERSION, kind: 'Membership', metadata: { annotations: { 'tenants.railgrid.ai/invite': 'true' } }, spec: { user: 'new@b.c', role: 'member' } }
  const invited = await record(
    () => json(201, { metadata: { name: 'invited-abc', labels: { 'tenants.railgrid.ai/invited': 'true' } }, spec: { user: 'invited-abc', role: 'member' }, status: { email: 'new@b.c' } }),
    (store) => store.addOrgMember('org-a', 'new@b.c', 'member', { invite: true }),
  )
  assert.equal(invited.result?.user, 'invited-abc')
  assert.equal(invited.result?.pending, true)
  assert.deepEqual(invited.requests, [{ method: 'POST', url: `${ROOT}/clusters/org-a/${G}/memberships`, contentType: 'application/json', body: inviteBody }])

  const workspace = await record(
    () => json(201, { metadata: { name: 'user-abc' }, spec: { user: 'user-abc', role: 'member' }, status: { email: 'a@b.c' } }),
    (store) => store.addWorkspaceMember('org-a', 'ws-a', 'a@b.c', 'member'),
  )
  assert.equal(workspace.result?.user, 'user-abc')
  assert.equal(workspace.result?.workspaceUUID, 'ws-a')
  assert.deepEqual(workspace.requests, [{ method: 'POST', url: `${ROOT}/clusters/org-a:ws-a/${G}/memberships`, contentType: 'application/json', body }])
})

test('a refused add shows the hub sentence', async () => {
  const { result, store } = await record(
    () => json(404, { kind: 'Status', status: 'Failure', reason: 'NotFound', code: 404, message: 'No account matches nobody@example.test.' }),
    (store) => store.addOrgMember('org-a', 'nobody@example.test', 'member'),
  )
  assert.equal(result, null)
  assert.equal(store.error, 'failed to add member: No account matches nobody@example.test.')
  assert.equal(store.lastPlanLimitMeter, '')
})

test('a member plan limit records lastPlanLimitMeter and resets on clearError or retry', async () => {
  const message = 'this organization is on the free plan and has reached its limit of 3 members; remove a member, or upgrade the organization to a larger plan'
  const quotaStatus = () => json(409, {
    kind: 'Status',
    status: 'Failure',
    reason: 'QuotaExceeded',
    code: 409,
    message,
    details: { kind: 'members' },
  })
  const orgCall = await record(quotaStatus, (store) => store.addOrgMember('org-a', 'd@e.f', 'member'))
  assert.equal(orgCall.result, null)
  assert.equal(orgCall.store.error, message)
  assert.equal(orgCall.store.lastPlanLimitMeter, 'members')
  orgCall.store.clearError()
  assert.equal(orgCall.store.lastPlanLimitMeter, '')

  const wsCall = await record(quotaStatus, (store) => store.addWorkspaceMember('org-a', 'ws-a', 'd@e.f', 'member'))
  assert.equal(wsCall.result, null)
  assert.equal(wsCall.store.error, message)
  assert.equal(wsCall.store.lastPlanLimitMeter, 'members')

  const stale = await record(quotaStatus, async (store) => {
    store.orgUUID = 'org-b'
    return store.addOrgMember('org-a', 'd@e.f', 'member')
  })
  assert.equal(stale.result, null)
  assert.equal(stale.store.error, null)
  assert.equal(stale.store.lastPlanLimitMeter, '')

  const retry = await record(() => json(201, {}), async (store) => {
    await store.addOrgMember('org-a', 'd@e.f', 'member')
    return store.lastPlanLimitMeter
  })
  assert.equal(retry.result, '')
})

test('role changes are merge patches of spec.role on the member', async () => {
  const organization = await record(() => json(200, {}), (store) => store.patchOrgMemberRole('org-a', 'user-abc', 'admin'))
  assert.equal(organization.result, true)
  assert.deepEqual(organization.requests, [{
    method: 'PATCH', url: `${ROOT}/clusters/org-a/${G}/memberships/user-abc`,
    contentType: 'application/merge-patch+json', body: { spec: { role: 'admin' } },
  }])

  const workspace = await record(() => json(200, {}), (store) => store.patchWorkspaceMemberRole('org-a', 'ws-a', 'user-abc', 'member'))
  assert.equal(workspace.result, true)
  assert.deepEqual(workspace.requests, [{
    method: 'PATCH', url: `${ROOT}/clusters/org-a:ws-a/${G}/memberships/user-abc`,
    contentType: 'application/merge-patch+json', body: { spec: { role: 'member' } },
  }])
})

test('removals delete the member by name, with no query, and accept a Status body', async () => {
  const organization = await record(success, (store) => store.removeOrgMember('org-a', 'user-abc'))
  assert.equal(organization.result, true)
  assert.deepEqual(organization.requests, [{
    method: 'DELETE', url: `${ROOT}/clusters/org-a/${G}/memberships/user-abc`, contentType: null, body: undefined,
  }])

  const workspace = await record(success, (store) => store.removeWorkspaceMember('org-a', 'ws-a', 'user-abc'))
  assert.equal(workspace.result, true)
  assert.deepEqual(workspace.requests, [{
    method: 'DELETE', url: `${ROOT}/clusters/org-a:ws-a/${G}/memberships/user-abc`, contentType: null, body: undefined,
  }])
})

test('mintOrgInviteLink and mintWorkspaceInviteLink POST to /invite and surface 429 cooldown cleanly', async () => {
  const minted = { joinUrl: 'https://console.example/join/tok123', expiresAt: '2027-01-07T00:00:00Z', emailQueued: true }
  const okOrg = await record(() => json(200, minted), (store) =>
    store.mintOrgInviteLink('org-a', 'invited-1234', { notify: true, workspace: 'ws-1' }))
  assert.deepEqual(okOrg.result, minted)
  assert.deepEqual(okOrg.requests, [{
    method: 'POST',
    url: `${ROOT}/clusters/org-a/${G}/memberships/invited-1234/invite`,
    contentType: 'application/json',
    body: { notify: true, workspace: 'ws-1' },
  }])

  const rateLimited = await record(() => json(429, { message: 'too fast' }), (store) =>
    store.mintWorkspaceInviteLink('org-a', 'ws-a', 'invited-1234', { resend: true }))
  assert.equal(rateLimited.result, null)
  assert.equal(rateLimited.store.error, 'Please wait a minute before resending this invite.')
})
