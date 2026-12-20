import assert from 'node:assert/strict'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import vue from '@vitejs/plugin-vue'
import { createServer } from 'vite'
import { createRenderer, createSSRApp, defineComponent, h, nextTick, ref, ssrContextKey } from 'vue'
import { renderToString } from 'vue/server-renderer'

function createMemoryStorage() {
  const map = new Map()
  return {
    map,
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => { map.set(key, String(value)) },
    removeItem: (key) => { map.delete(key) },
    clear: () => { map.clear() },
  }
}

const storage = createMemoryStorage()
const previousLocalStorage = globalThis.localStorage
globalThis.localStorage = storage

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-sort-preference'),
  configFile: false,
  logLevel: 'error',
  optimizeDeps: { noDiscovery: true },
  plugins: [vue()],
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})

test.after(async () => {
  await vite.close()
  if (previousLocalStorage === undefined) delete globalThis.localStorage
  else globalThis.localStorage = previousLocalStorage
})

test.beforeEach(() => {
  storage.clear()
})

const sortPref = await vite.ssrLoadModule('/src/portalkit/sortPreference.ts')
const layoutPref = await vite.ssrLoadModule('/src/portalkit/layoutPreference.ts')
const ResourceTable = (await vite.ssrLoadModule('/src/portalkit/ResourceTable.vue')).default
const ReactiveResourceTable = { ...ResourceTable, render: () => null }

test('readSortPreference and writeSortPreference round-trip valid sorts', () => {
  const key = 'railgrid:test:documents:sort'
  assert.equal(sortPref.readSortPreference(key), null)

  sortPref.writeSortPreference(key, { key: 'updatedAt', direction: 'desc' })
  assert.equal(storage.getItem(key), JSON.stringify({ key: 'updatedAt', direction: 'desc' }))
  assert.deepEqual(sortPref.readSortPreference(key), { key: 'updatedAt', direction: 'desc' })
})

test('parseSortPreference rejects malformed, non-object, empty-key, and invalid-direction payloads', () => {
  assert.equal(sortPref.parseSortPreference(null), null)
  assert.equal(sortPref.parseSortPreference(''), null)
  assert.equal(sortPref.parseSortPreference('{not json'), null)
  assert.equal(sortPref.parseSortPreference('null'), null)
  assert.equal(sortPref.parseSortPreference('[]'), null)
  assert.equal(sortPref.parseSortPreference('"name"'), null)
  assert.equal(sortPref.parseSortPreference(JSON.stringify({ key: '', direction: 'asc' })), null)
  assert.equal(sortPref.parseSortPreference(JSON.stringify({ key: 123, direction: 'asc' })), null)
  assert.equal(sortPref.parseSortPreference(JSON.stringify({ key: 'name', direction: 'up' })), null)
  assert.equal(sortPref.parseSortPreference(JSON.stringify({ key: 'name' })), null)
  assert.equal(sortPref.isTableSortDirection('asc'), true)
  assert.equal(sortPref.isTableSortDirection('desc'), true)
  assert.equal(sortPref.isTableSortDirection('up'), false)
  assert.equal(sortPref.isTableSort({ key: 'name', direction: 'asc' }), true)
  assert.equal(sortPref.isTableSort({ key: '', direction: 'asc' }), false)
})

test('readSortPreference enforces allowedKeys as array and Set', () => {
  const key = 'railgrid:test:allowed:sort'
  const fallback = { key: 'title', direction: 'asc' }
  sortPref.writeSortPreference(key, { key: 'updatedAt', direction: 'desc' })

  assert.deepEqual(sortPref.readSortPreference(key, fallback, { allowedKeys: ['title', 'updatedAt'] }), { key: 'updatedAt', direction: 'desc' })
  assert.deepEqual(sortPref.readSortPreference(key, fallback, { allowedKeys: new Set(['title', 'updatedAt']) }), { key: 'updatedAt', direction: 'desc' })
  assert.deepEqual(sortPref.readSortPreference(key, fallback, { allowedKeys: ['title', 'owner'] }), { key: 'title', direction: 'asc' })
  assert.deepEqual(sortPref.readSortPreference(key, fallback, { allowedKeys: new Set(['title']) }), { key: 'title', direction: 'asc' })
})

test('writeSortPreference(key, null) removes the stored entry', () => {
  const key = 'railgrid:test:remove:sort'
  sortPref.writeSortPreference(key, { key: 'name', direction: 'asc' })
  assert.notEqual(storage.getItem(key), null)

  sortPref.writeSortPreference(key, null)
  assert.equal(storage.getItem(key), null)
})

test('readSortPreference clones fallback objects so callers cannot mutate shared defaults', () => {
  const fallback = { key: 'name', direction: 'asc' }
  const result = sortPref.readSortPreference('railgrid:test:missing:sort', fallback)
  assert.deepEqual(result, fallback)
  assert.notEqual(result, fallback)
  result.direction = 'desc'
  assert.equal(fallback.direction, 'asc')
})

test('empty, whitespace, or non-string keys are no-ops and padded keys are trimmed', () => {
  const fallback = { key: 'name', direction: 'asc' }
  sortPref.writeSortPreference('', { key: 'updatedAt', direction: 'desc' })
  sortPref.writeSortPreference('   ', { key: 'updatedAt', direction: 'desc' })
  sortPref.writeSortPreference(null, { key: 'updatedAt', direction: 'desc' })
  assert.equal(storage.map.size, 0)

  const fromEmpty = sortPref.readSortPreference('   ', fallback)
  assert.deepEqual(fromEmpty, fallback)
  assert.notEqual(fromEmpty, fallback)

  const fromNonString = sortPref.readSortPreference(undefined, fallback)
  assert.deepEqual(fromNonString, fallback)
  assert.notEqual(fromNonString, fallback)

  sortPref.writeSortPreference('  railgrid:test:trimmed:sort  ', { key: 'updatedAt', direction: 'desc' })
  assert.equal(storage.getItem('railgrid:test:trimmed:sort'), JSON.stringify({ key: 'updatedAt', direction: 'desc' }))
  assert.equal(storage.getItem('  railgrid:test:trimmed:sort  '), null)
  assert.deepEqual(sortPref.readSortPreference('  railgrid:test:trimmed:sort  '), { key: 'updatedAt', direction: 'desc' })
  sortPref.writeSortPreference('  railgrid:test:trimmed:sort  ', null)
  assert.equal(storage.getItem('railgrid:test:trimmed:sort'), null)
})

test('resolveStorage falls back cleanly when window is undefined or storage is missing', () => {
  assert.equal(globalThis.window, undefined)
  const key = 'railgrid:test:ssr-storage:sort'
  const fallback = { key: 'name', direction: 'asc' }

  sortPref.writeSortPreference(key, { key: 'updatedAt', direction: 'desc' })
  assert.deepEqual(sortPref.readSortPreference(key, fallback), { key: 'updatedAt', direction: 'desc' })

  assert.deepEqual(sortPref.readSortPreference(key, fallback, { storage: null }), fallback)
  assert.doesNotThrow(() => sortPref.writeSortPreference(key, { key: 'name', direction: 'desc' }, null))

  const saved = globalThis.localStorage
  delete globalThis.localStorage
  try {
    assert.deepEqual(sortPref.readSortPreference(key, fallback), fallback)
    assert.doesNotThrow(() => sortPref.writeSortPreference(key, { key: 'name', direction: 'desc' }))
  } finally {
    globalThis.localStorage = saved
  }
})

test('storage errors are swallowed safely on read and write', () => {
  const throwingStorage = {
    getItem() { throw new Error('blocked') },
    setItem() { throw new Error('quota exceeded') },
    removeItem() { throw new Error('blocked') },
  }
  const fallback = { key: 'name', direction: 'asc' }
  assert.deepEqual(sortPref.readSortPreference('railgrid:test:err:sort', fallback, { storage: throwingStorage }), fallback)
  assert.doesNotThrow(() => sortPref.writeSortPreference('railgrid:test:err:sort', { key: 'name', direction: 'desc' }, throwingStorage))
  assert.doesNotThrow(() => sortPref.writeSortPreference('railgrid:test:err:sort', null, throwingStorage))
})

function rowNamesFromHtml(html) {
  const cleaned = html.replace(/<!--[\s\S]*?-->/g, '')
  return [...cleaned.matchAll(/<tbody[\s\S]*?<\/tbody>/g)]
    .flatMap(section => [...section[0].matchAll(/class="k-table__primary-value"[^>]*>([^<]+)<\/span>/g)].map(m => m[1].trim()))
    .filter(text => ['Alpha', 'Beta', 'Gamma'].includes(text))
}

function headingAriaSort(html, label) {
  const re = new RegExp(`<th[^>]*aria-label="${label}"[^>]*>`)
  const tag = html.match(re)?.[0] ?? ''
  return tag.match(/aria-sort="([^"]+)"/)?.[1] ?? null
}

function createNoopRenderer() {
  const noop = () => {}
  const makeNode = (type) => ({ type, children: [], parentNode: null, props: {} })
  return createRenderer({
    patchProp: (el, key, _prev, next) => { el.props[key] = next },
    insert: (child, parent) => { child.parentNode = parent; parent.children.push(child) },
    remove: (child) => {
      if (!child.parentNode) return
      const i = child.parentNode.children.indexOf(child)
      if (i >= 0) child.parentNode.children.splice(i, 1)
    },
    createElement: (tag) => makeNode(tag),
    createText: (text) => makeNode('#text:' + text),
    createComment: (text) => makeNode('#comment:' + text),
    setText: noop,
    setElementText: noop,
    parentNode: (node) => node.parentNode,
    nextSibling: () => null,
    querySelector: () => null,
    setScopeId: noop,
    cloneNode: (node) => makeNode(node.type),
  })
}

function mountReactive(Wrapper) {
  const prevWindow = globalThis.window
  const prevDocument = globalThis.document
  globalThis.window = {
    localStorage: storage,
    addEventListener: () => {},
    removeEventListener: () => {},
    requestAnimationFrame: (cb) => setTimeout(cb, 0),
    cancelAnimationFrame: (id) => clearTimeout(id),
  }
  globalThis.document = {
    activeElement: null,
    body: null,
  }
  let tableState
  const renderer = createNoopRenderer()
  const app = renderer.createApp(Wrapper)
  app.provide(ssrContextKey, { modules: new Set() })
  app.mixin({
    created() {
      if (this.$.type === ReactiveResourceTable) tableState = this.$.setupState
    },
  })
  const root = { type: 'root', children: [], parentNode: null, props: {} }
  const restoreGlobals = () => {
    if (prevWindow === undefined) delete globalThis.window
    else globalThis.window = prevWindow
    if (prevDocument === undefined) delete globalThis.document
    else globalThis.document = prevDocument
  }
  try {
    app.mount(root)
  } catch (error) {
    restoreGlobals()
    throw error
  }
  return {
    get tableState() { return tableState },
    unmount: () => {
      try {
        app.unmount()
      } finally {
        restoreGlobals()
      }
    },
  }
}

async function renderTable(props, { capture } = {}) {
  const app = createSSRApp(ResourceTable, props)
  if (capture) {
    app.mixin({
      created() {
        if (this.$.parent === null) capture(this.$.setupState)
      },
    })
  }
  const html = await renderToString(app)
  return html
}

const baseColumns = [
  { key: 'name', label: 'Name', primary: true, sortable: true },
  { key: 'updated', label: 'Updated', sortable: true },
]
const sampleRows = [
  { id: '1', name: 'Beta', updated: '2026-02-01' },
  { id: '2', name: 'Alpha', updated: '2026-03-01' },
  { id: '3', name: 'Gamma', updated: '2026-01-01' },
]

test('ResourceTable restores saved sort preference from localStorage on initial render', async () => {
  const key = 'railgrid:test:table-restore:sort'
  storage.setItem(key, JSON.stringify({ key: 'updated', direction: 'desc' }))

  const html = await renderTable({
    columns: baseColumns,
    rows: sampleRows,
    rowKey: 'id',
    loaded: true,
    defaultSort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  })

  assert.equal(headingAriaSort(html, 'Updated'), 'descending')
  assert.equal(headingAriaSort(html, 'Name'), null)
  assert.deepEqual(rowNamesFromHtml(html), ['Alpha', 'Beta', 'Gamma'])
})

test('ResourceTable writes toggled sort to localStorage and restores it on a fresh render', async () => {
  const key = 'railgrid:test:table-persist:sort'
  let tableState
  await renderTable({
    columns: baseColumns,
    rows: sampleRows,
    rowKey: 'id',
    loaded: true,
    defaultSort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  }, { capture: state => { tableState = state } })

  tableState.toggleSort(baseColumns[1])
  assert.deepEqual(JSON.parse(storage.getItem(key)), { key: 'updated', direction: 'asc' })

  tableState.toggleSort(baseColumns[1])
  assert.deepEqual(JSON.parse(storage.getItem(key)), { key: 'updated', direction: 'desc' })

  const nextHtml = await renderTable({
    columns: baseColumns,
    rows: sampleRows,
    rowKey: 'id',
    loaded: true,
    defaultSort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  })
  assert.equal(headingAriaSort(nextHtml, 'Updated'), 'descending')
  assert.deepEqual(rowNamesFromHtml(nextHtml), ['Alpha', 'Beta', 'Gamma'])
})

test('ResourceTable falls back to defaultSort for stale column keys without overwriting storage and activates reactively', async () => {
  const key = 'railgrid:test:table-stale:sort'
  const raw = JSON.stringify({ key: 'lastEdited', direction: 'desc' })
  storage.setItem(key, raw)

  const columns = ref([{ key: 'name', label: 'Name', primary: true, sortable: true }])
  const rows = [
    { id: '1', name: 'Beta', lastEdited: '2026-02-01' },
    { id: '2', name: 'Alpha', lastEdited: '2026-03-01' },
    { id: '3', name: 'Gamma', lastEdited: '2026-01-01' },
  ]
  const Wrapper = defineComponent({
    setup() {
      return () => h(ReactiveResourceTable, {
        columns: columns.value,
        rows,
        rowKey: 'id',
        loaded: true,
        defaultSort: { key: 'name', direction: 'asc' },
        sortPreferenceKey: key,
      })
    },
  })

  const initialHtml = await renderTable({
    columns: columns.value,
    rows,
    rowKey: 'id',
    loaded: true,
    defaultSort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  })
  assert.equal(headingAriaSort(initialHtml, 'Name'), 'ascending')

  const mounted = mountReactive(Wrapper)
  try {
    assert.deepEqual(mounted.tableState.currentSort, { key: 'name', direction: 'asc' })
    assert.equal(storage.getItem(key), raw)

    columns.value = [
      { key: 'name', label: 'Name', primary: true, sortable: true },
      { key: 'lastEdited', label: 'Last edited', sortable: true },
    ]
    await nextTick()
    assert.deepEqual(mounted.tableState.currentSort, { key: 'lastEdited', direction: 'desc' })
    assert.equal(storage.getItem(key), raw)
  } finally {
    mounted.unmount()
  }
})

test('ResourceTable reloads stored sort when sortPreferenceKey changes', async () => {
  storage.setItem('railgrid:test:key-a:sort', JSON.stringify({ key: 'name', direction: 'asc' }))
  storage.setItem('railgrid:test:key-b:sort', JSON.stringify({ key: 'updated', direction: 'desc' }))

  const activeKey = ref('railgrid:test:key-a:sort')
  const Wrapper = defineComponent({
    setup() {
      return () => h(ReactiveResourceTable, {
        columns: baseColumns,
        rows: sampleRows,
        rowKey: 'id',
        loaded: true,
        defaultSort: { key: 'name', direction: 'asc' },
        sortPreferenceKey: activeKey.value,
      })
    },
  })

  const mounted = mountReactive(Wrapper)
  try {
    assert.deepEqual(mounted.tableState.currentSort, { key: 'name', direction: 'asc' })

    activeKey.value = 'railgrid:test:key-b:sort'
    await nextTick()
    assert.deepEqual(mounted.tableState.currentSort, { key: 'updated', direction: 'desc' })
  } finally {
    mounted.unmount()
  }
})

test('controlled ResourceTable ignores sortPreferenceKey and leaves storage untouched', async () => {
  const key = 'railgrid:test:table-controlled:sort'
  const stored = JSON.stringify({ key: 'updated', direction: 'desc' })
  storage.setItem(key, stored)

  let tableState
  const html = await renderTable({
    columns: baseColumns,
    rows: sampleRows,
    rowKey: 'id',
    loaded: true,
    sort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  }, { capture: state => { tableState = state } })

  assert.equal(headingAriaSort(html, 'Name'), 'ascending')
  assert.equal(headingAriaSort(html, 'Updated'), null)

  tableState.toggleSort(baseColumns[1])
  assert.equal(storage.getItem(key), stored)
})

test('server-paginated ResourceTable ignores sortPreferenceKey so parent stays in sync', async () => {
  const key = 'railgrid:test:table-server:sort'
  const stored = JSON.stringify({ key: 'updated', direction: 'desc' })
  storage.setItem(key, stored)

  let tableState
  const html = await renderTable({
    columns: baseColumns,
    rows: sampleRows,
    rowKey: 'id',
    loaded: true,
    paginationMode: 'server',
    defaultSort: { key: 'name', direction: 'asc' },
    sortPreferenceKey: key,
  }, { capture: state => { tableState = state } })

  assert.equal(headingAriaSort(html, 'Name'), 'ascending')
  assert.equal(headingAriaSort(html, 'Updated'), null)

  tableState.toggleSort(baseColumns[1])
  assert.equal(storage.getItem(key), stored)
})

test('layoutPreference uses the shared preference storage helper safely', () => {
  const key = 'railgrid:test:layout'
  assert.equal(layoutPref.readLayoutPreference(key), 'grid')
  layoutPref.writeLayoutPreference(key, 'list')
  assert.equal(layoutPref.readLayoutPreference(key), 'list')

  const throwingStorage = {
    getItem() { throw new Error('blocked') },
    setItem() { throw new Error('quota exceeded') },
  }
  assert.equal(layoutPref.readLayoutPreference(key, throwingStorage), 'grid')
  assert.doesNotThrow(() => layoutPref.writeLayoutPreference(key, 'list', throwingStorage))
})
