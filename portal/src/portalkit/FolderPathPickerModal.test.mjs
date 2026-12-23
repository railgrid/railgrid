import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const scripts = [...source.matchAll(/<script[^>]*>([\s\S]*?)<\/script>/g)]
  const setupScript = scripts.find(m => m[0].includes('setup'))?.[1] ?? ''
  const withoutImports = setupScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText.replace(/^export \{\};?\s*$/gm, '')
  return { source, script: setupScript, compiled }
}

const pickerSFC = splitSFC('./FolderPathPickerModal.vue')

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function sleep(ms) {
  return new Promise(resolve => setTimeout(resolve, ms))
}

function mountPickerScript(initialProps = {}) {
  const emitted = []
  const props = reactive({
    open: true,
    browseSupported: true,
    browse: async () => ({ roots: ['/repos'], path: '/repos', parent: '/', entries: [] }),
    existingPaths: [],
    ...initialProps,
  })
  const emit = (event, ...args) => {
    emitted.push({ event, args })
  }
  const onMounted = () => {}
  const onBeforeUnmount = () => {}

  const body = pickerSFC.compiled
    .replace(/\bconst props = defineProps\(\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'props', 'emit',
    `${body}
    return {
      inputPath,
      loadedDir,
      parentDir,
      entries,
      loading,
      pendingRowKey,
      error,
      activeIndex,
      visibleRows,
      onRowClick,
      onRowDblClick,
      confirmCurrentInput,
      onInputKeydown,
      openDirectory,
    }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    props, emit,
  )

  return { ...state, emitted, props }
}

const rootListing = {
  roots: ['/repos'],
  path: '/repos',
  parent: '/',
  entries: [
    { name: 'alpha', path: '/repos/alpha', isGitRepo: true },
    { name: 'beta', path: '/repos/beta', isGitRepo: false },
  ],
}

const alphaListing = {
  roots: ['/repos'],
  path: '/repos/alpha',
  parent: '/repos',
  entries: [
    { name: 'src', path: '/repos/alpha/src', isGitRepo: false },
  ],
}

const betaListing = {
  roots: ['/repos'],
  path: '/repos/beta',
  parent: '/repos',
  entries: [
    { name: 'docs', path: '/repos/beta/docs', isGitRepo: false },
  ],
}

test('FolderPathPickerModal shows immediate pending/loading feedback and starts browse at t=0ms on click', async () => {
  const calls = []
  const alphaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      calls.push(path ?? '')
      if (!path) return Promise.resolve(rootListing)
      if (path === '/repos/alpha') return alphaDeferred.promise
      return Promise.resolve(rootListing)
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  assert.ok(alphaIdx >= 0)
  const alphaRow = p.visibleRows.value[alphaIdx]

  p.onRowClick(alphaRow, alphaIdx, { detail: 1 })
  // Immediate feedback at t=0ms before the 180ms double-click window elapses.
  assert.equal(p.pendingRowKey.value, '/repos/alpha')
  assert.equal(p.loading.value, true)
  assert.equal(p.activeIndex.value, alphaIdx)
  assert.deepEqual(calls, ['', '/repos/alpha'])

  // Wait past the double-click window while browse is still in flight.
  await sleep(220)
  assert.equal(p.inputPath.value, '/repos/alpha/')
  assert.equal(p.loading.value, true)
  assert.equal(p.pendingRowKey.value, '/repos/alpha')

  alphaDeferred.resolve(alphaListing)
  await sleep(0)
  await nextTick()

  assert.equal(p.loadedDir.value, '/repos/alpha')
  assert.equal(p.inputPath.value, '/repos/alpha/')
  assert.equal(p.entries.value[0].name, 'src')
  assert.equal(p.loading.value, false)
  assert.equal(p.pendingRowKey.value, null)
})

test('FolderPathPickerModal double-click cancels in-flight navigation and emits select', async () => {
  const alphaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      if (!path) return Promise.resolve(rootListing)
      return alphaDeferred.promise
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  const alphaRow = p.visibleRows.value[alphaIdx]

  p.onRowClick(alphaRow, alphaIdx, { detail: 1 })
  assert.equal(p.loading.value, true)
  assert.equal(p.pendingRowKey.value, '/repos/alpha')

  // Double-click within the 180ms window cancels the navigation and selects the folder.
  p.onRowClick(alphaRow, alphaIdx, { detail: 2 })
  p.onRowDblClick(alphaRow)

  assert.equal(p.loading.value, false)
  assert.equal(p.pendingRowKey.value, null)
  assert.deepEqual(p.emitted, [{ event: 'select', args: ['/repos/alpha', true] }])

  // Late response from the cancelled browse must not mutate state.
  alphaDeferred.resolve(alphaListing)
  await sleep(220)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos')
})

test('FolderPathPickerModal deduplicates repeated clicks on the same loading folder', async () => {
  const calls = []
  const alphaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      calls.push(path ?? '')
      if (!path) return Promise.resolve(rootListing)
      return alphaDeferred.promise
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  const alphaRow = p.visibleRows.value[alphaIdx]

  p.onRowClick(alphaRow, alphaIdx, { detail: 1 })
  p.onRowClick(alphaRow, alphaIdx, { detail: 1 })
  assert.deepEqual(calls, ['', '/repos/alpha'])
  assert.equal(p.loading.value, true)
  assert.equal(p.pendingRowKey.value, '/repos/alpha')

  alphaDeferred.resolve(alphaListing)
  await sleep(220)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos/alpha')
})

test('FolderPathPickerModal switches pending target cleanly and ignores stale browse response', async () => {
  const alphaDeferred = deferred()
  const betaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      if (!path) return Promise.resolve(rootListing)
      if (path === '/repos/alpha') return alphaDeferred.promise
      if (path === '/repos/beta') return betaDeferred.promise
      return Promise.resolve(rootListing)
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  const betaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/beta')

  p.onRowClick(p.visibleRows.value[alphaIdx], alphaIdx, { detail: 1 })
  assert.equal(p.pendingRowKey.value, '/repos/alpha')

  p.onRowClick(p.visibleRows.value[betaIdx], betaIdx, { detail: 1 })
  assert.equal(p.pendingRowKey.value, '/repos/beta')

  betaDeferred.resolve(betaListing)
  await sleep(220)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos/beta')
  assert.equal(p.entries.value[0].name, 'docs')

  // Late response from folder A must be ignored.
  alphaDeferred.resolve(alphaListing)
  await sleep(0)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos/beta')
  assert.equal(p.entries.value[0].name, 'docs')
})

test('FolderPathPickerModal navigates parent instantly from cache and clears cache on reopen', async () => {
  const calls = []
  const p = mountPickerScript({
    browse: async (path) => {
      calls.push(path ?? '')
      if (!path || path === '/repos') return rootListing
      if (path === '/repos/alpha') return alphaListing
      return rootListing
    },
  })
  await nextTick()
  await sleep(0)
  assert.deepEqual(calls, [''])

  // Open alpha (cache miss).
  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  p.onRowClick(p.visibleRows.value[alphaIdx], alphaIdx, { detail: 1 })
  await sleep(220)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos/alpha')
  assert.deepEqual(calls, ['', '/repos/alpha'])

  // Navigate up via '..' — instant (0ms) and served from cache without a new browse call.
  const parentIdx = p.visibleRows.value.findIndex(r => r.isParent)
  assert.ok(parentIdx >= 0)
  p.onRowClick(p.visibleRows.value[parentIdx], parentIdx, { detail: 1 })
  assert.equal(p.loadedDir.value, '/repos')
  assert.equal(p.inputPath.value, '/repos/')
  assert.equal(p.loading.value, false)
  assert.deepEqual(calls, ['', '/repos/alpha'])

  // Reopening clears the session cache.
  p.props.open = false
  await nextTick()
  p.props.open = true
  await nextTick()
  await sleep(0)
  assert.deepEqual(calls, ['', '/repos/alpha', ''])
})

test('FolderPathPickerModal allows OK to select immediately after inputPath updates while browse is still pending', async () => {
  const alphaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      if (!path) return Promise.resolve(rootListing)
      return alphaDeferred.promise
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  p.onRowClick(p.visibleRows.value[alphaIdx], alphaIdx, { detail: 1 })
  await sleep(220)

  // Path bar updated even though remote listing hasn't finished yet.
  assert.equal(p.inputPath.value, '/repos/alpha/')
  assert.equal(p.loading.value, true)

  p.confirmCurrentInput()
  assert.deepEqual(p.emitted, [{ event: 'select', args: ['/repos/alpha', true] }])
  assert.equal(p.loading.value, false)
  assert.equal(p.pendingRowKey.value, null)

  alphaDeferred.resolve(alphaListing)
  await sleep(0)
})

test('FolderPathPickerModal preserves typed filter suffix when loading directory from input', async () => {
  const slashListing = {
    roots: ['/'],
    path: '/',
    parent: '',
    entries: [{ name: 'repos', path: '/repos', isGitRepo: false }],
  }
  const calls = []
  const p = mountPickerScript({
    browse: async (path) => {
      calls.push(path ?? '')
      if (!path) return slashListing
      if (path === '/repos') return rootListing
      return slashListing
    },
  })
  await nextTick()
  await sleep(0)
  assert.equal(p.loadedDir.value, '/')

  // Simulate user typing '/repos/al' while browsing '/'.
  p.inputPath.value = '/repos/al'
  await nextTick()
  await sleep(180)
  await nextTick()

  assert.equal(p.loadedDir.value, '/repos')
  assert.equal(p.inputPath.value, '/repos/al')
  assert.deepEqual(calls, ['', '/repos'])
  assert.deepEqual(p.visibleRows.value.map(r => r.label), ['alpha'])
})

test('FolderPathPickerModal cancels in-flight clicked browse when user edits input to filter current directory', async () => {
  const alphaDeferred = deferred()
  const p = mountPickerScript({
    browse: (path) => {
      if (!path) return Promise.resolve(rootListing)
      return alphaDeferred.promise
    },
  })
  await nextTick()
  await sleep(0)

  const alphaIdx = p.visibleRows.value.findIndex(r => r.key === '/repos/alpha')
  p.onRowClick(p.visibleRows.value[alphaIdx], alphaIdx, { detail: 1 })
  assert.equal(p.loading.value, true)
  assert.equal(p.pendingRowKey.value, '/repos/alpha')

  // User starts typing a filter in the current directory while alpha is still loading.
  p.inputPath.value = '/repos/b'
  await nextTick()

  assert.equal(p.loading.value, false)
  assert.equal(p.pendingRowKey.value, null)

  // Late response from alpha must not overwrite the directory being filtered.
  alphaDeferred.resolve(alphaListing)
  await sleep(220)
  await nextTick()

  assert.equal(p.loadedDir.value, '/repos')
  assert.equal(p.inputPath.value, '/repos/b')
  assert.deepEqual(p.visibleRows.value.map(r => r.label), ['beta'])
})

test('FolderPathPickerModal clears inputPath when navigating up to multi-root list', async () => {
  const multiRootListing = {
    roots: ['/repos', '/other'],
    path: '',
    parent: '',
    entries: [
      { name: 'repos', path: '/repos', isGitRepo: false },
      { name: 'other', path: '/other', isGitRepo: false },
    ],
  }
  const multiRootChild = {
    roots: ['/repos', '/other'],
    path: '/repos',
    parent: '',
    entries: [{ name: 'alpha', path: '/repos/alpha', isGitRepo: true }],
  }
  const p = mountPickerScript({
    browse: async (path) => {
      if (!path) return multiRootListing
      if (path === '/repos') return multiRootChild
      return multiRootListing
    },
  })
  await nextTick()
  await sleep(0)

  // Open /repos
  const reposIdx = p.visibleRows.value.findIndex(r => r.key === '/repos')
  p.onRowClick(p.visibleRows.value[reposIdx], reposIdx, { detail: 1 })
  await sleep(220)
  await nextTick()
  assert.equal(p.loadedDir.value, '/repos')
  assert.equal(p.inputPath.value, '/repos/')

  // Go up via '..' to multi-root list (path: '', parent: '').
  const parentIdx = p.visibleRows.value.findIndex(r => r.isParent)
  assert.ok(parentIdx >= 0)
  p.onRowClick(p.visibleRows.value[parentIdx], parentIdx, { detail: 1 })
  await nextTick()

  assert.equal(p.loadedDir.value, '')
  assert.equal(p.inputPath.value, '')
})
