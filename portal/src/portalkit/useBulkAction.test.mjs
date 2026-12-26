import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path, { join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

const here = path.dirname(fileURLToPath(import.meta.url))
const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-portalkit-bulk-action'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { useBulkAction } = await vite.ssrLoadModule('/src/portalkit/useBulkAction.ts')
test.after(() => vite.close())

function deferred() {
  let resolve
  const promise = new Promise((done) => { resolve = done })
  return { promise, resolve }
}

function fixture(items = [
  { key: 'doc-a', name: 'Architecture spec', version: 1 },
  { key: 'doc-b', name: 'Runbook', version: 1 },
  { key: 'doc-c', name: 'Release notes', version: 1 },
]) {
  const scope = { workspace: 'ws-1', generation: 1, canDelete: true }
  const state = {
    items: new Map(items.map((item) => [item.key, { ...item }])),
    confirmations: [],
    mutations: [],
    successes: [],
    failures: [],
    refreshes: [],
    currentError: null,
    confirm: null,
    mutation: null,
  }
  const action = useBulkAction({
    captureContext: () => ({ ...scope }),
    isContextCurrent: (context) =>
      context.generation === scope.generation &&
      context.workspace === scope.workspace &&
      context.canDelete === scope.canDelete &&
      context.canDelete,
    resolveItems: (_context, keys) => keys.flatMap((key) => {
      const item = state.items.get(key)
      return item ? [item] : []
    }),
    snapshotItem: (item) => JSON.stringify({ key: item.key, name: item.name, version: item.version }),
    ineligibleReason: (_context, item) => item.locked ? 'Locked item cannot be deleted.' : null,
    confirm: async (context, confirmedItems) => {
      state.confirmations.push(confirmedItems.map((item) => item.key))
      return state.confirm ? state.confirm(context, confirmedItems) : true
    },
    mutate: async (context, item) => {
      state.mutations.push(item.key)
      return state.mutation ? state.mutation(context, item) : true
    },
    clearError: () => { state.currentError = null },
    readError: () => state.currentError,
    onSuccess: (_context, item) => state.successes.push(item.key),
    onAttemptedFailure: (_context, item, error) => state.failures.push({ key: item.key, error }),
    refresh: async (context) => { state.refreshes.push(context) },
    fallbackError: 'Bulk operation failed.',
  })
  return { action, scope, state }
}

async function flushMicrotasks() {
  for (let i = 0; i < 8; i++) await Promise.resolve()
}

test('useBulkAction uses relative ./table imports only so add-on portal export succeeds', async () => {
  const source = await readFile(path.join(here, 'useBulkAction.ts'), 'utf8')
  assert.match(source, /from ['"]\.\/table['"]/)
  assert.doesNotMatch(source, /\bfrom\s+['"]@\//)
})

test('useBulkAction tracks progress and activeKey per item and resets cleanly in finally', async () => {
  const h = fixture()
  const m1 = deferred()
  const m2 = deferred()
  const m3 = deferred()
  const gates = { 'doc-a': m1, 'doc-b': m2, 'doc-c': m3 }
  h.state.mutation = (_context, item) => gates[item.key].promise

  assert.equal(h.action.progress.value, null)
  assert.equal(h.action.activeKey.value, null)
  assert.equal(h.action.stopping.value, false)

  h.action.selectedKeys.value = ['doc-a', 'doc-b', 'doc-c']
  const pending = h.action.run()
  await flushMicrotasks()

  assert.equal(h.action.busy.value, true)
  assert.deepEqual(h.action.progress.value, { done: 0, total: 3 })
  assert.equal(h.action.activeKey.value, 'doc-a')

  m1.resolve(true)
  await flushMicrotasks()
  assert.deepEqual(h.action.progress.value, { done: 1, total: 3 })
  assert.equal(h.action.activeKey.value, 'doc-b')

  h.state.currentError = 'Conflict on doc-b'
  m2.resolve(false)
  await flushMicrotasks()
  assert.deepEqual(h.action.progress.value, { done: 2, total: 3 })
  assert.equal(h.action.activeKey.value, 'doc-c')

  m3.resolve(true)
  await pending

  assert.equal(h.action.busy.value, false)
  assert.equal(h.action.progress.value, null)
  assert.equal(h.action.activeKey.value, null)
  assert.equal(h.action.stopping.value, false)
  assert.deepEqual(h.action.selectedKeys.value, ['doc-b'])
  assert.deepEqual(h.action.outcomes.value, [
    { key: 'doc-a', name: 'Architecture spec', succeeded: true },
    { key: 'doc-b', name: 'Runbook', succeeded: false, error: 'Conflict on doc-b' },
    { key: 'doc-c', name: 'Release notes', succeeded: true },
  ])
  assert.equal(h.state.refreshes.length, 1)
})

test('requestStop finishes the in-flight mutation, skips remaining items, keeps skipped and failed items selected, and resets in finally', async () => {
  const h = fixture([
    { key: 'doc-a', name: 'Doc A', version: 1 },
    { key: 'doc-b', name: 'Doc B', version: 1 },
    { key: 'doc-c', name: 'Doc C', version: 1 },
    { key: 'doc-d', name: 'Doc D', version: 1 },
  ])

  // Calling requestStop while idle is a safe no-op.
  h.action.requestStop()
  assert.equal(h.action.stopping.value, false)

  const confirmGate = deferred()
  const m1 = deferred()
  const m2 = deferred()
  h.state.confirm = () => confirmGate.promise
  h.state.mutation = (_context, item) => {
    if (item.key === 'doc-a') return m1.promise
    if (item.key === 'doc-b') return m2.promise
    return Promise.resolve(true)
  }

  h.action.selectedKeys.value = ['doc-a', 'doc-b', 'doc-c', 'doc-d']
  const pending = h.action.run()
  await flushMicrotasks()

  // Calling requestStop while confirmation is pending (busy === false) is also a no-op.
  assert.equal(h.action.busy.value, false)
  assert.equal(h.action.locked.value, true)
  h.action.requestStop()
  assert.equal(h.action.stopping.value, false)

  confirmGate.resolve(true)
  await flushMicrotasks()
  assert.equal(h.action.busy.value, true)
  assert.equal(h.action.activeKey.value, 'doc-a')

  // doc-a fails, doc-b starts in-flight.
  h.state.currentError = 'Protected'
  m1.resolve(false)
  await flushMicrotasks()
  assert.equal(h.action.activeKey.value, 'doc-b')
  assert.deepEqual(h.action.progress.value, { done: 1, total: 4 })

  // Request stop while doc-b is in-flight.
  h.action.requestStop()
  assert.equal(h.action.stopping.value, true)
  assert.equal(h.action.activeKey.value, 'doc-b', 'in-flight item stays active until it resolves')

  // doc-b finishes cleanly; doc-c and doc-d must be skipped.
  m2.resolve(true)
  await pending

  assert.deepEqual(h.state.mutations, ['doc-a', 'doc-b'])
  assert.deepEqual(h.action.selectedKeys.value, ['doc-a', 'doc-c', 'doc-d'], 'failed and skipped items stay selected')
  assert.deepEqual(h.action.outcomes.value, [
    { key: 'doc-a', name: 'Doc A', succeeded: false, error: 'Protected' },
    { key: 'doc-b', name: 'Doc B', succeeded: true },
  ])
  assert.equal(h.state.refreshes.length, 1, 'refresh still runs because doc-b succeeded')
  assert.equal(h.action.busy.value, false)
  assert.equal(h.action.stopping.value, false)
  assert.equal(h.action.activeKey.value, null)
  assert.equal(h.action.progress.value, null)
})

test('useBulkAction cancels cleanly on scope transition and revalidates item snapshots before mutating', async () => {
  const h = fixture()
  const confirmGate = deferred()
  h.state.confirm = () => confirmGate.promise
  h.action.selectedKeys.value = ['doc-a', 'doc-b']

  const pending = h.action.run()
  await flushMicrotasks()
  h.state.items.set('doc-b', { key: 'doc-b', name: 'Runbook', version: 2 })
  confirmGate.resolve(true)
  await pending

  assert.deepEqual(h.state.mutations, [])
  assert.equal(h.action.outcomes.value.length, 1)
  assert.match(h.action.outcomes.value[0].error, /changed while confirmation was open/)
  assert.equal(h.action.progress.value, null)
  assert.equal(h.action.activeKey.value, null)

  // Scope transition during in-flight mutation retires the run and clears reactive state.
  h.state.confirm = null
  const inFlight = deferred()
  h.state.mutation = () => inFlight.promise
  h.action.selectedKeys.value = ['doc-a', 'doc-c']
  const second = h.action.run()
  await flushMicrotasks()
  assert.equal(h.action.activeKey.value, 'doc-a')

  h.scope.generation++
  h.action.resetSelection()
  inFlight.resolve(true)
  await second

  assert.deepEqual(h.state.mutations, ['doc-a'])
  assert.equal(h.state.refreshes.length, 0)
  assert.equal(h.action.progress.value, null)
  assert.equal(h.action.activeKey.value, null)
  assert.equal(h.action.stopping.value, false)
})
