import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'tenancyApi.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'TENANCY_API', outputText)(mod, mod.exports, '/services/tenancy')
const api = mod.exports

const G = 'apis/tenants.railgrid.ai/v1alpha1'

function json(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

test('scope is part of the path: none, organization, and organization:workspace', () => {
  assert.equal(api.organizationsURL(), `/services/tenancy/${G}/organizations`)
  assert.equal(api.organizationsURL('org-a'), `/services/tenancy/${G}/organizations/org-a`)
  assert.equal(api.workspacesURL('org-a'), `/services/tenancy/clusters/org-a/${G}/workspaces`)
  assert.equal(api.workspacesURL('org-a', 'ws-a'), `/services/tenancy/clusters/org-a/${G}/workspaces/ws-a`)
  assert.equal(api.membershipsURL('org-a'), `/services/tenancy/clusters/org-a/${G}/memberships`)
  assert.equal(api.membershipsURL('org-a', undefined, 'user-abc'), `/services/tenancy/clusters/org-a/${G}/memberships/user-abc`)
  assert.equal(api.membershipsURL('org-a', 'ws-a'), `/services/tenancy/clusters/org-a:ws-a/${G}/memberships`)
  assert.equal(api.membershipsURL('org-a', 'ws-a', 'user-abc'), `/services/tenancy/clusters/org-a:ws-a/${G}/memberships/user-abc`)
  assert.equal(api.workspaceDirectoryURL('cluster-1'), `/services/tenancy/${G}/workspaces/cluster-1/directory`)
  assert.equal(api.workspaceDirectoryURL('a/b?c'), `/services/tenancy/${G}/workspaces/a%2Fb%3Fc/directory`)
  assert.equal(api.selfURL(), `/services/tenancy/${G}/users/me`)
})

test('names and search text are escaped into one path segment or query value', () => {
  assert.equal(api.membershipsURL('org-a', undefined, 'a/b?c'), `/services/tenancy/clusters/org-a/${G}/memberships/a%2Fb%3Fc`)
  assert.equal(api.userSearchURL('alice@example.test'), `/services/tenancy/${G}/users?fieldSelector=search%3Dalice%40example.test`)
  assert.equal(api.userSearchURL('a&b=c'), `/services/tenancy/${G}/users?fieldSelector=search%3Da%26b%3Dc`)
})

test('creates post a typed object without a name and carry no tenant headers', () => {
  const organization = api.createOrganizationRequest('Acme', '0193-request')
  assert.equal(organization.method, 'POST')
  assert.deepEqual(organization.headers, { 'Content-Type': 'application/json' })
  assert.deepEqual(JSON.parse(organization.body), {
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    kind: 'Organization',
    metadata: { annotations: { 'tenants.railgrid.ai/request-id': '0193-request' } },
    spec: { displayName: 'Acme' },
  })
  assert.deepEqual(JSON.parse(api.createOrganizationRequest('Acme').body).metadata, {},
    'no request ID means no annotation, and the hub always picks the name')

  assert.deepEqual(JSON.parse(api.createWorkspaceRequest('staging').body), {
    apiVersion: 'tenants.railgrid.ai/v1alpha1', kind: 'Workspace', metadata: {}, spec: { displayName: 'staging' },
  })
  assert.deepEqual(JSON.parse(api.addMemberRequest('a@b.c', 'member').body), {
    apiVersion: 'tenants.railgrid.ai/v1alpha1', kind: 'Membership', metadata: {}, spec: { user: 'a@b.c', role: 'member' },
  })
  assert.deepEqual(JSON.parse(api.addMemberRequest('new@b.c', 'member', { invite: true }).body), {
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    kind: 'Membership',
    metadata: { annotations: { 'tenants.railgrid.ai/invite': 'true' } },
    spec: { user: 'new@b.c', role: 'member' },
  })
  assert.deepEqual(JSON.parse(api.addMemberRequest('new@b.c', 'member', { invite: true, notify: false }).body), {
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    kind: 'Membership',
    metadata: { annotations: { 'tenants.railgrid.ai/invite': 'true', 'tenants.railgrid.ai/notify': 'false' } },
    spec: { user: 'new@b.c', role: 'member' },
  })
  assert.equal(
    api.membershipInviteURL('org-a', 'invited-1234'),
    '/services/tenancy/clusters/org-a/apis/tenants.railgrid.ai/v1alpha1/memberships/invited-1234/invite',
  )
  assert.equal(
    api.membershipInviteURL('org-a', 'invited-1234', 'ws-1'),
    '/services/tenancy/clusters/org-a:ws-1/apis/tenants.railgrid.ai/v1alpha1/memberships/invited-1234/invite',
  )
  assert.deepEqual(JSON.parse(api.membershipInviteRequest({ notify: true, workspace: 'ws-1' }).body), {
    notify: true, workspace: 'ws-1',
  })
})

test('changes are JSON merge patches of spec fields', () => {
  const patch = api.patchSpecRequest({ role: 'admin' })
  assert.equal(patch.method, 'PATCH')
  assert.deepEqual(patch.headers, { 'Content-Type': 'application/merge-patch+json' })
  assert.deepEqual(JSON.parse(patch.body), { spec: { role: 'admin' } })
})

test('an Organization becomes an organization row', () => {
  assert.deepEqual(api.organizationRow({
    kind: 'Organization',
    apiVersion: 'tenants.railgrid.ai/v1alpha1',
    metadata: {
      name: 'org-a',
      creationTimestamp: '2026-12-03T11:59:59Z',
      annotations: { 'tenants.railgrid.ai/role': 'admin', 'tenants.railgrid.ai/initial-workspace-pending': 'true' },
    },
    spec: { displayName: 'Acme', personal: false, workspaceCreation: 'members' },
    status: { defaultWorkspace: 'ws-a' },
  }), {
    uuid: 'org-a',
    displayName: 'Acme',
    personal: false,
    workspaceCreation: 'members',
    initialWorkspacePending: true,
    createdAt: '2026-12-03T11:59:59Z',
    role: 'admin',
  })
})

test('an Organization without annotations is not pending and carries no role', () => {
  const row = api.organizationRow({ metadata: { name: 'org-a' }, spec: { displayName: 'Mine', personal: true } })
  assert.equal(row.personal, true)
  assert.equal(row.initialWorkspacePending, false)
  assert.equal(row.role, undefined)
  assert.equal(api.organizationRow({
    metadata: { name: 'org-a', annotations: { 'tenants.railgrid.ai/role': '' } }, spec: {},
  }).role, undefined, 'an empty role annotation is no role')
})

test('a Workspace becomes a workspace row in the organization that was called', () => {
  assert.deepEqual(api.workspaceRow({
    kind: 'Workspace',
    metadata: { name: 'ws-a', creationTimestamp: '2026-12-03T11:59:59Z', annotations: { 'tenants.railgrid.ai/role': 'member' } },
    spec: { displayName: 'staging' },
    status: { phase: 'Ready', clusterName: '2r4g6075o2pp5mr3' },
  }, 'org-a'), {
    uuid: 'ws-a', orgUUID: 'org-a', displayName: 'staging', type: 'Team', clusterName: '2r4g6075o2pp5mr3', role: 'member',
  })
})

test('a Workspace parses spec.navigation when present and supports merge-patching it', () => {
  const row = api.workspaceRow({
    metadata: { name: 'ws-nav', annotations: { 'tenants.railgrid.ai/role': 'admin' } },
    spec: {
      displayName: 'nav-ws',
      navigation: {
        sections: [{ id: 'work', label: 'Daily', items: ['agents:projects', 'code'] }, { id: '', label: 'Bad' }],
        overflow: ['ai', ''],
      },
    },
    status: { phase: 'Ready', clusterName: 'c-1' },
  }, 'org-a')
  assert.deepEqual(row.navigation, {
    sections: [{ id: 'work', label: 'Daily', items: ['agents:projects', 'code'] }],
    overflow: ['ai'],
  })

  const setPatch = api.patchSpecRequest({ navigation: row.navigation })
  assert.deepEqual(JSON.parse(setPatch.body), { spec: { navigation: row.navigation } })
  const clearPatch = api.patchSpecRequest({ navigation: null })
  assert.deepEqual(JSON.parse(clearPatch.body), { spec: { navigation: null } })
})

test('an add-on Workspace keeps its type', () => {
  const row = api.workspaceRow({ metadata: { name: 'addon-a' }, spec: { displayName: 'Widgets', type: 'Addon' } }, 'org-a')
  assert.equal(row.type, 'Addon')
})

test('a provisioning Workspace has no clusterName', () => {
  for (const status of [{ phase: 'Provisioning' }, { phase: 'Provisioning', clusterName: '' }, undefined]) {
    const row = api.workspaceRow({ metadata: { name: 'ws-a' }, spec: { displayName: 'staging' }, status }, 'org-a')
    assert.equal(row.clusterName, undefined)
    assert.equal(row.uuid, 'ws-a')
  }
})

test('a Membership becomes a member row in the scope that was called', () => {
  const object = {
    kind: 'Membership',
    metadata: { name: 'user-abc' },
    spec: { user: 'user-abc', scope: 'workspace', role: 'admin' },
    status: { email: 'a@b.c', displayName: 'Alice', rbacIdentity: 'railgrid:a@b.c' },
  }
  assert.deepEqual(api.memberRow(object, 'org-a', 'ws-a'), {
    user: 'user-abc', role: 'admin', email: 'a@b.c', userDisplayName: 'Alice', rbacIdentity: 'railgrid:a@b.c',
    orgUUID: 'org-a', workspaceUUID: 'ws-a',
  })
  assert.equal(api.memberRow(object, 'org-a').workspaceUUID, undefined)
})

test('a Membership without status keeps its name and role', () => {
  assert.deepEqual(api.memberRow({ metadata: { name: 'user-abc' }, spec: { user: 'user-abc', scope: 'org', role: 'member' } }, 'org-a'), {
    user: 'user-abc', role: 'member', email: undefined, userDisplayName: undefined, rbacIdentity: undefined,
    orgUUID: 'org-a', workspaceUUID: undefined,
  })
})

test('a pending Membership carries pending: true when marked with the invited label', () => {
  const row = api.memberRow({
    metadata: { name: 'invited-1234', labels: { 'tenants.railgrid.ai/invited': 'true' } },
    spec: { user: 'invited-1234', scope: 'org', role: 'member' },
    status: { email: 'new@example.com', rbacIdentity: 'railgrid:new@example.com' },
  }, 'org-a')
  assert.equal(row.pending, true)
  assert.equal(row.email, 'new@example.com')
  const active = api.memberRow({
    metadata: { name: 'user-1234', labels: {} },
    spec: { user: 'user-1234', scope: 'org', role: 'member' },
    status: { email: 'active@example.com' },
  }, 'org-a')
  assert.equal(active.pending, undefined)
})

test('the User "me" becomes the caller identity', () => {
  assert.deepEqual(api.selfIdentity({
    kind: 'User',
    metadata: { name: 'user-abc' },
    spec: { email: 'a@b.c', name: 'Alice', rbacIdentity: 'railgrid:a@b.c', defaultCluster: 'x' },
    status: { personalOrg: 'org-a', defaultWorkspace: 'ws-a' },
  }), { user: 'user-abc', email: 'a@b.c', displayName: 'Alice', rbacIdentity: 'railgrid:a@b.c' })
})

test('a found User is added by email, or by RBAC identity without one', () => {
  assert.deepEqual(api.userSuggestion({ metadata: { name: 'user-abc' }, spec: { email: 'a@b.c', name: 'Alice', rbacIdentity: 'railgrid:a@b.c' } }),
    { user: 'user-abc', memberId: 'a@b.c', email: 'a@b.c', displayName: 'Alice' })
  assert.equal(api.userSuggestion({ metadata: { name: 'static-1' }, spec: { email: '', rbacIdentity: 'railgrid:static:02d4b' } }).memberId,
    'railgrid:static:02d4b')
  assert.deepEqual(api.userSuggestion({
    metadata: { name: 'invited-1234', labels: { 'tenants.railgrid.ai/invited': 'true' } },
    spec: { email: 'pending@b.c', name: 'pending', rbacIdentity: 'railgrid:pending@b.c' },
  }), { user: 'invited-1234', memberId: 'pending@b.c', email: 'pending@b.c', displayName: 'pending', pending: true })
})

test('a list response becomes rows, and a list without items is empty', async () => {
  const rows = await api.listRows(json(200, {
    kind: 'WorkspaceList',
    items: [{ metadata: { name: 'ws-a' }, spec: {}, status: { phase: 'Provisioning' } }],
  }), object => api.workspaceRow(object, 'org-a'))
  assert.deepEqual(rows.map(row => [row.uuid, row.orgUUID]), [['ws-a', 'org-a']])
  assert.deepEqual(await api.listRows(json(200, { kind: 'UserList' }), api.userSuggestion), [])
})

test('a Status failure yields its message and leaves the response readable', async () => {
  const resp = json(409, {
    kind: 'Status', status: 'Failure', reason: 'QuotaExceeded', code: 409,
    message: 'You have reached the limit of 3 organizations.',
  })
  assert.equal(await api.statusMessage(resp), 'You have reached the limit of 3 organizations.')
  assert.equal((await resp.json()).reason, 'QuotaExceeded')
})

test('a body without a message yields no message instead of throwing', async () => {
  for (const body of ['', 'not json', 'null', '{"kind":"Status","status":"Success"}']) {
    assert.equal(await api.statusMessage(new Response(body, { status: 503 })), '')
  }
})

test('a workspace kubeconfig is a subresource of the workspace', () => {
  assert.equal(api.kubeconfigURL('org-a', 'ws-a'), `/services/tenancy/clusters/org-a/${G}/workspaces/ws-a/kubeconfig`)
})

test('the caller\'s token replaces the placeholder, quoted for YAML', () => {
  const served = `users:\n- name: w\n  user:\n    token: ${api.KUBECONFIG_TOKEN_PLACEHOLDER}\n`
  assert.equal(api.withKubeconfigToken(served, 'a: b#c'), 'users:\n- name: w\n  user:\n    token: "a: b#c"\n')
  const oidc = 'users:\n- name: w\n  user:\n    exec:\n      command: kubectl\n'
  assert.equal(api.withKubeconfigToken(oidc, 'secret'), oidc)
})

test('the download is named as the hub suggests', () => {
  const named = new Response('', { headers: { 'Content-Disposition': 'attachment; filename="railgrid-team.kubeconfig"' } })
  assert.equal(api.kubeconfigFilename(named, 'ws-a'), 'railgrid-team.kubeconfig')
  assert.equal(api.kubeconfigFilename(new Response(''), 'ws-a'), 'ws-a.kubeconfig')
  const hostile = new Response('', { headers: { 'Content-Disposition': 'attachment; filename="../x"' } })
  assert.equal(api.kubeconfigFilename(hostile, 'ws-a'), 'ws-a.kubeconfig')
})

test('billing is three organization subresources; a checkout names the plan and the price that was shown', () => {
  assert.equal(api.organizationBillingURL('org-a'), `/services/tenancy/${G}/organizations/org-a/billing`)
  assert.equal(api.organizationBillingURL('org-a', 'checkout'), `/services/tenancy/${G}/organizations/org-a/checkout`)
  assert.equal(api.organizationBillingURL('org-a', 'billingportal'), `/services/tenancy/${G}/organizations/org-a/billingportal`)
  const checkout = api.checkoutRequest('team', 'price_1')
  assert.equal(checkout.method, 'POST')
  assert.deepEqual(JSON.parse(checkout.body), { plan: 'team', priceID: 'price_1' })
  assert.deepEqual(JSON.parse(api.checkoutRequest('team').body), { plan: 'team' })
  assert.equal(api.billingPortalRequest().body, '{}')
})

test('a create refused by the plan names the meter; other conflicts and failures do not', async () => {
  const quota = (details) => json(409, { kind: 'Status', reason: 'QuotaExceeded', message: 'this organization has reached the workspaces limit of its plan (3); delete one, or move the organization to a larger plan', details })
  assert.equal(await api.planLimitMeter(quota({ kind: 'workspaces' })), 'workspaces')
  assert.equal(await api.planLimitMeter(quota(undefined)), '', 'the per-user organization cap carries no meter')
  assert.equal(await api.planLimitMeter(json(409, { kind: 'Status', reason: 'AlreadyExists', details: { kind: 'workspaces' } })), '')
  assert.equal(await api.planLimitMeter(json(403, { kind: 'Status', reason: 'QuotaExceeded', details: { kind: 'workspaces' } })), '')
  assert.equal(await api.planLimitMeter(new Response('gateway', { status: 409 })), '')
  const response = quota({ kind: 'workspaces' })
  await api.planLimitMeter(response)
  assert.match(await api.statusMessage(response), /workspaces limit of its plan \(3\)/, 'the response is still readable')
  const error = new api.PlanLimitError('limit', 'workspaces')
  assert.ok(error instanceof Error)
  assert.equal(error.meter, 'workspaces')
})
