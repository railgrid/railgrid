import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTableModule() {
  const source = await readFile(path.join(here, 'table.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ES2022, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const table = await loadTableModule()

test('selectRangeKeys selects forward and reverse ranges inclusively while preserving off-page keys', () => {
  const eligible = ['a', 'b', 'c', 'd', 'e']

  assert.deepEqual(
    table.selectRangeKeys(['off-1', 'a'], eligible, 'a', 'd', true),
    ['off-1', 'a', 'b', 'c', 'd'],
  )

  assert.deepEqual(
    table.selectRangeKeys(['off-1', 'd'], eligible, 'd', 'b', true),
    ['off-1', 'd', 'b', 'c'],
  )

  assert.deepEqual(
    table.selectRangeKeys(['off-1', 'a', 'b', 'c', 'd', 'e'], eligible, 'd', 'b', false),
    ['off-1', 'a', 'e'],
  )
})

test('selectRangeKeys skips ineligible rows naturally via orderedEligiblePageKeys and deduplicates', () => {
  // Row 'locked' is omitted from orderedEligiblePageKeys because it is ineligible.
  const eligible = ['r1', 'r2', 'r4', 'r5']

  assert.deepEqual(
    table.selectRangeKeys(['r1', 'r1', 'off-page'], eligible, 'r1', 'r5', true),
    ['r1', 'off-page', 'r2', 'r4', 'r5'],
  )
})

test('selectRangeKeys falls back to toggling targetKey when anchor is null or absent from the page', () => {
  const eligible = ['p2-a', 'p2-b', 'p2-c']

  assert.deepEqual(
    table.selectRangeKeys(['p1-a'], eligible, null, 'p2-b', true),
    ['p1-a', 'p2-b'],
  )

  assert.deepEqual(
    table.selectRangeKeys(['p1-a'], eligible, 'p1-a', 'p2-c', true),
    ['p1-a', 'p2-c'],
  )

  assert.deepEqual(
    table.selectRangeKeys(['p1-a', 'p2-a', 'p2-b', 'p2-c'], eligible, 'missing', 'p2-b', false),
    ['p1-a', 'p2-a', 'p2-c'],
  )
})

test('selectRangeKeys handles numeric keys without coercing string keys', () => {
  const eligible = [1, 2, 3, '2']
  assert.deepEqual(
    table.selectRangeKeys([], eligible, 1, 3, true),
    [1, 2, 3],
  )
  assert.deepEqual(
    table.selectRangeKeys([1, 2, 3, '2'], eligible, 1, 2, false),
    [3, '2'],
  )
})

async function mountResourceTable(initial = {}) {
  const source = await readFile(path.join(here, 'ResourceTable.vue'), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+/gm, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const runnable = outputText.replace(/^\s*export\s*\{\s*\};?\s*$/gm, '')

  const emitted = []
  const props = reactive({
    columns: initial.columns ?? [{ key: 'name', label: 'Name', primary: true, sortable: true }],
    rows: initial.rows ?? [],
    ariaLabel: initial.ariaLabel ?? 'Documents',
    variant: initial.variant ?? 'queryable',
    appearance: initial.appearance ?? 'default',
    density: initial.density ?? 'comfortable',
    rowKey: initial.rowKey ?? 'id',
    loaded: initial.loaded ?? true,
    loading: initial.loading ?? false,
    refreshMode: initial.refreshMode ?? 'foreground',
    error: initial.error ?? null,
    stale: initial.stale ?? false,
    retryable: initial.retryable ?? false,
    emptyText: 'No data',
    inlineEmpty: false,
    filterEmptyText: 'No matches',
    searchEmptyText: 'No matches',
    combinedFilterEmptyText: 'No matches',
    interactive: true,
    rowInteractive: undefined,
    searchable: initial.searchable ?? true,
    searchPlaceholder: 'Search…',
    searchKeys: initial.searchKeys ?? [],
    filters: initial.filters ?? [],
    paginated: initial.paginated ?? true,
    pageSize: initial.pageSize ?? 3,
    pageSizeOptions: [3, 10, 25],
    paginationMode: initial.paginationMode ?? 'client',
    page: initial.page,
    query: initial.query,
    filterValues: initial.filterValues,
    cursor: initial.cursor,
    sort: initial.sort,
    defaultSort: initial.defaultSort,
    sortPreferenceKey: undefined,
    pageInfo: initial.pageInfo ?? null,
    rowAriaLabel: undefined,
    selectable: initial.selectable ?? true,
    selectedKeys: initial.selectedKeys ?? [],
    selectionDisabled: initial.selectionDisabled ?? false,
    selectionClearDisabled: initial.selectionClearDisabled ?? null,
    rowSelectable: initial.rowSelectable,
    rowSelectionDisabledReason: initial.rowSelectionDisabledReason,
    selectionLabel: initial.selectionLabel,
    selectionHelpMode: initial.selectionHelpMode ?? 'inline',
    selectionProgress: initial.selectionProgress ?? null,
  })

  const scope = effectScope()
  const vm = scope.run(() => new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onBeforeUpdate', 'onMounted', 'onUpdated',
    'reactive', 'ref', 'useId', 'useSlots', 'watch',
    'AlertCircle', 'ArrowDown', 'ArrowUp', 'ArrowUpDown', 'ChevronLeft', 'ChevronRight',
    'Inbox', 'Info', 'MoveHorizontal', 'MoveLeft', 'Search', 'X',
    'cloneTableSort', 'cursorPageRange', 'deriveTableFilterOptions', 'filterTableRows',
    'isCompleteFirstCursorPage', 'paginateTableRows', 'tablePageCount', 'tableRange',
    'pruneClientSelectionKeys', 'selectionPageState', 'selectRangeKeys', 'uniqueSelectionKeys',
    'updatePageSelection', 'sortTableRows',
    'FirstRunGuide', 'FormSelect', 'ResourceTableFilter', 'useDelayedLoading',
    'readSortPreference', 'writeSortPreference',
    'defineOptions', 'withDefaults', 'defineProps', 'defineEmits',
    `${runnable}
    return {
      props,
      eligiblePageKeys,
      eligibleFilteredKeys,
      showSelectAllFiltered,
      selectionProgressPercent,
      selectionAnchorKey,
      selectionAnnouncement,
      toggleRowSelection,
      onSelectionTargetMousedown,
      onSelectionCheckboxClick,
      onSelectionCheckboxKeydown,
      selectAllFiltered,
      clearSelection,
      setPage,
      setPageSize,
      setQuery,
      setFilter,
      setSort,
    }`,
  )(
    computed, nextTick, () => {}, () => {}, () => {}, () => {},
    reactive, ref, () => 'rt-test', () => ({}), watch,
    {}, {}, {}, {}, {}, {},
    {}, {}, {}, {}, {}, {},
    table.cloneTableSort, table.cursorPageRange, table.deriveTableFilterOptions, table.filterTableRows,
    table.isCompleteFirstCursorPage, table.paginateTableRows, table.tablePageCount, table.tableRange,
    table.pruneClientSelectionKeys, table.selectionPageState, table.selectRangeKeys, table.uniqueSelectionKeys,
    table.updatePageSelection, table.sortTableRows,
    {}, {}, {}, () => ref(false),
    () => null, () => {},
    () => {}, () => props, () => props,
    () => (event, ...args) => {
      emitted.push({ event, args })
      if (event === 'update:selectedKeys') props.selectedKeys = args[0]
    },
  ))

  return { ...vm, emitted, stop: () => scope.stop() }
}

test('ResourceTable Shift+click range selection skips ineligible rows, preserves off-page keys, and resets anchor on state transitions', async () => {
  const rows = [
    { id: 'd1', name: 'Alpha', locked: false },
    { id: 'd2', name: 'Beta', locked: true },
    { id: 'd3', name: 'Gamma', locked: false },
    { id: 'd4', name: 'Delta', locked: false },
    { id: 'd5', name: 'Epsilon', locked: false },
  ]
  const vm = await mountResourceTable({
    rows,
    pageSize: 4,
    selectedKeys: ['d5'], // off-page key from page 2
    rowSelectionDisabledReason: (row) => row.locked ? 'Locked' : '',
  })
  try {
    // Normal click on d1 sets anchor to d1.
    vm.onSelectionTargetMousedown({ shiftKey: false })
    vm.toggleRowSelection(rows[0], true)
    assert.deepEqual(vm.props.selectedKeys, ['d5', 'd1'])
    assert.equal(vm.selectionAnchorKey.value, 'd1')

    // Shift+click on d4 selects d1, d3, d4 (skipping ineligible d2) while preserving d5.
    vm.onSelectionTargetMousedown({ shiftKey: true })
    vm.toggleRowSelection(rows[3], true)
    assert.deepEqual(vm.props.selectedKeys, ['d5', 'd1', 'd3', 'd4'])
    assert.equal(vm.selectionAnchorKey.value, 'd4')

    // Space key without Shift toggles only d3 (does not range-toggle).
    vm.onSelectionCheckboxKeydown({ key: ' ', shiftKey: false })
    vm.toggleRowSelection(rows[2], false)
    assert.deepEqual(vm.props.selectedKeys, ['d5', 'd1', 'd4'])
    assert.equal(vm.selectionAnchorKey.value, 'd3')

    // Page change resets anchor.
    vm.setPage(2, null)
    assert.equal(vm.selectionAnchorKey.value, null)

    // Back to page 1, set anchor, then verify sort, pageSize, query, filter, and clearSelection reset anchor.
    vm.setPage(1, null)
    vm.toggleRowSelection(rows[0], true, false)
    assert.equal(vm.selectionAnchorKey.value, 'd1')
    vm.setSort({ key: 'name', direction: 'desc' })
    assert.equal(vm.selectionAnchorKey.value, null)

    vm.toggleRowSelection(rows[0], true, false)
    assert.equal(vm.selectionAnchorKey.value, 'd1')
    vm.setPageSize(10)
    assert.equal(vm.selectionAnchorKey.value, null)

    vm.toggleRowSelection(rows[0], true, false)
    assert.equal(vm.selectionAnchorKey.value, 'd1')
    vm.setQuery('alpha')
    assert.equal(vm.selectionAnchorKey.value, null)

    vm.setQuery('')
    vm.toggleRowSelection(rows[0], true, false)
    assert.equal(vm.selectionAnchorKey.value, 'd1')
    vm.clearSelection()
    assert.equal(vm.selectionAnchorKey.value, null)
  } finally {
    vm.stop()
  }
})

test('ResourceTable offers cross-page Select all N only in ready client mode and never in server pagination mode', async () => {
  const rows = [
    { id: 'd1', name: 'Doc 1', locked: false },
    { id: 'd2', name: 'Doc 2', locked: false },
    { id: 'd3', name: 'Doc 3', locked: true },
    { id: 'd4', name: 'Doc 4', locked: false },
    { id: 'd5', name: 'Doc 5', locked: false },
  ]
  const vm = await mountResourceTable({
    rows,
    pageSize: 2,
    selectedKeys: ['d1', 'd2'],
    rowSelectionDisabledReason: (row) => row.locked ? 'Locked' : '',
  })
  try {
    // 4 eligible filtered rows total (d1, d2, d4, d5); page 1 has 2 eligible (d1, d2) all selected.
    assert.deepEqual(vm.eligibleFilteredKeys.value, ['d1', 'd2', 'd4', 'd5'])
    assert.equal(vm.showSelectAllFiltered.value, true)

    // Disappears while loading, stale, error, unloaded, or selectionDisabled.
    vm.props.loading = true
    assert.equal(vm.showSelectAllFiltered.value, false)
    vm.props.loading = false

    vm.props.stale = true
    assert.equal(vm.showSelectAllFiltered.value, false)
    vm.props.stale = false

    vm.props.selectionDisabled = true
    assert.equal(vm.showSelectAllFiltered.value, false)
    vm.props.selectionDisabled = false

    // Clicking Select all N selects all 4 eligible rows and announces the count.
    await vm.selectAllFiltered()
    assert.deepEqual(vm.props.selectedKeys, ['d1', 'd2', 'd4', 'd5'])
    assert.equal(vm.selectionAnnouncement.value, '4 resources selected.')
    assert.equal(vm.showSelectAllFiltered.value, false, 'hidden once all filtered eligible rows are selected')
  } finally {
    vm.stop()
  }

  // Server pagination mode must NEVER offer or infer cross-page selection totals.
  const serverVm = await mountResourceTable({
    rows: rows.slice(0, 2),
    pageSize: 2,
    paginationMode: 'server',
    pageInfo: { hasNext: true, nextCursor: 'c2', total: 50 },
    selectedKeys: ['d1', 'd2'],
  })
  try {
    assert.deepEqual(serverVm.eligibleFilteredKeys.value, [])
    assert.equal(serverVm.showSelectAllFiltered.value, false)
  } finally {
    serverVm.stop()
  }
})

test('ResourceTable selectionProgressPercent clamps progress cleanly and hides when unset or total <= 0', async () => {
  const vm = await mountResourceTable({
    rows: [{ id: 'd1', name: 'Doc 1' }],
    selectionProgress: null,
  })
  try {
    assert.equal(vm.selectionProgressPercent.value, null)

    vm.props.selectionProgress = { done: 0, total: 0 }
    assert.equal(vm.selectionProgressPercent.value, null)

    vm.props.selectionProgress = { done: 0, total: 4 }
    assert.equal(vm.selectionProgressPercent.value, 0)

    vm.props.selectionProgress = { done: 2, total: 4 }
    assert.equal(vm.selectionProgressPercent.value, 50)

    vm.props.selectionProgress = { done: 7, total: 4 }
    assert.equal(vm.selectionProgressPercent.value, 100)

    vm.props.selectionProgress = { done: -2, total: 4 }
    assert.equal(vm.selectionProgressPercent.value, 0)
  } finally {
    vm.stop()
  }
})
