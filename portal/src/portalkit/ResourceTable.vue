<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onBeforeUpdate, onMounted, onUpdated, reactive, ref, useId, useSlots, watch } from 'vue'
import { AlertCircle, ArrowDown, ArrowUp, ArrowUpDown, ChevronLeft, ChevronRight, Inbox, Info, MoveHorizontal, MoveLeft, Search, X } from 'lucide-vue-next'
import type { ResourceRefreshMode } from '../portalkit/page-state'
import {
  cloneTableSort,
  cursorPageRange,
  deriveTableFilterOptions,
  filterTableRows,
  isCompleteFirstCursorPage,
  paginateTableRows,
  tablePageCount,
  tableRange,
  pruneClientSelectionKeys,
  selectionPageState,
  selectRangeKeys,
  uniqueSelectionKeys,
  updatePageSelection,
  type TableSelectionKey,
  type ResourceTableChange,
  type TableFilterDefinition,
  type TableFilterState,
  type TablePageInfo,
  type TablePaginationMode,
  sortTableRows,
  type TableSort,
  type TableSortDirection,
  type TableSortValue,
} from './table'
import FirstRunGuide from './FirstRunGuide.vue'
import FormSelect from './FormSelect.vue'
import ResourceTableFilter from './ResourceTableFilter.vue'
import { useDelayedLoading } from './useDelayedLoading'
import { readSortPreference, writeSortPreference } from './sortPreference'

defineOptions({ inheritAttrs: false })

type ResourceTableColumn = {
  key: string
  label: string
  /** Accessible name for a visually blank header (for example an expand control). */
  ariaLabel?: string
  /** Full rendered value for truncation disclosure when a slot does not display row[key] verbatim. */
  fullValue?: (row: Record<string, unknown>) => string
  /** For a primary value shortened before rendering, disclose fullValue even without layout overflow. */
  isValueTruncated?: (row: Record<string, unknown>) => boolean
  /** Logical cell/header alignment. Defaults to start. */
  align?: 'start' | 'center' | 'end'
  /** Opt in to a native sortable header button. */
  sortable?: boolean
  /** Optional typed key when the row's raw column value is not the desired sort value. */
  sortValue?: (row: Record<string, unknown>) => TableSortValue
  /** Initial direction used when this column becomes active. Defaults to ascending. */
  sortDefaultDirection?: TableSortDirection
  /** Receives the table's remaining width and hosts row actions. */
  primary?: boolean
  /**
   * Caps the rendered value's width (a CSS length). Every cell truncates with
   * an ellipsis instead of widening the table: the primary column at whatever
   * width the other columns leave it, a secondary column at
   * `--k-table-cell-max-width` (32ch) by default. Set this to move either cap.
   * A truncated value discloses in full on hover or focus.
   */
  maxWidth?: string
}

const CLIENT_FILTER_DEBOUNCE_MS = 100
const tableElement = ref<HTMLElement | null>(null)
let focusAnchorBeforeUpdate: Element | null = null
onBeforeUpdate(() => {
  const focused = document.activeElement
  const row = focused?.matches('.k-table-action, .k-action-menu__trigger') ? focused.closest('tr') : null
  const anchor = showEmptyGuide.value ? focused : row
  focusAnchorBeforeUpdate = anchor && tableElement.value?.contains(anchor) ? anchor : null
})
onUpdated(() => {
  if (focusAnchorBeforeUpdate && !focusAnchorBeforeUpdate.isConnected && document.activeElement === document.body && tableElement.value?.isConnected) {
    const focusTarget = tableScrollRegion.value ?? tableElement.value
    focusTarget.focus({ preventScroll: true })
  }
  focusAnchorBeforeUpdate = null
})
const MAX_SKELETON_COLUMNS = 6
const PRIMARY_TOOLTIP_GAP = 6
const PRIMARY_TOOLTIP_VIEWPORT_MARGIN = 8

const slots = useSlots()
const props = withDefaults(defineProps<{
  columns: ResourceTableColumn[]
  rows: Array<Record<string, unknown>>
  /** Accessible name shared by the semantic table and its scroll affordance. */
  ariaLabel?: string
  /** Queryable is the default/current resource-list contract. Simple is an explicit bounded-list opt-in. */
  variant?: 'queryable' | 'simple'
  /** Flat presentation for a contextual table embedded in a resizable workbench. */
  appearance?: 'default' | 'workbench'
  /** Vertical row rhythm for desktop tables. */
  density?: 'comfortable' | 'compact'
  /** Stable row identity. Resource names/ids are used when omitted. */
  rowKey?: string | ((row: Record<string, unknown>, index: number) => string | number)
  /** True after the first authoritative read has completed successfully. */
  loaded?: boolean | null
  /** True while a read is in flight. Cached rows remain visible after load. */
  loading?: boolean
  /** Controls whether an empty authoritative body shows visible refresh progress. */
  refreshMode?: ResourceRefreshMode
  error?: string | null
  /** Marks cached rows as stale when the latest read failed. */
  stale?: boolean
  /** Shows the built-in Retry action. Callers must handle the retry event. */
  retryable?: boolean
  emptyText?: string
  /** Keep an in-table message for caller-managed filters or a table inside a creation flow. */
  inlineEmpty?: boolean
  filterEmptyText?: string
  searchEmptyText?: string
  combinedFilterEmptyText?: string
  interactive?: boolean
  /** Optionally exclude individual rows from row navigation; nested controls stay independent. */
  rowInteractive?: (row: Record<string, unknown>) => boolean
  searchable?: boolean
  searchPlaceholder?: string
  searchKeys?: string[]
  filters?: TableFilterDefinition[]
  /** Legacy client-side pagination switch. Server mode uses paginationMode. */
  paginated?: boolean
  pageSize?: number
  pageSizeOptions?: number[]
  /** `client` preserves the legacy local filtering/paging behavior. */
  paginationMode?: TablePaginationMode
  /** Controlled page for server mode (one-based). */
  page?: number
  /** Controlled query; server mode never applies it to supplied rows. */
  query?: string
  /** Controlled selected filter values. Server definitions must provide options. */
  filterValues?: TableFilterState
  /** Cursor used to fetch the controlled page. Values are opaque. */
  cursor?: string | null
  /** Controlled active sort. Pass null to control an initially unsorted table. */
  sort?: TableSort | null
  /** Initial sort for an uncontrolled table. Clicking a column toggles its direction. */
  defaultSort?: TableSort | null
  /**
   * Optional localStorage key that persists the active sort for an uncontrolled
   * client-side table (`sort` omitted and `paginationMode !== 'server'`) across
   * page reloads. Falls back to `defaultSort` when unset, unreadable, or no
   * longer matching a sortable column.
   * Controlled (`v-model:sort`) and server-paginated (`paginationMode="server"`)
   * tables should use `readSortPreference` and `writeSortPreference` from
   * `./sortPreference` so the parent owns the initial sort before fetching.
   */
  sortPreferenceKey?: string
  /** Metadata for the supplied server page; total is optional. */
  pageInfo?: TablePageInfo | null
  /** Accessible name for an interactive row. A function can derive it from the row. */
  rowAriaLabel?: string | ((row: Record<string, unknown>, index: number) => string)
  /** Adds native row checkboxes and a controlled selection bar. */
  selectable?: boolean
  /** Controlled stable resource keys. Bind with v-model:selected-keys. */
  selectedKeys?: TableSelectionKey[]
  /** Disables every selection control while a bulk action is busy or rows are unverified. */
  selectionDisabled?: boolean
  /** Override Clear selection's disabled state, e.g. to leave an unverified selection. */
  selectionClearDisabled?: boolean | null
  /** Return false when a row must not participate in selection. */
  rowSelectable?: (row: Record<string, unknown>) => boolean
  /** Explain why a row cannot be selected; a non-empty reason also disables it. */
  rowSelectionDisabledReason?: (row: Record<string, unknown>) => string
  /** Complete accessible name for a row selection checkbox. */
  selectionLabel?: (row: Record<string, unknown>) => string
  /**
   * Controls where disabled-row explanations appear: `'inline'` (default) renders
   * the column-1 info button; `'external'` omits it to keep column 1 slim while
   * preserving the screen-reader reason span and checkbox `aria-describedby`.
   */
  selectionHelpMode?: 'inline' | 'external'
  /** Optional determinate progress track docked at the bottom of the selection bar. */
  selectionProgress?: { done: number; total: number } | null
}>(), {
  // Vue casts an omitted Boolean prop to false in child components. A null
  // sentinel preserves omission so legacy callers retain loading -> content
  // behavior while explicit false still means the first read is incomplete.
  loaded: null,
  ariaLabel: 'Resource table',
  refreshMode: 'foreground',
  variant: 'queryable',
  appearance: 'default',
  density: 'comfortable',
  stale: false,
  retryable: false,
  emptyText: 'No data',
  filterEmptyText: 'No resources match these filters.',
  searchEmptyText: 'No resources match your search.',
  combinedFilterEmptyText: 'No resources match your search and selected filters.',
  interactive: true,
  searchable: false,
  searchPlaceholder: 'Search…',
  searchKeys: () => [],
  filters: () => [],
  paginated: false,
  pageSize: 10,
  pageSizeOptions: () => [10, 25, 50],
  paginationMode: 'client',
  selectable: false,
  selectedKeys: () => [],
  selectionDisabled: false,
  selectionClearDisabled: null,
  selectionHelpMode: 'inline',
  selectionProgress: null,
})

const componentID = useId()
const tableScrollHintID = `k-table-scroll-hint-${componentID}`
const query = ref('')
const page = ref(1)
const selectedPageSize = ref(normalizePageSize(props.pageSize))
const selectedFilters = reactive<Record<string, string>>({})
const isServerPagination = computed(() => props.paginationMode === 'server')
const normalizedSortPreferenceKey = computed(() => {
  if (props.sort !== undefined || isServerPagination.value) return null
  const key = props.sortPreferenceKey?.trim()
  return key ? key : null
})
function readInitialLocalSort(): TableSort | null {
  const key = normalizedSortPreferenceKey.value
  return key ? readSortPreference(key, null) : cloneTableSort(props.defaultSort)
}
const localSort = ref<TableSort | null>(readInitialLocalSort())

// `undefined` means that no request cursor for that page has been saved yet;
// null is a real, known first-page cursor. This distinction keeps Previous
// disabled when a caller lands on a page without cursor history.
const cursorHistory = ref<Array<string | null | undefined>>(
  normalizePage(props.page) > 1
    ? Array.from({ length: normalizePage(props.page) }, () => undefined)
    : [props.cursor ?? null],
)

const paginationEnabled = computed(() => props.variant === 'queryable' && (props.paginated || isServerPagination.value))
const currentPage = computed(() => normalizePage(props.page ?? page.value))
const currentPageSize = computed(() => normalizePageSize(selectedPageSize.value))
function isSortableColumnKey(key: string): boolean {
  return key !== 'actions' && props.columns.some(column => column.key === key && column.sortable)
}
const currentSort = computed<TableSort | null>(() => {
  if (props.sort !== undefined) return props.sort
  if (normalizedSortPreferenceKey.value) {
    if (localSort.value && isSortableColumnKey(localSort.value.key)) return localSort.value
    return cloneTableSort(props.defaultSort)
  }
  return localSort.value
})
const sortingConfigured = computed(() => props.sort !== undefined
  || props.defaultSort !== undefined
  || props.columns.some(column => column.sortable))
const currentQuery = computed(() => props.variant === 'simple'
  ? ''
  : props.query === undefined ? query.value : props.query)
const controlledFilterValues = computed(() => props.filterValues)
const currentFilters = computed<TableFilterState>(() => {
  if (props.variant === 'simple') return {}
  const values = controlledFilterValues.value ?? selectedFilters
  return Object.fromEntries(Object.entries(values).map(([key, value]) => [key, String(value ?? '')]))
})
const normalizedSelectedKeys = computed(() => uniqueSelectionKeys(props.selectedKeys))
const selectedKeySet = computed(() => new Set(normalizedSelectedKeys.value))
const selectedCount = computed(() => normalizedSelectedKeys.value.length)
const clearSelectionDisabled = computed(() => props.selectionClearDisabled ?? props.selectionDisabled)
const selectionToolbarActive = computed(() => props.selectable && selectedCount.value > 0)
const duplicateRowKeys = computed(() => {
  const counts = new Map<TableSelectionKey, number>()
  props.rows.forEach(row => {
    const key = stableSelectionKey(row)
    if (key !== null) counts.set(key, (counts.get(key) ?? 0) + 1)
  })
  return new Set([...counts].filter(([, count]) => count > 1).map(([key]) => key))
})
const authoritativeSelectionRows = computed(() => props.rows.flatMap(row => {
  const state = rowSelectionState(row)
  return state.key === null ? [] : [{ key: state.key, selectable: state.selectable }]
}))
const filterSignature = computed(() => Object.entries(currentFilters.value)
  .sort(([left], [right]) => left.localeCompare(right))
  .map(([key, value]) => `${key}\u0000${value}`)
  .join('\u0001'))
// Client-side filtering can walk a complete result set. Keep the
// input/filter state responsive and apply the expensive walk after a short
// quiet period so each keystroke does not synchronously scan every row.
const deferredQuery = ref(currentQuery.value)
const deferredFilters = ref<TableFilterState>({ ...currentFilters.value })
const filterPending = ref(false)
const selectionAnnouncement = ref('')
const primaryTooltip = ref<{
  value: string
  left: number
  top: number
  positioned: boolean
} | null>(null)
const primaryTooltipElement = ref<HTMLElement | null>(null)
const headerSelectionCheckbox = ref<HTMLInputElement | null>(null)
const clearSelectionButton = ref<HTMLButtonElement | null>(null)
const selectionAnchorKey = ref<TableSelectionKey | null>(null)
let pendingShiftSelection = false
const tableScrollRegion = ref<HTMLElement | null>(null)
const tableHasHorizontalOverflow = ref(false)
const tableScrollAtEnd = ref(false)
let activeTooltipAnchor: HTMLElement | null = null
let activeSelectionTooltip: {
  anchor: HTMLElement
  rowIdentity: string | number
  value: string
} | null = null
let primaryTooltipRequest = 0

const explicitReadState = computed(() => props.loaded !== null)
const retryRequested = ref(false)
const showInitialError = computed(() =>
  explicitReadState.value ? props.loaded === false && !!props.error : !!props.error,
)
const retrying = computed(() => retryRequested.value
  || (!!props.loading && !!props.error && (showInitialError.value || props.refreshMode === 'foreground')),
)
const initialReadPending = computed(() =>
  explicitReadState.value ? props.loaded === false && !props.error : !!props.loading,
)
const showInitialLoading = useDelayedLoading(initialReadPending)
const ariaBusy = computed(() =>
  !!props.loading || initialReadPending.value || retryRequested.value || filterPending.value,
)
const filterOptions = computed(() => Object.fromEntries(
  props.filters.map(definition => [definition.key, isServerPagination.value
    ? (definition.options ?? [])
    : deriveTableFilterOptions(props.rows, definition)]),
))
const filteredRows = computed(() => {
  if (isServerPagination.value) return props.rows
  if (filterPending.value) return []
  return filterTableRows(
    props.rows,
    deferredQuery.value,
    props.searchKeys.length ? props.searchKeys : props.columns.map(column => column.key).filter(key => key !== 'actions'),
    deferredFilters.value,
  )
})
const sortedRows = computed(() => {
  const sort = currentSort.value
  const column = sort && props.columns.find(candidate => candidate.key === sort.key && candidate.key !== 'actions' && candidate.sortable)
  if (isServerPagination.value || !sort || !column) return filteredRows.value
  return sortTableRows(filteredRows.value, sort, row => column.sortValue ? column.sortValue(row) : row[column.key])
})
const visibleRows = computed(() => isServerPagination.value
  ? props.rows
  : paginationEnabled.value
    ? paginateTableRows(sortedRows.value, currentPage.value, currentPageSize.value)
    : sortedRows.value,
)
const eligiblePageKeys = computed(() => uniqueSelectionKeys(visibleRows.value.flatMap(row => {
  const state = rowSelectionState(row)
  return state.selectable && state.key !== null ? [state.key] : []
})))
const selectionOnPage = computed(() => selectionPageState(normalizedSelectedKeys.value, eligiblePageKeys.value))
const canOfferSelectAllFiltered = computed(() =>
  props.selectable
  && !isServerPagination.value
  && props.loaded === true
  && !props.loading
  && !props.error
  && !props.stale
  && !props.selectionDisabled,
)
const eligibleFilteredKeys = computed<TableSelectionKey[]>(() => {
  if (!canOfferSelectAllFiltered.value) return []
  return uniqueSelectionKeys(filteredRows.value.flatMap(row => {
    const state = rowSelectionState(row)
    return state.selectable && state.key !== null ? [state.key] : []
  }))
})
const allFilteredEligibleSelected = computed(() =>
  eligibleFilteredKeys.value.length > 0
  && eligibleFilteredKeys.value.every(key => selectedKeySet.value.has(key)),
)
const showSelectAllFiltered = computed(() =>
  canOfferSelectAllFiltered.value
  && selectionOnPage.value.allSelected
  && eligibleFilteredKeys.value.length > eligiblePageKeys.value.length
  && !allFilteredEligibleSelected.value,
)
const selectionProgressPercent = computed<number | null>(() => {
  const progress = props.selectionProgress
  if (!progress || !Number.isFinite(progress.total) || progress.total <= 0) return null
  const done = Number.isFinite(progress.done) ? progress.done : 0
  return Math.min(100, Math.max(0, (done / progress.total) * 100))
})
const serverTotal = computed(() => {
  if (!isServerPagination.value || props.pageInfo?.total === undefined) return null
  return normalizeTotal(props.pageInfo.total)
})
const serverHasNext = computed(() => {
  if (!isServerPagination.value || !props.pageInfo) return false
  return props.pageInfo.hasNext ?? (props.pageInfo.nextCursor !== null && props.pageInfo.nextCursor !== undefined)
})
const serverNextCursor = computed(() =>
  isServerPagination.value ? props.pageInfo?.nextCursor ?? null : null,
)
const totalPages = computed(() => {
  if (isServerPagination.value) {
    return serverTotal.value === null ? currentPage.value : tablePageCount(serverTotal.value, currentPageSize.value)
  }
  return tablePageCount(filteredRows.value.length, currentPageSize.value)
})
const visibleRange = computed(() => isServerPagination.value
  ? cursorPageRange(currentPage.value, currentPageSize.value, visibleRows.value.length, serverTotal.value)
  : tableRange(filteredRows.value.length, currentPage.value, currentPageSize.value))
// An empty server page does not establish that the entire query is empty.
const emptyServerPage = computed(() => isServerPagination.value
  && visibleRows.value.length === 0
  && serverTotal.value !== 0
  && !(serverTotal.value === null && isCompleteFirstCursorPage({
    page: currentPage.value, cursor: props.cursor, pageInfo: props.pageInfo,
  })))
const hasQuery = computed(() => !!currentQuery.value.trim())
const hasFacetFilters = computed(() => Object.values(currentFilters.value).some(Boolean))
const activeFilters = computed(() => hasQuery.value || hasFacetFilters.value)
const confirmedEmptyInventory = computed(() => props.loaded === true
  && props.rows.length === 0
  && !activeFilters.value
  && (!isServerPagination.value || (serverTotal.value === 0 && !serverHasNext.value)))
const selectionSurfaceVisible = computed(() =>
  props.selectable && (!confirmedEmptyInventory.value || selectedCount.value > 0),
)
const clearActionLabel = computed(() => hasQuery.value && hasFacetFilters.value ? 'Clear all' : 'Clear filters')
const noMatchText = computed(() => {
  if (hasQuery.value && hasFacetFilters.value) return props.combinedFilterEmptyText
  if (hasQuery.value) return props.searchEmptyText
  return props.filterEmptyText
})
const tableAriaLabel = computed(() => props.ariaLabel?.trim() || 'Resource table')
const refreshAnnouncement = computed(() => {
  if (filterPending.value) return 'Updating table results…'
  if (retryRequested.value || (props.loading && props.error && (showInitialError.value || props.refreshMode === 'foreground'))) {
    return `Retrying ${tableAriaLabel.value.toLocaleLowerCase()}…`
  }
  if (explicitReadState.value && props.loading && props.loaded === true) {
    return props.refreshMode === 'foreground'
      ? `Refreshing ${tableAriaLabel.value.toLocaleLowerCase()}…`
      : `Updating ${tableAriaLabel.value.toLocaleLowerCase()}…`
  }
  return ''
})
const visibleColumns = computed(() => props.columns.filter(column => column.key !== 'actions'))
const actionsColumn = computed(() => props.columns.find(column => column.key === 'actions') ?? null)
const skeletonColumns = computed(() => {
  const columns = visibleColumns.value.slice(0, MAX_SKELETON_COLUMNS)
  return columns.length > 0 ? columns : [{ key: '__skeleton__', label: '' }]
})
const primaryColumnKey = computed(() => {
  const columns = visibleColumns.value
  return columns.find(column => column.primary)?.key
    ?? columns.find(column => column.key === 'name')?.key
    ?? columns[0]?.key
    ?? null
})
const primaryValueStyle = computed(() => {
  const maxWidth = visibleColumns.value.find(column => column.key === primaryColumnKey.value)?.maxWidth
  return maxWidth ? { '--k-table-primary-max-width': maxWidth } : undefined
})
function cellValueStyle(column: ResourceTableColumn) {
  return column.maxWidth ? { '--k-table-cell-max-width': column.maxWidth } : undefined
}
const renderedColumnCount = computed(() => Math.max(visibleColumns.value.length + (selectionSurfaceVisible.value ? 1 : 0) + (actionsColumn.value ? 1 : 0), 1))
const staleMessageRole = computed(() => props.refreshMode === 'background' ? 'status' : 'alert')
const staleMessageLive = computed(() => props.refreshMode === 'background' ? 'polite' : 'assertive')
const showPendingBody = computed(() =>
  (filterPending.value || (props.refreshMode === 'foreground' && !!props.loading)) && visibleRows.value.length === 0,
)
const showEmptyGuide = computed(() => !props.inlineEmpty
  && props.loaded !== false
  && !initialReadPending.value
  && props.rows.length === 0
  && !activeFilters.value
  && !props.error
  && !props.stale
  && !showPendingBody.value
  && selectedCount.value === 0
  && (!isServerPagination.value || (
    currentPage.value === 1 && !props.cursor && !serverHasNext.value && !emptyServerPage.value
  )))
const pendingBodyText = computed(() => filterPending.value
  ? (activeFilters.value ? 'Searching resources' : 'Updating results')
  : activeFilters.value ? 'Searching resources' : 'Loading resources')
const hasConfiguredControls = computed(() =>
  props.variant === 'queryable' && (props.searchable || props.filters.length > 0),
)
const showControls = computed(() =>
  hasConfiguredControls.value
    && (isServerPagination.value || props.rows.length > 0 || activeFilters.value || (!!props.loading && props.loaded !== true)),
)
const canRenderToolbarSlot = computed(() =>
  props.variant === 'queryable' && (isServerPagination.value || props.rows.length > 0 || activeFilters.value || (!!props.loading && props.loaded !== true)),
)
const showPagination = computed(() => {
  if (!paginationEnabled.value) return false
  if (filterPending.value) return false
  if (!isServerPagination.value) return props.rows.length > 0
  return props.rows.length > 0
    || currentPage.value > 1
    || (serverTotal.value !== null && serverTotal.value > 0)
    || serverHasNext.value
})
const normalizedPageSizes = computed(() => [...new Set([...props.pageSizeOptions, props.pageSize])]
  .filter(value => Number.isFinite(value) && value > 0)
  .sort((left, right) => left - right))
const canPrevious = computed(() => {
  if (currentPage.value <= 1) return false
  if (!isServerPagination.value) return true
  return cursorHistory.value[currentPage.value - 2] !== undefined
})
const canNext = computed(() => {
  if (!isServerPagination.value) return currentPage.value < totalPages.value && filteredRows.value.length > 0
  return serverHasNext.value && serverNextCursor.value !== null
})

const emit = defineEmits<{
  rowClick: [row: Record<string, unknown>]
  retry: []
  /** One typed state event covers page changes and query-shape resets. */
  change: [change: ResourceTableChange]
  'update:sort': [sort: TableSort | null]
  'update:page': [page: number]
  'update:pageSize': [pageSize: number]
  'update:query': [query: string]
  'update:filterValues': [filters: TableFilterState]
  'update:selectedKeys': [keys: TableSelectionKey[]]
}>()

function requestRetry() {
  if (retrying.value) return
  // Keep the error useful and prevent repeated activation while a foreground
  // retry waits for the caller to acknowledge or finish its serialized read.
  retryRequested.value = true
  emit('retry')
}

function finishRetry() {
  const focused = typeof document === 'undefined' ? null : document.activeElement
  const table = tableElement.value
  if (table && focused && focused.closest('.k-table--resource') === table
    && focused.classList.contains('k-table__retry')) {
    // An initial failure has no scroll region yet; the named table group is
    // the stable fallback until the caller renders a successful snapshot.
    const target = tableScrollRegion.value ?? table
    target.focus({ preventScroll: true })
  }
  retryRequested.value = false
}
watch(() => props.loading, (loading, wasLoading) => {
  if (wasLoading && !loading) {
    if (!props.error) finishRetry()
    else retryRequested.value = false
  }
})
watch(() => props.error, error => {
  if (!error) finishRetry()
})

watch([currentQuery, filterSignature], () => clearSelection(), { flush: 'sync' })
watch(
  [
    currentQuery,
    filterSignature,
    currentPage,
    currentPageSize,
    () => currentSort.value ? `${currentSort.value.key}\u0000${currentSort.value.direction}` : null,
  ],
  () => { selectionAnchorKey.value = null },
  { flush: 'sync' },
)
watch(selectedCount, count => {
  selectionAnnouncement.value = count > 0
    ? `${count} ${count === 1 ? 'resource' : 'resources'} selected.`
    : 'Selection cleared.'
}, { flush: 'post' })
watch([
  authoritativeSelectionRows,
  () => props.selectedKeys,
  () => props.loaded,
  () => props.loading,
  () => props.error,
  () => props.stale,
  () => props.selectionDisabled,
  isServerPagination,
  () => props.selectable,
], pruneAuthoritativeClientSelection, { immediate: true, flush: 'post' })
watch(() => props.pageSize, value => {
  const next = normalizePageSize(value)
  if (selectedPageSize.value !== next) selectedPageSize.value = next
  if (props.page === undefined) page.value = 1
  if (isServerPagination.value) resetCursorHistory()
})
watch([currentQuery, filterSignature, selectedPageSize], () => {
  if (props.page === undefined) page.value = 1
})
watch([currentQuery, filterSignature, isServerPagination], ([nextQuery], _previous, onCleanup) => {
  const nextFilters = { ...currentFilters.value }
  if (isServerPagination.value) {
    filterPending.value = false
    deferredQuery.value = nextQuery
    deferredFilters.value = nextFilters
    return
  }

  filterPending.value = true
  const timer = setTimeout(() => {
    deferredQuery.value = nextQuery
    deferredFilters.value = nextFilters
    filterPending.value = false
  }, CLIENT_FILTER_DEBOUNCE_MS)
  onCleanup(() => clearTimeout(timer))
}, { flush: 'post' })
watch([currentQuery, filterSignature], () => {
  if (isServerPagination.value) resetCursorHistory()
})
watch(totalPages, value => {
  if (!isServerPagination.value && props.page === undefined) page.value = Math.min(page.value, value)
})
watch(() => props.filters.map(filter => filter.key), keys => {
  keys.forEach(key => { if (!(key in selectedFilters)) selectedFilters[key] = '' })
  Object.keys(selectedFilters).forEach(key => { if (!keys.includes(key)) delete selectedFilters[key] })
}, { immediate: true })
watch([currentPage, () => props.cursor], ([nextPage, cursor]) => {
  if (cursor !== undefined) rememberCursor(nextPage, cursor)
}, { immediate: true })
watch(normalizedSortPreferenceKey, (nextKey, previousKey) => {
  if (nextKey === previousKey || props.sort !== undefined) return
  localSort.value = nextKey ? readSortPreference(nextKey, null) : cloneTableSort(props.defaultSort)
}, { flush: 'sync' })
watch(() => currentSort.value ? `${currentSort.value.key}\u0000${currentSort.value.direction}` : currentSort.value,
  (nextSort, previousSort) => {
    if (nextSort === previousSort) return
    if (props.page === undefined) page.value = 1
    resetCursorHistory()
  },
  { flush: 'sync' },
)

function normalizePage(value: number | undefined): number {
  return Number.isFinite(value) && (value ?? 0) > 0 ? Math.floor(value as number) : 1
}

function normalizePageSize(value: number | undefined): number {
  return Number.isFinite(value) && (value ?? 0) > 0 ? Math.floor(value as number) : 1
}

function normalizeTotal(value: number | null | undefined): number | null {
  if (value === null || value === undefined) return null
  return Number.isFinite(value) && value >= 0 ? Math.floor(value) : null
}

function rememberCursor(nextPage: number, cursor: string | null) {
  const history = [...cursorHistory.value]
  while (history.length < nextPage) history.push(undefined)
  history[nextPage - 1] = cursor
  cursorHistory.value = history
}

function resetCursorHistory() {
  cursorHistory.value = [null]
}

function snapshotFilters(): TableFilterState {
  return { ...currentFilters.value }
}

function snapshotSort(): TableSort | null {
  return cloneTableSort(currentSort.value)
}

function nextSortDirection(column: ResourceTableColumn): TableSortDirection {
  if (currentSort.value?.key === column.key) return currentSort.value.direction === 'asc' ? 'desc' : 'asc'
  return column.sortDefaultDirection ?? 'asc'
}

function sortActionLabel(column: ResourceTableColumn): string {
  const label = column.ariaLabel || column.label || column.key
  const direction = nextSortDirection(column)
  return `Sort by ${label} ${direction === 'asc' ? 'ascending' : 'descending'}`
}

function sortAriaValue(column: ResourceTableColumn): 'ascending' | 'descending' | undefined {
  if (!column.sortable || currentSort.value?.key !== column.key) return undefined
  return currentSort.value.direction === 'asc' ? 'ascending' : 'descending'
}

function emitChange(
  reason: ResourceTableChange['reason'],
  nextPage: number,
  cursor: string | null,
  overrides: Partial<Pick<ResourceTableChange, 'query' | 'filters' | 'sort'>> = {},
) {
  const sort = overrides.sort === undefined ? snapshotSort() : cloneTableSort(overrides.sort)
  emit('change', {
    reason,
    page: nextPage,
    pageSize: currentPageSize.value,
    query: overrides.query ?? currentQuery.value,
    filters: overrides.filters ?? snapshotFilters(),
    cursor,
    ...(sortingConfigured.value ? { sort } : {}),
  })
}

function setSort(nextSort: TableSort) {
  const sort = { ...nextSort }
  if (props.sort === undefined) {
    localSort.value = sort
    if (normalizedSortPreferenceKey.value) {
      writeSortPreference(normalizedSortPreferenceKey.value, sort)
    }
  }
  if (props.page === undefined) page.value = 1
  resetCursorHistory()
  emit('update:sort', sort)
  emit('update:page', 1)
  emitChange('sort', 1, null, { sort })
}

function toggleSort(column: ResourceTableColumn) {
  if (!column.sortable) return
  setSort({ key: column.key, direction: nextSortDirection(column) })
}

function setPage(nextPage: number, cursor: string | null) {
  const target = Math.max(1, Math.floor(nextPage))
  if (props.page === undefined) page.value = target
  emit('update:page', target)
  emitChange('page', target, cursor)
}

function setPageSize(value: number) {
  const target = normalizePageSize(value)
  selectedPageSize.value = target
  resetCursorHistory()
  if (props.page === undefined) page.value = 1
  emit('update:pageSize', target)
  emit('update:page', 1)
  emitChange('page-size', 1, null)
}

const searchInput = ref<HTMLInputElement | null>(null)

function clearQuery() {
  setQuery('')
  searchInput.value?.focus()
}

function setQuery(value: string) {
  if (value !== currentQuery.value) clearSelection()
  if (props.query === undefined) query.value = value
  resetCursorHistory()
  if (props.page === undefined) page.value = 1
  emit('update:query', value)
  emit('update:page', 1)
  emitChange('query', 1, null, { query: value })
}

function setFilter(key: string, value: string) {
  const next = { ...snapshotFilters(), [key]: value }
  if (next[key] !== currentFilters.value[key]) clearSelection()
  if (controlledFilterValues.value === undefined) selectedFilters[key] = value
  resetCursorHistory()
  if (props.page === undefined) page.value = 1
  emit('update:filterValues', next)
  emit('update:page', 1)
  emitChange('filter', 1, null, { filters: next })
}

function clearSelection() {
  selectionAnchorKey.value = null
  if (normalizedSelectedKeys.value.length > 0) emit('update:selectedKeys', [])
}

async function selectAllFiltered() {
  if (!showSelectAllFiltered.value) return
  const keys = eligibleFilteredKeys.value
  emit('update:selectedKeys', keys)
  selectionAnnouncement.value = `${keys.length} ${keys.length === 1 ? 'resource' : 'resources'} selected.`
  await nextTick()
  if (typeof document !== 'undefined' && document.activeElement === document.body) {
    clearSelectionButton.value?.focus({ preventScroll: true })
  }
}

function tableScrollState(region: Pick<HTMLElement, 'clientWidth' | 'scrollWidth' | 'scrollLeft'>) {
  const maxScroll = Math.max(0, region.scrollWidth - region.clientWidth)
  const hasOverflow = maxScroll > 1
  return {
    hasOverflow,
    atEnd: hasOverflow && region.scrollLeft >= maxScroll - 1,
  }
}

const tableScrollHintText = computed(() => {
  if (!tableHasHorizontalOverflow.value) return ''
  return tableScrollAtEnd.value
    ? 'Scroll left to return to earlier columns.'
    : 'Scroll horizontally to see more columns.'
})

function updateTableScrollHint() {
  const region = tableScrollRegion.value
  if (!region) {
    tableHasHorizontalOverflow.value = false
    tableScrollAtEnd.value = false
    return
  }
  const state = tableScrollState(region)
  tableHasHorizontalOverflow.value = state.hasOverflow
  tableScrollAtEnd.value = state.atEnd
}

let tableScrollResizeObserver: ResizeObserver | null = null
watch(tableScrollRegion, (region, previous) => {
  previous?.removeEventListener('scroll', updateTableScrollHint)
  tableScrollResizeObserver?.disconnect()
  tableScrollResizeObserver = null
  if (!region) {
    updateTableScrollHint()
    return
  }

  region.addEventListener('scroll', updateTableScrollHint, { passive: true })
  if (typeof ResizeObserver !== 'undefined') {
    tableScrollResizeObserver = new ResizeObserver(updateTableScrollHint)
    tableScrollResizeObserver.observe(region)
    const table = region.querySelector('table')
    if (table) tableScrollResizeObserver.observe(table)
  }
  void nextTick(updateTableScrollHint)
}, { flush: 'post' })

function checkboxIsVisibleInScrollRegion(checkbox: HTMLInputElement, region: HTMLElement): boolean {
  const checkboxRect = checkbox.getBoundingClientRect()
  const regionRect = region.getBoundingClientRect()
  const regionLeft = regionRect.left + region.clientLeft
  const regionTop = regionRect.top + region.clientTop
  const visibleLeft = Math.max(0, regionLeft)
  const visibleTop = Math.max(0, regionTop)
  const visibleRight = Math.min(window.innerWidth, regionLeft + region.clientWidth)
  const visibleBottom = Math.min(window.innerHeight, regionTop + region.clientHeight)

  return checkboxRect.width > 0
    && checkboxRect.height > 0
    && checkboxRect.left >= visibleLeft
    && checkboxRect.right <= visibleRight
    && checkboxRect.top >= visibleTop
    && checkboxRect.bottom <= visibleBottom
}

async function clearSelectionFromToolbar() {
  clearSelection()
  await nextTick()
  if (selectedCount.value === 0) {
    const checkbox = headerSelectionCheckbox.value
    const region = tableScrollRegion.value
    if (checkbox && !checkbox.disabled && region && checkboxIsVisibleInScrollRegion(checkbox, region)) {
      checkbox.focus({ preventScroll: true })
      return
    }
    const regionRect = region?.getBoundingClientRect()
    if (region && regionRect && regionRect.top < window.innerHeight && regionRect.bottom > 0
      && regionRect.left < window.innerWidth && regionRect.right > 0) {
      region.focus({ preventScroll: true })
      return
    }
    // If the whole table is outside the viewport, allow native focus scrolling
    // to reveal the header or the region instead of leaving focus offscreen.
    const target = checkbox && !checkbox.disabled ? checkbox : region
    target?.focus()
  }
}

function isSelectionKey(value: unknown): value is TableSelectionKey {
  return (typeof value === 'string' && value.trim().length > 0)
    || (typeof value === 'number' && Number.isFinite(value))
}

function stableSelectionKey(row: Record<string, unknown>): TableSelectionKey | null {
  if (typeof props.rowKey === 'function') {
    const value = props.rowKey(row, props.rows.indexOf(row))
    if (isSelectionKey(value)) return value
  } else if (typeof props.rowKey === 'string' && isSelectionKey(row[props.rowKey])) {
    return row[props.rowKey] as TableSelectionKey
  }

  for (const key of ['name', 'id', 'uid']) {
    if (isSelectionKey(row[key])) return row[key] as TableSelectionKey
  }
  return null
}

function rowSelectionState(row: Record<string, unknown>): {
  key: TableSelectionKey | null
  selectable: boolean
  reason: string
} {
  const key = stableSelectionKey(row)
  const requestedReason = props.rowSelectionDisabledReason?.(row)?.trim() ?? ''
  const rowAllowed = props.rowSelectable?.(row) !== false
  const duplicate = key !== null && duplicateRowKeys.value.has(key)
  const reason = key === null
    ? 'This resource has no stable key for selection.'
    : duplicate
      ? 'This resource has a duplicate stable key and cannot be selected.'
      : requestedReason || (rowAllowed ? '' : 'This resource is not available for selection.')
  return { key, selectable: key !== null && !duplicate && rowAllowed && !requestedReason, reason }
}

function selectionCheckboxLabel(row: Record<string, unknown>, index: number): string {
  const customLabel = props.selectionLabel?.(row)?.trim()
  if (customLabel) return customLabel
  const key = stableSelectionKey(row)
  const resource = key === null ? `resource on row ${index + 1}` : String(key)
  return `${selectedKeySet.value.has(key as TableSelectionKey) ? 'Deselect' : 'Select'} ${resource}`
}

function selectionReasonID(index: number): string {
  return `${componentID}-selection-reason-${index}`
}

function selectionDescription(row: Record<string, unknown>): string {
  const state = rowSelectionState(row)
  if (!state.selectable) return state.reason
  return props.selectionDisabled ? 'Selection is unavailable while resources are busy or unverified.' : ''
}

function selectionHelpLabel(row: Record<string, unknown>, index: number): string {
  const label = selectionCheckboxLabel(row, index)
  return `Why can't I select ${label.replace(/^(Select|Deselect)\s+/i, '')}?`
}

function onSelectionTargetMousedown(event: MouseEvent) {
  pendingShiftSelection = event.shiftKey
}

function onSelectionCheckboxClick(event: MouseEvent) {
  if (event.shiftKey) pendingShiftSelection = true
}

function onSelectionCheckboxKeydown(event: KeyboardEvent) {
  if (event.key === ' ' || event.key === 'Spacebar') {
    pendingShiftSelection = event.shiftKey
  }
}

function toggleRowSelection(row: Record<string, unknown>, checked: boolean, shiftKey = pendingShiftSelection) {
  pendingShiftSelection = false
  if (props.selectionDisabled) return
  const state = rowSelectionState(row)
  if (!state.selectable || state.key === null) return
  const nextKeys = shiftKey
    ? selectRangeKeys(normalizedSelectedKeys.value, eligiblePageKeys.value, selectionAnchorKey.value, state.key, checked)
    : updatePageSelection(normalizedSelectedKeys.value, [state.key], checked)
  selectionAnchorKey.value = state.key
  emit('update:selectedKeys', nextKeys)
}

function togglePageSelection(checked: boolean) {
  if (props.selectionDisabled) return
  emit('update:selectedKeys', updatePageSelection(normalizedSelectedKeys.value, eligiblePageKeys.value, checked))
}

function isRowSelected(row: Record<string, unknown>): boolean {
  const key = stableSelectionKey(row)
  return key !== null && selectedKeySet.value.has(key)
}

function pruneAuthoritativeClientSelection() {
  if (!props.selectable
    || props.paginationMode === 'server'
    || props.loaded !== true
    || props.loading
    || props.error
    || props.stale
    || props.selectionDisabled
    || normalizedSelectedKeys.value.length === 0) return

  const next = pruneClientSelectionKeys(normalizedSelectedKeys.value, authoritativeSelectionRows.value)
  if (next.length !== normalizedSelectedKeys.value.length) emit('update:selectedKeys', next)
}

function rowIdentity(row: Record<string, unknown>, index: number): string | number {
  if (typeof props.rowKey === 'function') return props.rowKey(row, index)
  if (typeof props.rowKey === 'string') {
    const value = row[props.rowKey]
    if (typeof value === 'string' || typeof value === 'number') return value
  }
  for (const key of ['name', 'id', 'uid']) {
    const value = row[key]
    if (typeof value === 'string' || typeof value === 'number') return value
  }
  return index
}

function primaryValue(row: Record<string, unknown>): string {
  const key = primaryColumnKey.value
  if (!key) return ''
  const column = visibleColumns.value.find(candidate => candidate.key === key)
  const renderedValue = column?.fullValue?.(row)
  if (renderedValue !== null && renderedValue !== undefined) return String(renderedValue)
  const value = row[key]
  return value === null || value === undefined ? '' : String(value)
}

/**
 * cellValue is the text a truncated secondary cell discloses: the column's
 * fullValue when it has one, else the row's own scalar. A slot that renders
 * something other than a scalar discloses nothing unless it names a fullValue.
 */
function cellValue(row: Record<string, unknown>, column: ResourceTableColumn): string {
  const renderedValue = column.fullValue?.(row)
  if (renderedValue !== null && renderedValue !== undefined) return String(renderedValue)
  const value = row[column.key]
  return typeof value === 'string' || typeof value === 'number' ? String(value) : ''
}

function updatePrimaryOverflow(container: HTMLElement | null) {
  if (!container) return false
  // A primary cell truncates its value element; a secondary cell is itself
  // the truncating box.
  const value = container.querySelector<HTMLElement>('.k-table__primary-value') ?? container
  const overflows = value.scrollWidth > value.clientWidth + 1
  container.dataset.overflow = String(overflows)
  return overflows || container.dataset.valueTruncated === 'true'
}

function hideTooltip() {
  primaryTooltipRequest += 1
  activeTooltipAnchor = null
  activeSelectionTooltip = null
  primaryTooltip.value = null
}

async function showTooltip(anchor: HTMLElement | null, value: string) {
  if (!anchor || !value.trim()) {
    hideTooltip()
    return
  }

  const request = ++primaryTooltipRequest
  activeTooltipAnchor = anchor
  primaryTooltip.value = {
    value,
    left: PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
    top: PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
    positioned: false,
  }

  await nextTick()
  if (request !== primaryTooltipRequest || activeTooltipAnchor !== anchor) return

  const tooltip = primaryTooltipElement.value
  if (!tooltip) return

  const anchorRect = anchor.getBoundingClientRect()
  const tooltipRect = tooltip.getBoundingClientRect()
  const maxLeft = Math.max(
    PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
    window.innerWidth - tooltipRect.width - PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
  )
  const left = Math.min(Math.max(anchorRect.left, PRIMARY_TOOLTIP_VIEWPORT_MARGIN), maxLeft)
  const below = anchorRect.bottom + PRIMARY_TOOLTIP_GAP
  const above = anchorRect.top - tooltipRect.height - PRIMARY_TOOLTIP_GAP
  const preferredTop = above >= PRIMARY_TOOLTIP_VIEWPORT_MARGIN ? above : below
  const maxTop = Math.max(
    PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
    window.innerHeight - tooltipRect.height - PRIMARY_TOOLTIP_VIEWPORT_MARGIN,
  )

  primaryTooltip.value = {
    value,
    left,
    top: Math.min(Math.max(preferredTop, PRIMARY_TOOLTIP_VIEWPORT_MARGIN), maxTop),
    positioned: true,
  }
}

async function showPrimaryTooltip(container: HTMLElement | null) {
  activeSelectionTooltip = null
  if (!container || !updatePrimaryOverflow(container)) {
    hideTooltip()
    return
  }

  // A secondary cell whose slot renders something other than a scalar (a
  // link, a badge with text) declares no full value; its rendered text is
  // what truncated, so that is what it discloses.
  const value = container.dataset.fullValue?.trim() || container.textContent?.trim() || ''
  if (!value) {
    hideTooltip()
    return
  }

  await showTooltip(container, value)
}

function showSelectionReasonTooltip(event: Event, row: Record<string, unknown>, index: number) {
  const anchor = event.currentTarget as HTMLElement | null
  const reason = rowSelectionState(row).reason
  if (!anchor || !reason) return

  activeSelectionTooltip = {
    anchor,
    rowIdentity: rowIdentity(row, index),
    value: reason,
  }
  void showTooltip(anchor, reason)
}

watch(
  () => visibleRows.value.map((row, index) => ({
    rowIdentity: rowIdentity(row, index),
    reason: rowSelectionState(row).reason,
  })),
  rows => {
    const active = activeSelectionTooltip
    if (!active) return
    if (activeTooltipAnchor !== active.anchor) {
      activeSelectionTooltip = null
      return
    }

    const current = rows.find(row => row.rowIdentity === active.rowIdentity)
    if (!current?.reason || !active.anchor.isConnected) {
      hideTooltip()
      return
    }
    if (current.reason !== active.value) {
      active.value = current.reason
      void showTooltip(active.anchor, current.reason)
    }
  },
  { flush: 'post' },
)

function leaveSelectionReasonTooltip(event: MouseEvent) {
  if (document.activeElement !== event.currentTarget) hideTooltip()
}

function syncPrimaryOverflow(event: MouseEvent) {
  void showPrimaryTooltip(event.currentTarget as HTMLElement | null)
}

/**
 * stepRowDisclosure moves the disclosure tooltip to the next (or previous)
 * truncated cell of a focused row: the keyboard counterpart of hovering a
 * cell. The row stays the only tab stop, so a long table does not grow a
 * stop per long cell, and a click or Enter on a cell still opens the row.
 * Returns false when nothing in the row is truncated, so the key keeps its
 * default behaviour.
 */
function stepRowDisclosure(row: HTMLElement, direction: 1 | -1): boolean {
  const candidates = [
    ...row.querySelectorAll<HTMLElement>('.k-table__primary-content, .k-table__cell-value'),
  ].filter(container => updatePrimaryOverflow(container))
  if (candidates.length === 0) return false
  const current = activeTooltipAnchor ? candidates.indexOf(activeTooltipAnchor) : -1
  const next = current < 0
    ? (direction === 1 ? 0 : candidates.length - 1)
    : (current + direction + candidates.length) % candidates.length
  void showPrimaryTooltip(candidates[next]!)
  return true
}

function syncRowPrimaryOverflow(event: FocusEvent) {
  const row = event.currentTarget as HTMLElement | null
  const target = event.target as Node | null
  if (target instanceof Element && target.closest('.k-table__selection-help')) return
  // A control focused inside a secondary cell discloses that cell; focus on
  // the row itself or inside the primary cell discloses the primary value.
  const cell = target instanceof Element ? target.closest<HTMLElement>('.k-table__cell-value') : null
  if (cell && row?.contains(cell)) {
    void showPrimaryTooltip(cell)
    return
  }
  const container = row?.querySelector<HTMLElement>('.k-table__primary-content') ?? null
  if (!row || !container || (target !== row && !container.contains(target))) {
    hideTooltip()
    return
  }
  void showPrimaryTooltip(container)
}

onMounted(() => {
  window.addEventListener('resize', hideTooltip)
  window.addEventListener('scroll', hideTooltip, true)
  window.addEventListener('resize', updateTableScrollHint)
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', hideTooltip)
  window.removeEventListener('scroll', hideTooltip, true)
  window.removeEventListener('resize', updateTableScrollHint)
  tableScrollRegion.value?.removeEventListener('scroll', updateTableScrollHint)
  tableScrollResizeObserver?.disconnect()
})

function clearFilters() {
  const next = Object.fromEntries(props.filters.map(filter => [filter.key, '']))
  if (currentQuery.value || hasFacetFilters.value) clearSelection()
  if (props.query === undefined) query.value = ''
  if (controlledFilterValues.value === undefined) {
    Object.keys(selectedFilters).forEach(key => { selectedFilters[key] = '' })
  }
  resetCursorHistory()
  if (props.page === undefined) page.value = 1
  emit('update:query', '')
  emit('update:filterValues', next)
  emit('update:page', 1)
  emitChange('filter', 1, null, { query: '', filters: next })
}

function previousPage() {
  if (!canPrevious.value) return
  const target = currentPage.value - 1
  const cursor = isServerPagination.value ? cursorHistory.value[target - 1] : null
  if (cursor === undefined) return
  setPage(target, cursor)
}

function nextPage() {
  if (!canNext.value) return
  const cursor = isServerPagination.value ? serverNextCursor.value : null
  if (isServerPagination.value && cursor === null) return
  const target = currentPage.value + 1
  if (isServerPagination.value) rememberCursor(target, cursor)
  setPage(target, cursor)
}

function rowAriaLabel(row: Record<string, unknown>, index: number): string | undefined {
  const label = typeof props.rowAriaLabel === 'function'
    ? props.rowAriaLabel(row, index)
    : props.rowAriaLabel
  return label || undefined
}

function isExplicitControlTarget(event: Event): boolean {
  const currentTarget = event.currentTarget as Element | null
  const target = event.target as Element | null
  if (!target || target === currentTarget) return false
  const element = target as Element | null
  const control = element?.closest?.(
    'a, button, input, label, select, textarea, summary, [contenteditable="true"], [role="button"], [role="link"], [tabindex]:not([tabindex="-1"])',
  )
  return Boolean(control && control !== currentTarget)
}

function isRowInteractive(row: Record<string, unknown>): boolean {
  return props.interactive && (props.rowInteractive?.(row) ?? true)
}

function onRowClick(row: Record<string, unknown>, event?: MouseEvent | KeyboardEvent) {
  if (!isRowInteractive(row) || (event && isExplicitControlTarget(event))) return
  emit('rowClick', row)
}

function onRowKeydown(row: Record<string, unknown>, event: KeyboardEvent) {
  if ((event.key === 'ArrowRight' || event.key === 'ArrowLeft') && event.target === event.currentTarget) {
    if (stepRowDisclosure(event.currentTarget as HTMLElement, event.key === 'ArrowRight' ? 1 : -1)) event.preventDefault()
    return
  }
  if (!isRowInteractive(row) || event.repeat || isExplicitControlTarget(event)) return
  if (event.key !== 'Enter' && event.key !== ' ' && event.key !== 'Spacebar') return
  event.preventDefault()
  onRowClick(row, event)
}
</script>

<template>
  <div
    ref="tableElement"
    v-bind="$attrs"
    class="k-table--resource"
    role="group"
    :aria-label="tableAriaLabel"
    tabindex="-1"
    data-resource-table
    :class="[`k-table--${variant}`, { 'k-table': !showEmptyGuide, 'k-table--workbench': appearance === 'workbench', 'k-table--compact': density === 'compact', 'k-table--selecting': selectionSurfaceVisible && selectedCount > 0, 'k-table--selection-help-external': selectionHelpMode === 'external' }]"
    :aria-busy="ariaBusy"
  >
    <!-- Keep the live region outside layout so background reads cannot move the table. -->
    <Teleport :to="tableElement?.closest('dialog, [aria-modal=true]') ?? 'body'">
      <span
        class="k-table__live"
        role="status"
        aria-live="polite"
        aria-atomic="true"
        style="block-size: 1px; clip: rect(0 0 0 0); clip-path: inset(50%); inline-size: 1px; margin: -1px; overflow: hidden; padding: 0; position: absolute; white-space: nowrap;"
      >
        {{ showInitialLoading && initialReadPending ? `Loading ${tableAriaLabel.toLocaleLowerCase()}` : refreshAnnouncement || (showEmptyGuide ? emptyText : '') }}
      </span>
    </Teleport>
    <div v-if="showInitialError" class="k-table__error" role="alert" aria-live="assertive">
      <AlertCircle class="k-table__error-icon" :stroke-width="1.75" aria-hidden="true" />
      <span class="k-table__error-message">{{ error }}</span>
      <button v-if="retryable" class="k-table__retry" type="button" :aria-disabled="retrying || undefined" :aria-busy="retrying || undefined" @click="requestRetry">{{ retrying ? 'Retrying…' : 'Retry' }}</button>
    </div>

    <div
      v-else-if="initialReadPending"
      class="k-table__loading k-delayed-loading"
      aria-hidden="true"
      data-loading-visual
      :data-pending-hidden="showInitialLoading ? undefined : 'true'"
    >
      <div v-if="hasConfiguredControls || (variant === 'queryable' && Boolean($slots['toolbar-end']))" class="k-table__loading-controls" aria-hidden="true">
        <div class="k-table__controls-start">
          <div v-if="searchable" class="k-loading-shimmer k-table__loading-control k-table__loading-control--search" />
          <div v-for="filter in filters" :key="filter.key" class="k-loading-shimmer k-table__loading-control k-table__loading-control--filter" />
          <div v-if="hasFacetFilters" class="k-loading-shimmer k-table__loading-control k-table__loading-control--clear" />
        </div>
      </div>
      <div class="k-table__loading-head" :style="{ '--k-table-loading-columns': skeletonColumns.length }">
        <div
          v-for="(column, index) in skeletonColumns"
          :key="column.key"
          class="k-loading-shimmer k-table__skeleton"
          :class="index === 0 ? 'k-table__skeleton--short' : ''"
        />
      </div>
      <div
        v-for="i in 5"
        :key="i"
        class="k-table__loading-row"
        :style="{ '--k-table-loading-columns': skeletonColumns.length }"
      >
        <div
          v-for="(column, index) in skeletonColumns"
          :key="column.key"
          class="k-loading-shimmer k-table__skeleton"
          :class="[
            index === 0 ? 'k-table__skeleton--wide' : '',
            index === 1 ? 'k-table__skeleton--mid' : '',
            index === 2 ? 'k-table__skeleton--small' : '',
          ]"
        />
      </div>
    </div>

    <FirstRunGuide v-else-if="showEmptyGuide" :title="emptyText" :steps="[]" :actions-visible="false">
      <template #icon><Inbox :stroke-width="1.75" aria-hidden="true" /></template>
    </FirstRunGuide>

    <template v-else>
      <div v-if="explicitReadState && error" class="k-table__stale" :role="staleMessageRole" :aria-live="staleMessageLive">
        <AlertCircle class="k-table__error-icon" :stroke-width="1.75" aria-hidden="true" />
        <span class="k-table__error-message">
          {{ stale ? 'Showing the last successful result. ' : '' }}{{ error }}
        </span>
        <button v-if="retryable" class="k-table__retry" type="button" :aria-disabled="retrying || undefined" :aria-busy="retrying || undefined" @click="requestRetry">{{ retrying ? 'Retrying…' : 'Retry' }}</button>
      </div>

      <div v-if="showControls || (canRenderToolbarSlot && Boolean($slots['toolbar-end'])) || selectionSurfaceVisible" class="k-table__toolbar-stack">
        <div
          v-if="showControls || (canRenderToolbarSlot && Boolean($slots['toolbar-end']))"
          class="k-table__controls"
          role="search"
          :aria-label="`Filter ${tableAriaLabel.toLocaleLowerCase()}`"
          :class="['k-table__toolbar-panel', { 'k-table__toolbar-panel--inactive': selectionToolbarActive }]"
          :aria-hidden="selectionToolbarActive ? 'true' : undefined"
          :inert="selectionToolbarActive"
        >
          <div class="k-table__controls-start">
            <div v-if="searchable" class="k-table__search">
              <span class="k-sr-only">Search {{ tableAriaLabel }}</span>
              <Search class="k-table__search-icon" :stroke-width="1.75" aria-hidden="true" />
              <input ref="searchInput" :value="currentQuery" class="k-table__search-input" type="search" :aria-label="`Search ${tableAriaLabel}`" :placeholder="searchPlaceholder" autocomplete="off" @input="setQuery(($event.target as HTMLInputElement).value)">
              <button v-if="currentQuery" class="k-table__search-clear" type="button" aria-label="Clear search" @click="clearQuery"><X :stroke-width="1.75" aria-hidden="true" /></button>
            </div>
            <ResourceTableFilter
              v-for="filter in filters"
              :key="filter.key"
              :definition="filter"
              :options="filterOptions[filter.key]"
              :model-value="currentFilters[filter.key] || ''"
              @update:model-value="setFilter(filter.key, $event)"
            />
            <button v-if="hasFacetFilters" class="k-table__clear-filters" type="button" @click="clearFilters">{{ clearActionLabel }}</button>
          </div>
          <div v-if="slots['toolbar-end']" class="k-table__controls-end">
            <slot name="toolbar-end" />
          </div>
        </div>

        <div
          v-if="selectionSurfaceVisible"
          class="k-table__selection-bar"
          :class="['k-table__toolbar-panel', { 'k-table__toolbar-panel--inactive': !selectionToolbarActive }]"
          :aria-hidden="!selectionToolbarActive ? 'true' : undefined"
          :inert="!selectionToolbarActive"
        >
          <div class="k-table__selection-summary">
            <p class="k-table__selection-count">{{ selectedCount }} selected</p>
            <button
              v-if="showSelectAllFiltered"
              class="k-table__clear-selection k-table__select-all"
              type="button"
              :disabled="selectionDisabled"
              @click="selectAllFiltered"
            >
              Select all {{ eligibleFilteredKeys.length }}
            </button>
            <button ref="clearSelectionButton" class="k-table__clear-selection" type="button" :disabled="clearSelectionDisabled" @click="clearSelectionFromToolbar">
              Clear selection
            </button>
          </div>
          <div class="k-table__selection-actions">
            <slot name="selection-actions" :selectedKeys="normalizedSelectedKeys" :keys="normalizedSelectedKeys" :count="selectedCount" />
          </div>
          <div
            v-if="selectionProgressPercent !== null"
            class="k-table__progress-track"
            role="progressbar"
            aria-label="Bulk action progress"
            :aria-valuemin="0"
            :aria-valuemax="selectionProgress?.total"
            :aria-valuenow="Math.min(selectionProgress?.total ?? 0, Math.max(0, selectionProgress?.done ?? 0))"
          >
            <div class="k-table__progress-fill" :style="{ width: `${selectionProgressPercent}%` }" />
          </div>
        </div>
      </div>

      <span v-if="selectable" class="k-table__selection-live" role="status" aria-live="polite" aria-atomic="true">
        {{ selectionAnnouncement }}
      </span>

      <p v-if="tableHasHorizontalOverflow" :id="tableScrollHintID" class="k-table__scroll-hint">
        <MoveLeft v-if="tableScrollAtEnd" :stroke-width="1.75" aria-hidden="true" />
        <MoveHorizontal v-else :stroke-width="1.75" aria-hidden="true" />
        <span>{{ tableScrollHintText }}</span>
      </p>
      <div
        ref="tableScrollRegion"
        class="k-table__scroll"
        role="region"
        :aria-label="`${tableAriaLabel} scroll area`"
        :aria-describedby="tableHasHorizontalOverflow ? tableScrollHintID : undefined"
        tabindex="0"
      >
        <table class="k-table__table" :aria-label="tableAriaLabel">
          <thead v-if="!confirmedEmptyInventory || selectedCount > 0"><tr class="k-table__head-row">
            <th v-if="selectionSurfaceVisible" class="k-table__heading k-table__selection-heading" scope="col">
              <label class="k-table__checkbox-target">
                <input
                  ref="headerSelectionCheckbox"
                  class="k-table__checkbox"
                  type="checkbox"
                  :checked="selectionOnPage.allSelected"
                  :indeterminate="selectionOnPage.partiallySelected"
                  :aria-checked="selectionOnPage.partiallySelected ? 'mixed' : undefined"
                  :aria-label="`Select all eligible ${tableAriaLabel.toLocaleLowerCase()} on this page`"
                  :disabled="selectionDisabled || eligiblePageKeys.length === 0"
                  @change="togglePageSelection(($event.target as HTMLInputElement).checked)"
                >
              </label>
            </th>
            <th v-for="col in visibleColumns" :key="col.key" scope="col" class="k-table__heading" :class="[`k-table__heading--${col.align ?? 'start'}`, { 'k-table__heading--primary': col.key === primaryColumnKey }]" :aria-label="col.ariaLabel || col.label || col.key" :aria-sort="sortAriaValue(col)">
              <button
                v-if="col.sortable"
                type="button"
                class="k-table__sort-button"
                :class="{ 'k-table__sort-button--active': currentSort?.key === col.key }"
                :aria-label="sortActionLabel(col)"
                @click="toggleSort(col)"
              >
                <span>{{ col.label }}</span>
                <component
                  :is="currentSort?.key !== col.key ? ArrowUpDown : currentSort.direction === 'asc' ? ArrowUp : ArrowDown"
                  class="k-table__sort-icon"
                  aria-hidden="true"
                />
              </button>
              <template v-else>{{ col.label }}</template>
            </th>
            <th v-if="actionsColumn" scope="col" class="k-table__heading k-table__heading--end k-table__heading--actions" :aria-label="actionsColumn.ariaLabel || actionsColumn.label || 'Actions'">
              <span class="k-sr-only">{{ actionsColumn.ariaLabel || actionsColumn.label || 'Actions' }}</span>
            </th>
          </tr></thead>
          <tbody>
            <template v-for="(row, i) in visibleRows" :key="rowIdentity(row, i)">
              <tr
                class="k-table__row"
                :class="{
                  'k-table__row--interactive': isRowInteractive(row),
                  'k-table__row--selected': selectionSurfaceVisible && isRowSelected(row) && rowSelectionState(row).selectable,
                }"
                :tabindex="isRowInteractive(row) ? 0 : undefined"
                :aria-label="isRowInteractive(row) ? rowAriaLabel(row, i) : undefined"
                @click="onRowClick(row, $event)"
                @focusin="syncRowPrimaryOverflow"
                @focusout="hideTooltip"
                @keydown="onRowKeydown(row, $event)"
              >
                <td v-if="selectionSurfaceVisible" class="k-table__cell k-table__selection-cell">
                  <label
                    class="k-table__checkbox-target"
                    :class="{ 'k-table__checkbox-target--explained': selectionHelpMode !== 'external' && !!rowSelectionState(row).reason }"
                    @mousedown="onSelectionTargetMousedown"
                  >
                    <input
                      class="k-table__checkbox"
                      type="checkbox"
                      :checked="isRowSelected(row)"
                      :aria-label="selectionCheckboxLabel(row, i)"
                      :aria-describedby="selectionDescription(row) ? selectionReasonID(i) : undefined"
                      :disabled="selectionDisabled || !rowSelectionState(row).selectable"
                      @click="onSelectionCheckboxClick"
                      @keydown="onSelectionCheckboxKeydown"
                      @change="toggleRowSelection(row, ($event.target as HTMLInputElement).checked)"
                    >
                  </label>
                  <span v-if="selectionDescription(row)" :id="selectionReasonID(i)" class="k-table__selection-reason">
                    {{ selectionDescription(row) }}
                  </span>
                  <button
                    v-if="selectionHelpMode !== 'external' && rowSelectionState(row).reason"
                    class="k-table__selection-help"
                    type="button"
                    :aria-label="selectionHelpLabel(row, i)"
                    :aria-describedby="selectionReasonID(i)"
                    @mouseenter="showSelectionReasonTooltip($event, row, i)"
                    @mouseleave="leaveSelectionReasonTooltip"
                    @focusin.stop="showSelectionReasonTooltip($event, row, i)"
                    @focusout.stop="hideTooltip"
                    @click.stop="showSelectionReasonTooltip($event, row, i)"
                    @keydown.esc.stop="hideTooltip"
                  >
                    <Info :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </td>
                <td v-for="col in visibleColumns" :key="col.key" class="k-table__cell" :class="[`k-table__cell--${col.align ?? 'start'}`, { 'k-table__cell--primary': col.key === primaryColumnKey }]">
                  <div v-if="col.key === primaryColumnKey" class="k-table__primary-content" :data-full-value="primaryValue(row)" :data-value-truncated="col.isValueTruncated?.(row) || undefined" @mouseenter="syncPrimaryOverflow" @mouseleave="hideTooltip">
                    <span class="k-table__primary-value" :style="primaryValueStyle">
                      <slot :name="col.key" :value="row[col.key]" :row="row">{{ row[col.key] }}</slot>
                    </span>
                  </div>
                  <div v-else class="k-table__cell-value" :style="cellValueStyle(col)" :data-full-value="cellValue(row, col)" @mouseenter="syncPrimaryOverflow" @mouseleave="hideTooltip">
                    <slot :name="col.key" :value="row[col.key]" :row="row">{{ row[col.key] }}</slot>
                  </div>
                </td>
                <td v-if="actionsColumn" class="k-table__cell k-table__cell--end k-table__cell--actions">
                  <div class="k-table__row-actions k-table__primary-actions">
                    <slot :name="actionsColumn.key" :value="row[actionsColumn.key]" :row="row">{{ row[actionsColumn.key] }}</slot>
                  </div>
                </td>
              </tr>
              <slot name="after-row" :row="row" :column-count="renderedColumnCount" />
            </template>
            <tr v-if="showPendingBody"><td :colspan="renderedColumnCount" class="k-table__pending-cell" role="status" aria-live="polite">
              <p class="k-table__pending-label">{{ pendingBodyText }}</p>
            </td></tr>
            <tr v-else-if="visibleRows.length === 0"><td :colspan="renderedColumnCount" class="k-table__empty-cell">
              <Inbox class="k-table__empty-icon" :stroke-width="1.25" aria-hidden="true" />
              <p class="k-table__empty-label" role="status" aria-live="polite" aria-atomic="true">{{ emptyServerPage ? 'No results on this page.' : activeFilters ? noMatchText : emptyText }}</p>
              <button v-if="activeFilters && !emptyServerPage" type="button" class="k-btn k-btn--ghost k-btn--sm k-table__empty-reset" @click="clearFilters">
                Reset filters
              </button>
            </td></tr>
          </tbody>
        </table>
      </div>

      <footer v-if="showPagination" class="k-table__pagination" aria-label="Table pagination">
        <div class="k-table__range" aria-live="polite">
          <template v-if="emptyServerPage">No results on this page<template v-if="serverTotal !== null"> · <strong>{{ serverTotal }}</strong> total</template></template>
          <template v-else-if="isServerPagination && serverTotal !== null && visibleRows.length">Showing <strong>{{ visibleRange.start }}–{{ visibleRange.end }}</strong> of <strong>{{ serverTotal }}</strong></template>
          <template v-else-if="isServerPagination && visibleRows.length">Showing <strong>{{ visibleRange.start }}–{{ visibleRange.end }}</strong></template>
          <template v-else-if="filteredRows.length">Showing <strong>{{ visibleRange.start }}–{{ visibleRange.end }}</strong> of <strong>{{ filteredRows.length }}</strong></template>
          <template v-else>Showing <strong>0</strong> results</template>
        </div>
        <div class="k-table__page-size">
          <label :id="`${componentID}-page-size-label`" :for="`${componentID}-page-size`">Rows per page</label>
          <FormSelect
            :id="`${componentID}-page-size`"
            compact
            :model-value="String(currentPageSize)"
            :options="normalizedPageSizes.map((size) => ({ value: String(size), label: String(size) }))"
            :labelledby="`${componentID}-page-size-label`"
            @update:model-value="setPageSize(Number($event))"
          />
        </div>
        <div class="k-table__page-actions">
          <button class="k-table__page-button" type="button" aria-label="Previous page" :aria-disabled="!canPrevious" @click="previousPage"><ChevronLeft :stroke-width="1.75" aria-hidden="true" /></button>
          <span class="k-table__page-indicator" aria-live="polite">
            <template v-if="isServerPagination && serverTotal === null">Page {{ currentPage }}</template>
            <template v-else>{{ currentPage }} / {{ totalPages }}</template>
          </span>
          <button class="k-table__page-button" type="button" aria-label="Next page" :aria-disabled="!canNext" @click="nextPage"><ChevronRight :stroke-width="1.75" aria-hidden="true" /></button>
        </div>
      </footer>
    </template>
  </div>

  <Teleport to="body">
    <div
      v-if="primaryTooltip"
      ref="primaryTooltipElement"
      class="k-table__primary-tooltip"
      :class="{ 'k-table__primary-tooltip--positioned': primaryTooltip.positioned }"
      :style="{ left: `${primaryTooltip.left}px`, top: `${primaryTooltip.top}px` }"
      aria-hidden="true"
    >
      {{ primaryTooltip.value }}
    </div>
  </Teleport>
</template>
