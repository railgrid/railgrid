import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'managementApi.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'MANAGEMENT_API', outputText)(mod, mod.exports, '/services/management')
const api = mod.exports

function json(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

test('every list is under /services/management, workspaces scoped to their organization', () => {
  assert.equal(api.organizationsURL(), '/services/management/apis/tenants.railgrid.ai/v1alpha1/organizations')
  assert.equal(api.workspacesURL('org-a'), '/services/management/clusters/org-a/apis/tenants.railgrid.ai/v1alpha1/workspaces')
  assert.equal(api.workspacesURL('a/b'), '/services/management/clusters/a%2Fb/apis/tenants.railgrid.ai/v1alpha1/workspaces')
  assert.equal(api.usersURL(), '/services/management/apis/tenants.railgrid.ai/v1alpha1/users')
  assert.equal(api.usersURL('user-a'), '/services/management/apis/tenants.railgrid.ai/v1alpha1/users/user-a')
  assert.equal(api.usersURL('a/b'), '/services/management/apis/tenants.railgrid.ai/v1alpha1/users/a%2Fb')
  assert.equal(api.addonsURL(), '/services/management/apis/extensions.railgrid.ai/v1alpha1/addons')
})

test('an Organization becomes a row, readiness from its Ready condition', () => {
  assert.deepEqual(api.organizationRow({
    metadata: { name: 'org-a', creationTimestamp: '2026-12-01T10:00:00Z' },
    spec: { displayName: 'Acme', personal: false, workspaceCreation: 'admin' },
    status: {
      defaultWorkspace: 'ws-a',
      workspacePath: 'root:railgrid:tenants:org-a',
      conditions: [{ type: 'WorkspaceReady', status: 'True' }, { type: 'Ready', status: 'True' }],
    },
  }), {
    uuid: 'org-a',
    displayName: 'Acme',
    personal: false,
    workspaceCreation: 'admin',
    readiness: 'Ready',
    readinessMessage: '',
    defaultWorkspace: 'ws-a',
    workspacePath: 'root:railgrid:tenants:org-a',
    createdAt: '2026-12-01T10:00:00Z',
  })
  const bootstrapping = api.organizationRow({
    metadata: { name: 'org-b' },
    spec: { personal: true },
    status: { conditions: [{ type: 'Ready', status: 'False', reason: 'AwaitingWorkspaceType', message: 'waiting for the workspace type' }] },
  })
  assert.equal(bootstrapping.personal, true)
  assert.equal(bootstrapping.workspaceCreation, 'members', 'an unset policy is the API default')
  assert.equal(bootstrapping.readiness, 'Not ready')
  assert.equal(bootstrapping.readinessMessage, 'waiting for the workspace type')
  assert.deepEqual(api.readiness([{ type: 'Ready', status: 'False', reason: 'Pending' }]), { readiness: 'Not ready', message: 'Pending' })
  assert.deepEqual(api.readiness([{ type: 'Ready', status: 'Unknown' }]), { readiness: 'Unknown', message: '' })
})

test('missing optional fields do not break the rows', () => {
  assert.deepEqual(api.organizationRow({}), {
    uuid: '', displayName: '', personal: false, workspaceCreation: 'members', readiness: 'Unknown',
    readinessMessage: '', defaultWorkspace: '', workspacePath: '', createdAt: '',
  })
  assert.deepEqual(api.workspaceRow({}, 'org-a'), { uuid: '', orgUUID: 'org-a', displayName: '', type: 'Team', phase: '', clusterName: '' })
  assert.deepEqual(api.userRow({}), {
    name: '', email: '', displayName: '', rbacIdentity: '', active: false, deleting: false, manager: false, lastLogin: '',
    organizationQuota: null, personalOrg: '', createdAt: '',
  })
  assert.deepEqual(api.addonRow({}), {
    key: '//', name: '', displayName: '', description: '', exportName: '', release: '', organization: '', workspace: '', bindings: null,
  })
  assert.equal(api.organizationRow({ status: { conditions: null } }).readiness, 'Unknown')
})

test('a Workspace becomes a row in the organization that was called', () => {
  assert.deepEqual(api.workspaceRow({
    metadata: { name: 'ws-a' },
    spec: { displayName: 'staging', type: 'Addon' },
    status: { phase: 'Ready', clusterName: 'abc123' },
  }, 'org-a'), { uuid: 'ws-a', orgUUID: 'org-a', displayName: 'staging', type: 'Addon', phase: 'Ready', clusterName: 'abc123' })
})

test('a User becomes a row; a quota is explicit only when set', () => {
  const user = {
    metadata: { name: 'user-a', creationTimestamp: '2026-11-01T00:00:00Z' },
    spec: { email: 'alice@example.test', name: 'Alice', rbacIdentity: 'oidc:alice', quota: { organizations: 0 } },
    status: { active: true, lastLogin: '2026-12-04T08:00:00Z', personalOrg: 'org-p' },
  }
  assert.deepEqual(api.userRow(user), {
    name: 'user-a', email: 'alice@example.test', displayName: 'Alice', rbacIdentity: 'oidc:alice', active: true,
    deleting: false, manager: false, lastLogin: '2026-12-04T08:00:00Z', organizationQuota: 0, personalOrg: 'org-p',
    createdAt: '2026-11-01T00:00:00Z',
  })
  assert.equal(api.MANAGER_ANNOTATION, 'management.railgrid.ai/manager')
  assert.equal(api.userRow({ metadata: { annotations: { 'management.railgrid.ai/manager': 'true' } } }).manager, true)
  assert.equal(api.userRow({ metadata: { annotations: { 'management.railgrid.ai/manager': 'false' } } }).manager, false)
  assert.equal(api.userRow({ metadata: { deletionTimestamp: '2026-12-27T00:00:00Z' } }).deleting, true)
  assert.equal(api.userRow({ spec: { quota: {} } }).organizationQuota, null)
  assert.equal(api.userRow({ spec: { quota: null } }).organizationQuota, null)
  assert.equal(api.userRow({ spec: { rbacIdentity: 'static:admin' } }).email, '', 'static-token users have no email')
})

test('an Addon becomes a row keyed by organization, workspace and name', () => {
  const owned = api.addonRow({
    metadata: {
      name: 'reports',
      annotations: {
        'management.railgrid.ai/organization': 'org-a',
        'management.railgrid.ai/workspace': 'ws-addon',
        'management.railgrid.ai/bindings': '3',
      },
    },
    spec: { displayName: 'Reports', description: 'Weekly reports', release: 'v1.2.3', export: { name: 'reports.example.test' } },
  })
  assert.deepEqual(owned, {
    key: 'org-a/ws-addon/reports', name: 'reports', displayName: 'Reports', description: 'Weekly reports',
    exportName: 'reports.example.test', release: 'v1.2.3', organization: 'org-a', workspace: 'ws-addon', bindings: 3,
  })
  const platform = api.addonRow({ metadata: { name: 'reports', annotations: { 'management.railgrid.ai/workspace': 'ws-p' } }, spec: {} })
  assert.equal(platform.organization, '', 'no organization annotation means a platform add-on')
  assert.equal(platform.bindings, null, 'an absent count is not zero')
  assert.equal(platform.release, '', 'a build that carries no version reports none')
  assert.equal(platform.displayName, 'reports', 'the name stands in for a missing display name')
  assert.notEqual(platform.key, owned.key, 'repeated names still key apart')
  assert.equal(api.addonRow({ metadata: { annotations: { 'management.railgrid.ai/bindings': '0' } } }).bindings, 0)
  assert.equal(api.bindingsCount('x'), null)
  assert.equal(api.bindingsCount('-1'), null)
  assert.equal(api.bindingsCount(undefined), null)
})

test('an add-on owner is the platform, the organization name, or its UUID', () => {
  const names = new Map([['org-a', 'Acme']])
  assert.equal(api.addonOwner({ organization: '' }, names), 'Platform')
  assert.equal(api.addonOwner({ organization: 'org-a' }, names), 'Acme')
  assert.equal(api.addonOwner({ organization: 'org-b' }, names), 'org-b')
  assert.equal(api.addonOwner({ organization: 'org-a' }, new Map()), 'org-a')
})

test('lists read into rows, and failures into a sentence', async () => {
  assert.deepEqual(await api.listItems(json(200, { kind: 'UserList', items: [{ metadata: { name: 'a' } }] }), o => o.metadata.name), ['a'])
  assert.deepEqual(await api.listItems(json(200, { kind: 'UserList', items: null }), o => o), [])
  assert.equal(await api.failureMessage(json(500, { kind: 'Status', message: 'etcd is down' }), 'users'), 'etcd is down')
  assert.equal(await api.failureMessage(new Response('oops', { status: 502 }), 'users'), 'Failed to load users (HTTP 502).')
  assert.match(await api.failureMessage(json(403, { message: 'forbidden' }), 'add-ons'), /Only platform managers/)
})
