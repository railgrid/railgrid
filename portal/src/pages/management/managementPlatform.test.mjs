// The pure halves of the Services and Seeds pages.
import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-management-platform'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
test.after(() => vite.close())
const platform = await vite.ssrLoadModule('/src/pages/management/managementPlatform.ts')
const api = await vite.ssrLoadModule('/src/lib/managementApi.ts')

test('names are workspace path segments', () => {
  assert.equal(platform.nameProblem(''), '')
  assert.equal(platform.nameProblem('switchboard'), '')
  assert.equal(platform.nameProblem('a-1'), '')
  for (const bad of ['Switchboard', '-a', 'a-', 'a.b', 'a:b', 'a b', 'x'.repeat(64)]) {
    assert.notEqual(platform.nameProblem(bad), '', bad)
  }
})

test('a new service is a SystemWorkspace of that name', () => {
  assert.deepEqual(JSON.parse(platform.serviceManifest('switchboard', ' Switchboard ')), {
    apiVersion: 'management.railgrid.ai/v1alpha1',
    kind: 'SystemWorkspace',
    metadata: { name: 'switchboard' },
    spec: { displayName: 'Switchboard' },
  })
  assert.deepEqual(JSON.parse(platform.serviceManifest('switchboard', '')).spec, {})
})

test('a starter seed binds the service it was opened from', () => {
  const seed = platform.starterSeed('switchboard')
  assert.match(seed, /^kind: WorkspaceSeed$/m)
  assert.match(seed, /^ {2}name: switchboard$/m)
  assert.match(seed, /path: root:railgrid:system:services:switchboard$/m)
  assert.match(platform.starterSeed(), /path: root:railgrid:system:services:my-service$/m)
})

test('discovery lists what can be listed, the service\'s own API first', () => {
  const core = platform.resourcesFrom('', 'v1', { resources: [
    { name: 'secrets', kind: 'Secret', namespaced: true, verbs: ['create', 'get', 'list'] },
    { name: 'namespaces/status', kind: 'Namespace', verbs: ['get'] },
    { name: 'bindings', kind: 'Binding', namespaced: true, verbs: ['create'] },
  ] })
  assert.deepEqual(core.map(r => r.resource), ['secrets'])
  const own = platform.resourcesFrom('switchboard.railgrid.ai', 'v1alpha1', { resources: [
    { name: 'backends', kind: 'Backend', verbs: ['create', 'list'] },
    { name: 'backends/status', kind: 'Backend', verbs: ['get'] },
    { name: 'requestadmissions', kind: 'RequestAdmission', verbs: ['list'] },
  ] })
  const kcp = platform.resourcesFrom('apis.kcp.io', 'v1alpha2', { resources: [{ name: 'apiexports', kind: 'APIExport', verbs: ['list'] }] })
  const sorted = platform.sortResources([...kcp, ...core, ...own])
  assert.deepEqual(sorted.map(platform.resourceLabel), ['backends.switchboard.railgrid.ai', 'requestadmissions.switchboard.railgrid.ai', 'secrets', 'apiexports.apis.kcp.io'])
  assert.equal(own[0].writable, true)
  assert.equal(own[1].writable, false)
  assert.deepEqual(platform.resourcesFrom('x', 'v1', null), [])
})

test('objects are addressed in the workspace\'s own API', () => {
  const secrets = { group: '', version: 'v1', resource: 'secrets', kind: 'Secret', namespaced: true, writable: true }
  const backends = { group: 'switchboard.railgrid.ai', version: 'v1alpha1', resource: 'backends', kind: 'Backend', namespaced: false, writable: true }
  assert.equal(platform.collectionPath(secrets), '/api/v1/secrets')
  assert.equal(platform.collectionPath(secrets, 'switchboard-system'), '/api/v1/namespaces/switchboard-system/secrets')
  assert.equal(platform.objectPath(secrets, 'default', 'a/b'), '/api/v1/namespaces/default/secrets/a%2Fb')
  assert.equal(platform.collectionPath(backends, 'ignored'), '/apis/switchboard.railgrid.ai/v1alpha1/backends')
  assert.equal(platform.objectPath(backends, '', 'openrouter'), '/apis/switchboard.railgrid.ai/v1alpha1/backends/openrouter')
  assert.match(platform.objectTemplate(backends, ''), /^apiVersion: switchboard\.railgrid\.ai\/v1alpha1\nkind: Backend\nmetadata:\n {2}name: \nspec: \{\}\n$/)
  assert.match(platform.objectTemplate(secrets, 'switchboard-system'), /namespace: switchboard-system\nstringData: \{\}\n$/)
  assert.equal(api.serviceProxyURL('switchboard', platform.collectionPath(backends)), '/services/management/services/switchboard/proxy/apis/switchboard.railgrid.ai/v1alpha1/backends')
  assert.equal(api.serviceKubeconfigURL('switchboard'), '/services/management/services/switchboard/kubeconfig')
})

test('a manifest is shown without the server\'s bookkeeping', () => {
  const served = `apiVersion: v1
kind: ConfigMap
metadata:
  creationTimestamp: "2026-12-06T08:00:00Z"
  managedFields:
  - apiVersion: v1
    fieldsType: FieldsV1
    fieldsV1:
      f:data:
        .: {}
        f:managedFields: {}
    manager: curl
  - apiVersion: v1
    manager: other
  name: settings
  namespace: default
data:
  managedFields:
  - kept, as a string would be
  note: |
      managedFields:
      - also kept
`
  assert.equal(platform.withoutManagedFields(served), `apiVersion: v1
kind: ConfigMap
metadata:
  creationTimestamp: "2026-12-06T08:00:00Z"
  name: settings
  namespace: default
data:
  managedFields:
  - kept, as a string would be
  note: |
      managedFields:
      - also kept
`)
  const plain = 'apiVersion: v1\nkind: Secret\nmetadata:\n  name: x\n'
  assert.equal(platform.withoutManagedFields(plain), plain)
})

test('a seed row says what it binds, what it creates and whether the hub applies it', () => {
  const object = {
    metadata: { name: 'switchboard', generation: 2 },
    spec: {
      bindings: [{ name: 'switchboard', export: { path: 'root:railgrid:system:services:switchboard', name: 'switchboard.railgrid.ai' }, tenantAccess: 'ReadOnly', permissionClaims: [{}] }],
      objects: [
        { resource: 'requests', manifest: { kind: 'Request', metadata: { name: 'free', namespace: 'default' } } },
        { resource: 'modelproviders', whenBound: [{ path: 'root:railgrid:system:addons:ai', name: 'ai.providers.railgrid.ai' }], manifest: { kind: 'ModelProvider', metadata: { name: 'railgrid' } } },
      ],
    },
    status: { conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 2 }] },
  }
  const row = api.seedRow(object)
  assert.equal(row.status, 'Accepted')
  assert.deepEqual(row.bindings, [{ name: 'switchboard', exportPath: 'root:railgrid:system:services:switchboard', exportName: 'switchboard.railgrid.ai', tenantAccess: 'ReadOnly', claims: 1 }])
  assert.deepEqual(row.objects.map(o => [o.kind, o.name, o.namespace, o.gated]), [['Request', 'free', 'default', false], ['ModelProvider', 'railgrid', '', true]])
  assert.deepEqual(row.exportPaths, ['root:railgrid:system:services:switchboard', 'root:railgrid:system:addons:ai'])

  // A verdict on an earlier spec is not one on this.
  object.metadata.generation = 3
  assert.equal(api.seedRow(object).status, 'Pending')
  object.status.conditions = [{ type: 'Accepted', status: 'False', message: 'bindings[0]: duplicate name', observedGeneration: 3 }]
  assert.deepEqual([api.seedRow(object).status, api.seedRow(object).statusMessage], ['Refused', 'bindings[0]: duplicate name'])
  assert.equal(api.seedRow({ metadata: { name: 'new' } }).status, 'Pending')
  assert.equal(api.seedRow({ spec: { bindings: [{}] } }).bindings[0].tenantAccess, 'ReadWrite')

  assert.deepEqual(api.seedsOfService({ name: 'switchboard', workspacePath: '' }, [row, api.seedRow({ metadata: { name: 'other' } })]), ['switchboard'])
  assert.deepEqual(api.seedsOfService({ name: 'gadgets', workspacePath: 'root:railgrid:system:services:gadgets' }, [row]), [])
})

test('a service row reads the SystemWorkspace', () => {
  assert.deepEqual(api.serviceRow({
    metadata: { name: 'switchboard', creationTimestamp: '2026-12-06T00:00:00Z' },
    spec: { displayName: 'Switchboard' },
    status: { workspacePath: 'root:railgrid:system:services:switchboard', conditions: [{ type: 'Ready', status: 'True' }] },
  }), {
    name: 'switchboard', displayName: 'Switchboard', workspacePath: 'root:railgrid:system:services:switchboard',
    readiness: 'Ready', readinessMessage: '', deleting: false, createdAt: '2026-12-06T00:00:00Z',
  })
  const failing = api.serviceRow({ metadata: { name: 'x', deletionTimestamp: 'now' }, status: { conditions: [{ type: 'Ready', status: 'False', message: 'a workspace of that name exists' }] } })
  assert.deepEqual([failing.readiness, failing.readinessMessage, failing.deleting], ['Not ready', 'a workspace of that name exists', true])
})
