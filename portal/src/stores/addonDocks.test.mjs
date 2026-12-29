import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'

const dir = path.dirname(new URL(import.meta.url).pathname)
const source = readFileSync(path.join(dir, 'addonDocks.ts'), 'utf8')
const js = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText

// The store's edge arithmetic is the real lib/dockLayout.ts.
function load(file, modules = {}) {
  const out = ts.transpileModule(readFileSync(path.join(dir, file), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', out)(mod, mod.exports, name => modules[name])
  return mod.exports
}
const dockLayout = load('../lib/dockLayout.ts', { './overlayResize': load('../lib/overlayResize.ts') })

const chat = { name: 'chat', bound: true, hasUI: true, dock: true }
const directory = {
  workspace: 'ws-1',
  organization: 'org-1',
  cluster: 'c-1',
  members: [
    { userId: 'ada', email: 'ada@example.com', displayName: 'Ada Lovelace', role: 'admin', rbacIdentity: 'railgrid:ada' },
    { userId: 'bob', role: 'member' },
    { userId: '', role: 'member' },
  ],
}
const memberships = {
  items: [
    { metadata: { name: 'ada' }, spec: { role: 'admin' }, status: { email: 'ada@example.com', displayName: 'Ada Lovelace', rbacIdentity: 'railgrid:ada' } },
    { metadata: { name: 'bob' }, spec: { role: 'member' }, status: {} },
    { metadata: {}, spec: {}, status: {} },
  ],
}

function setup(fetchImpl = async url => (String(url).startsWith('/directory/') ? new Response(JSON.stringify(directory)) : new Response(JSON.stringify(memberships)))) {
  const tenant = reactive({ orgUUID: 'org-1', activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1' } })
  const addons = reactive({ loaded: true, scope: 'org-1:ws-1', withDocks: [chat, { name: 'addon-abc', bound: true, hasUI: true, dock: true }] })
  const auth = reactive({ user: { userId: 'u-1', email: 'u1@example.com' } })
  const calls = []
  let factory
  const defineStore = (_id, fn) => { factory = fn; return fn }
  const mod = { exports: {} }
  new Function(
    'exports', 'defineStore', 'computed', 'ref', 'watch', 'isOrganizationAddon', 'sanitizeEdges', 'sumEdges', 'authFetch',
    'listRows', 'memberRow', 'membershipsURL', 'statusMessage', 'workspaceDirectoryURL', 'useAddonsStore', 'useAuthStore', 'useTenantStore',
    js,
  )(
    mod.exports, defineStore, computed, ref, watch,
    name => /^addon-[a-z0-9]/.test(name),
    dockLayout.sanitizeEdges, dockLayout.sumEdges,
    async url => { calls.push(url); return fetchImpl(url) },
    async (resp, row) => ((await resp.json()).items ?? []).map(row),
    object => ({
      user: object.metadata?.name ?? '',
      role: object.spec?.role === 'admin' ? 'admin' : 'member',
      email: object.status?.email,
      userDisplayName: object.status?.displayName,
      rbacIdentity: object.status?.rbacIdentity,
    }),
    (org, ws) => `/memberships/${org}:${ws}`,
    async () => '',
    cluster => `/directory/${cluster}`,
    () => addons, () => auth, () => tenant,
  )
  return { store: factory(), mod: mod.exports, tenant, addons, auth, calls }
}

test('only core add-ons the catalog says have a dock are docks, for the workspace it answered for', () => {
  const { store, addons } = setup()
  assert.deepEqual(store.docks.value.map(row => row.name), ['chat'])
  addons.scope = 'org-1:ws-2'
  assert.deepEqual(store.docks.value, [])
  addons.scope = 'org-1:ws-1'
  addons.loaded = false
  assert.deepEqual(store.docks.value, [])
})

test('a dock is available once mounted, and only a declared one can be', () => {
  const { store } = setup()
  assert.equal(store.available('chat'), false)
  store.setMounted('chat', true)
  store.setMounted('chat', true)
  store.setMounted('other', true)
  assert.deepEqual(store.mounted.value, ['chat'])
  assert.equal(store.available('chat'), true)
  store.setMounted('chat', false)
  assert.equal(store.available('chat'), false)
})

test('mounted docks are listed in mount order with their catalog names, and only while mounted', () => {
  const { store, addons } = setup()
  addons.withDocks = [
    { ...chat, displayName: 'Chat' },
    { name: 'notes', bound: true, hasUI: true, dock: true, displayName: '' },
  ]
  assert.deepEqual(store.mountedDocks(), [])
  store.setMounted('notes', true)
  store.setMounted('chat', true)
  assert.deepEqual(store.mountedDocks(), [
    { addon: 'notes', displayName: 'notes' },
    { addon: 'chat', displayName: 'Chat' },
  ])
  // A dock the catalog no longer lists is not offered, even before it unmounts.
  addons.withDocks = [{ ...chat, displayName: 'Chat' }]
  assert.deepEqual(store.mountedDocks(), [{ addon: 'chat', displayName: 'Chat' }])
  store.setMounted('chat', false)
  assert.deepEqual(store.mountedDocks(), [])
})

test('open requests carry increasing ids, replace an unconsumed one, and are consumed by id', () => {
  const { store } = setup()
  store.open('missing', { channel: 'x' })
  assert.deepEqual(store.pending.value, {})

  store.open('chat', { channel: 'design' })
  const first = store.pending.value.chat
  assert.deepEqual(first.payload, { channel: 'design' })
  store.open('chat')
  const second = store.pending.value.chat
  assert.ok(second.id > first.id)
  assert.deepEqual(second.payload, {})

  store.consume('chat', first.id)
  assert.equal(store.pending.value.chat, second)
  store.consume('chat', second.id)
  assert.equal(store.pending.value.chat, undefined)

  store.open('chat', { channel: 'later' })
  assert.ok(store.pending.value.chat.id > second.id)
})

test('a new workspace, cluster or person drops requests and mounted docks', () => {
  const { store, tenant, auth, addons } = setup()
  for (const change of [
    () => { tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' } },
    () => { tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-3' } },
    () => { auth.user = { userId: 'u-2' } },
  ]) {
    addons.scope = store.scope.value
    store.setMounted('chat', true)
    store.open('chat', {})
    assert.deepEqual(store.mounted.value, ['chat'])
    assert.ok(store.pending.value.chat)
    change()
    assert.deepEqual(store.pending.value, {})
    assert.deepEqual(store.mounted.value, [])
  }
})

test('members are the workspace directory entries as docks see them, read once for a while per workspace and cluster', async () => {
  const { store, tenant, calls } = setup()
  const listed = await store.listMembers()
  assert.deepEqual(listed, [
    { user: 'ada', rbacIdentity: 'railgrid:ada', email: 'ada@example.com', displayName: 'Ada Lovelace' },
    { user: 'bob' },
  ])
  await store.listMembers()
  assert.deepEqual(calls, ['/directory/c-1'])

  tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' }
  await store.listMembers()
  assert.deepEqual(calls, ['/directory/c-1', '/directory/c-2'])

  const realNow = Date.now
  try {
    const later = realNow() + 61_000
    Date.now = () => later
    await store.listMembers()
    assert.equal(calls.length, 3)
  } finally {
    Date.now = realNow
  }
})

test('members fall back to membershipsURL when an older hub returns 404 or 405 for the directory', async () => {
  for (const status of [404, 405]) {
    const { store, calls } = setup(async url => (String(url).startsWith('/directory/') ? new Response('{}', { status }) : new Response(JSON.stringify(memberships))))
    const listed = await store.listMembers()
    assert.deepEqual(listed, [
      { user: 'ada', rbacIdentity: 'railgrid:ada', email: 'ada@example.com', displayName: 'Ada Lovelace' },
      { user: 'bob' },
    ])
    assert.deepEqual(calls, ['/directory/c-1', '/memberships/org-1:ws-1'])
  }
})

test('a failed member list rejects and is not kept', async () => {
  let fail = true
  const { store, calls } = setup(async () => (fail ? new Response('{}', { status: 403 }) : new Response(JSON.stringify(directory))))
  await assert.rejects(store.listMembers(), /HTTP 403/)
  fail = false
  assert.equal((await store.listMembers()).length, 2)
  assert.equal(calls.length, 2)
})

test('without a workspace the member list rejects', async () => {
  const { store, tenant } = setup()
  tenant.activeWorkspace = null
  await assert.rejects(store.listMembers(), /No workspace/)
})

test('reservations are kept per dock, sanitised, and summed per side', () => {
  const { store, addons } = setup()
  addons.withDocks = [chat, { name: 'notes', bound: true, hasUI: true, dock: true }]
  assert.deepEqual(store.reserved.value, { left: 0, right: 0 })

  store.reserve('chat', { left: 0, right: 320.4 })
  store.reserve('notes', { left: 280, right: 100 })
  assert.deepEqual(store.reservations.value, { chat: { left: 0, right: 320 }, notes: { left: 280, right: 100 } })
  assert.deepEqual(store.reserved.value, { left: 280, right: 420 })

  // A later call replaces the dock's own reservation, never adds to it.
  store.reserve('chat', { left: 0, right: 400 })
  assert.deepEqual(store.reserved.value, { left: 280, right: 500 })

  // Whatever is not a finite, non-negative number counts as nothing.
  store.reserve('notes', { left: -40, right: Number.NaN })
  assert.equal(store.reservations.value.notes, undefined)
  store.reserve('notes', { left: Infinity, right: '300' })
  assert.equal(store.reservations.value.notes, undefined)
  store.reserve('notes', null)
  assert.deepEqual(store.reserved.value, { left: 0, right: 400 })
})

test('an unchanged reservation leaves the state alone, and an undeclared dock cannot reserve', () => {
  const { store } = setup()
  store.reserve('chat', { left: 300, right: 0 })
  const before = store.reservations.value
  store.reserve('chat', { left: 300, right: 0 })
  assert.equal(store.reservations.value, before)
  store.reserve('missing', { left: 500, right: 500 })
  store.reserve('addon-abc', { left: 500, right: 500 })
  assert.deepEqual(store.reserved.value, { left: 300, right: 0 })
})

test('a dock going away takes its reservation with it, mounted or not', () => {
  const { store } = setup()
  // A dock may reserve while its element is still being attached.
  store.reserve('chat', { left: 0, right: 360 })
  store.setMounted('chat', false)
  assert.deepEqual(store.reserved.value, { left: 0, right: 0 })

  store.setMounted('chat', true)
  store.reserve('chat', { left: 240, right: 0 })
  assert.deepEqual(store.reserved.value, { left: 240, right: 0 })
  store.setMounted('chat', false)
  assert.deepEqual(store.reservations.value, {})
})

test('a new workspace, cluster or person drops every reservation', () => {
  const { store, tenant, auth, addons } = setup()
  for (const change of [
    () => { tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' } },
    () => { tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-3' } },
    () => { auth.user = { userId: 'u-2' } },
  ]) {
    addons.scope = store.scope.value
    store.reserve('chat', { left: 200, right: 300 })
    assert.deepEqual(store.reserved.value, { left: 200, right: 300 })
    change()
    assert.deepEqual(store.reservations.value, {})
    assert.deepEqual(store.reserved.value, { left: 0, right: 0 })
  }
})
