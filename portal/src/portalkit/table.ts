export interface TableFilterOption {
  value: string
  label: string
}

export interface TableFilterDefinition {
  key: string
  label: string
  allLabel?: string
  options?: TableFilterOption[]
  /** Bespoke select-only listbox by default; resource inventories opt into search. */
  control?: 'select' | 'combobox'
  searchPlaceholder?: string
}

export type TableFilterState = Record<string, string>

/** Client pagination is the default; server mode renders one supplied page. */
export type TablePaginationMode = 'client' | 'server'

export type TableSortDirection = 'asc' | 'desc'

/** One active column sort. A null sort value means that no column is active. */
export interface TableSort {
  key: string
  direction: TableSortDirection
}

/** Values that can participate in a ResourceTable column sort. */
export type TableSortValue = string | number | boolean | Date | null | undefined

/** Primitive stable key used by ResourceTable's opt-in row selection. */
export type TableSelectionKey = string | number

/** One authoritative client row after applying its stable key and eligibility. */
export interface TableSelectionCandidate {
  key: TableSelectionKey
  selectable: boolean
}

/** Remove duplicate controlled keys without collapsing numeric and string IDs. */
export function uniqueSelectionKeys(keys: readonly TableSelectionKey[]): TableSelectionKey[] {
  return [...new Set(keys)]
}

/** Keep selected keys that remain present and eligible in a complete client result. */
export function pruneClientSelectionKeys(
  selectedKeys: readonly TableSelectionKey[],
  authoritativeRows: readonly TableSelectionCandidate[],
): TableSelectionKey[] {
  const eligibleKeys = new Set(authoritativeRows.filter(row => row.selectable).map(row => row.key))
  return uniqueSelectionKeys(selectedKeys).filter(key => eligibleKeys.has(key))
}

/** Report selection state for the eligible rows on one rendered page only. */
export function selectionPageState(
  selectedKeys: readonly TableSelectionKey[],
  pageKeys: readonly TableSelectionKey[],
): { allSelected: boolean; partiallySelected: boolean } {
  const selected = new Set(selectedKeys)
  const selectedCount = pageKeys.reduce<number>((count, key) => count + (selected.has(key) ? 1 : 0), 0)
  return {
    allSelected: pageKeys.length > 0 && selectedCount === pageKeys.length,
    partiallySelected: selectedCount > 0 && selectedCount < pageKeys.length,
  }
}

/** Toggle eligible keys on one page while retaining keys from every other page. */
export function updatePageSelection(
  selectedKeys: readonly TableSelectionKey[],
  pageKeys: readonly TableSelectionKey[],
  checked: boolean,
): TableSelectionKey[] {
  const normalized = uniqueSelectionKeys(selectedKeys)
  const pageSet = new Set(pageKeys)
  if (!checked) return normalized.filter(key => !pageSet.has(key))

  const next = [...normalized]
  const present = new Set(next)
  pageKeys.forEach(key => {
    if (present.has(key)) return
    present.add(key)
    next.push(key)
  })
  return next
}

/**
 * Select or deselect every eligible key inclusively between `anchorKey` and
 * `targetKey` in `orderedEligiblePageKeys`, preserving keys from other pages.
 * Falls back to toggling `[targetKey]` when `anchorKey` is null or absent from
 * `orderedEligiblePageKeys`.
 */
export function selectRangeKeys(
  selectedKeys: readonly TableSelectionKey[],
  orderedEligiblePageKeys: readonly TableSelectionKey[],
  anchorKey: TableSelectionKey | null,
  targetKey: TableSelectionKey,
  checked: boolean,
): TableSelectionKey[] {
  const targetIndex = orderedEligiblePageKeys.indexOf(targetKey)
  const anchorIndex = anchorKey === null ? -1 : orderedEligiblePageKeys.indexOf(anchorKey)
  if (targetIndex === -1 || anchorIndex === -1) {
    return updatePageSelection(selectedKeys, [targetKey], checked)
  }
  const start = Math.min(anchorIndex, targetIndex)
  const end = Math.max(anchorIndex, targetIndex)
  const rangeKeys = orderedEligiblePageKeys.slice(start, end + 1)
  return updatePageSelection(selectedKeys, rangeKeys, checked)
}

/** Metadata returned with one server-fetched page. Cursor values are opaque. */
export interface TablePageInfo {
  hasNext?: boolean
  nextCursor?: string | null
  total?: number | null
}

export interface FirstCursorPageInput {
  page: number
  cursor?: string | null
  pageInfo?: TablePageInfo | null
}

/**
 * Return true only for an authoritative, complete first cursor page.
 * Missing cursor/next-cursor values are accepted only in their first-page
 * positions; a missing `hasNext` is deliberately not treated as complete.
 */
export function isCompleteFirstCursorPage(input: FirstCursorPageInput): boolean {
  return input.page === 1
    && (input.cursor === null || input.cursor === undefined)
    && input.pageInfo?.hasNext === false
    && (input.pageInfo.nextCursor === null || input.pageInfo.nextCursor === undefined)
}

/** A typed page envelope for adapters that keep rows and metadata together. */
export interface CursorPage<T> extends TablePageInfo {
  items: T[]
}

/** Pure state for a cursor-backed table. `pageCursors[n]` fetches page n + 1. */
export interface CursorPagerState<Filters extends TableFilterState = TableFilterState> {
  page: number
  pageSize: number
  query: string
  filters: Filters
  /** Optional server sort. Omitted when the table has not configured sorting. */
  sort?: TableSort | null
  cursor: string | null
  nextCursor: string | null
  /** Undefined entries mean that page has not been reached and saved yet. */
  pageCursors: Array<string | null | undefined>
  hasNext: boolean
  total: number | null
}

export interface CursorPagerRequest<Filters extends TableFilterState = TableFilterState> {
  page: number
  pageSize: number
  query: string
  filters: Filters
  /** Optional server sort. Omitted when the table has not configured sorting. */
  sort?: TableSort | null
  cursor: string | null
}

export type TableChangeReason = 'page' | 'page-size' | 'query' | 'filter' | 'sort'

export interface ResourceTableChange<Filters extends TableFilterState = TableFilterState> {
  reason: TableChangeReason
  page: number
  pageSize: number
  query: string
  filters: Filters
  cursor: string | null
  /** Present when the table has configured sorting. */
  sort?: TableSort | null
}

function safePageSize(pageSize: number): number {
  return Number.isFinite(pageSize) && pageSize > 0 ? Math.floor(pageSize) : 1
}

function safePage(page: number): number {
  return Number.isFinite(page) && page > 0 ? Math.floor(page) : 1
}

function safeTotal(total: number | null | undefined): number | null {
  if (total === null || total === undefined) return null
  return Number.isFinite(total) && total >= 0 ? Math.floor(total) : null
}

function copyFilters<Filters extends TableFilterState>(filters: Filters): Filters {
  return { ...filters } as Filters
}

/** Return a shallow clone of a TableSort, or null when unset. */
export function cloneTableSort(sort: TableSort | null | undefined): TableSort | null {
  return sort ? { key: sort.key, direction: sort.direction } : null
}

function copySort(sort: TableSort | null | undefined): TableSort | null | undefined {
  return sort === undefined ? undefined : cloneTableSort(sort)
}

function sameSort(left: TableSort | null | undefined, right: TableSort | null | undefined): boolean {
  if (left === undefined || right === undefined) return left === right
  if (left === null || right === null) return left === right
  return left?.key === right?.key && left?.direction === right?.direction
}

type NormalizedSortValue = number | string

function normalizeSortValue(value: unknown): NormalizedSortValue | null {
  if (typeof value === 'string') return value
  if (typeof value === 'number') return Number.isFinite(value) ? value : null
  if (typeof value === 'boolean') return Number(value)
  if (value instanceof Date) {
    const timestamp = value.getTime()
    return Number.isFinite(timestamp) ? timestamp : null
  }
  return null
}

function compareNormalizedSortValues(
  left: NormalizedSortValue,
  right: NormalizedSortValue,
  collator: Intl.Collator,
): number {
  if (typeof left === 'number' && typeof right === 'number') {
    return left < right ? -1 : left > right ? 1 : 0
  }
  if (typeof left !== typeof right) return typeof left === 'number' ? -1 : 1
  return collator.compare(String(left), String(right))
}

/** Sort a copy of rows stably; missing and invalid values remain last in either direction. */
export function sortTableRows<T>(
  rows: readonly T[],
  sort: TableSort | null | undefined,
  valueForRow: (row: T) => unknown,
): T[] {
  if (!sort) return [...rows]
  const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
  return rows
    .map((row, index) => {
      const value = valueForRow(row)
      return { row, index, normalized: normalizeSortValue(value) }
    })
    .sort((left, right) => {
      if (left.normalized === null || right.normalized === null) {
        if (left.normalized === null && right.normalized !== null) return 1
        if (left.normalized !== null && right.normalized === null) return -1
        return left.index - right.index
      }
      const comparison = compareNormalizedSortValues(left.normalized, right.normalized, collator)
      return comparison === 0 ? left.index - right.index : (sort.direction === 'desc' ? -comparison : comparison)
    })
    .map(entry => entry.row)
}

function sameFilterState(left: TableFilterState, right: TableFilterState): boolean {
  const leftKeys = Object.keys(left)
  const rightKeys = Object.keys(right)
  if (leftKeys.length !== rightKeys.length) return false
  return leftKeys.every(key => left[key] === right[key])
}

/** Create deterministic cursor state without inspecting or interpreting tokens. */
export function createCursorPager<Filters extends TableFilterState = TableFilterState>(
  initial: Partial<CursorPagerState<Filters>> = {},
): CursorPagerState<Filters> {
  const page = safePage(initial.page ?? 1)
  const pageCursors = initial.pageCursors?.map(cursor => cursor) ?? []
  while (pageCursors.length < page) pageCursors.push(undefined)
  if (pageCursors.length === 0) pageCursors.push(null)
  if (initial.cursor !== undefined) pageCursors[page - 1] = initial.cursor ?? null
  if (page === 1 && pageCursors[0] === undefined) pageCursors[0] = null
  const cursor = initial.cursor ?? pageCursors[page - 1] ?? null

  return {
    page,
    pageSize: safePageSize(initial.pageSize ?? 10),
    query: initial.query ?? '',
    filters: copyFilters((initial.filters ?? {}) as Filters),
    ...(initial.sort === undefined ? {} : { sort: copySort(initial.sort) }),
    cursor,
    nextCursor: initial.nextCursor ?? null,
    pageCursors,
    hasNext: initial.hasNext ?? false,
    total: safeTotal(initial.total),
  }
}

/** Convert state to the exact request inputs consumed by a list adapter. */
export function cursorPagerRequest<Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
): CursorPagerRequest<Filters> {
  return {
    page: safePage(state.page),
    pageSize: safePageSize(state.pageSize),
    query: state.query,
    filters: copyFilters(state.filters),
    ...(state.sort === undefined ? {} : { sort: copySort(state.sort) }),
    cursor: state.cursor ?? null,
  }
}

/** Reset page and all saved cursors after a query-shape change. */
export function resetCursorPager<Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
  changes: Partial<Pick<CursorPagerState<Filters>, 'pageSize' | 'query' | 'filters' | 'sort'>> = {},
): CursorPagerState<Filters> {
  const sort = changes.sort === undefined ? state.sort : changes.sort
  return {
    ...state,
    page: 1,
    pageSize: safePageSize(changes.pageSize ?? state.pageSize),
    query: changes.query ?? state.query,
    filters: copyFilters((changes.filters ?? state.filters) as Filters),
    ...(sort === undefined ? {} : { sort: copySort(sort) }),
    cursor: null,
    nextCursor: null,
    pageCursors: [null],
    hasNext: false,
    total: null,
  }
}

/** Apply controlled values; page-size, query, filters, and sort reset cursors. */
export function updateCursorPager<Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
  changes: Partial<Pick<CursorPagerState<Filters>, 'page' | 'pageSize' | 'query' | 'filters' | 'sort' | 'cursor'>>,
): CursorPagerState<Filters> {
  const nextPageSize = safePageSize(changes.pageSize ?? state.pageSize)
  const nextQuery = changes.query ?? state.query
  const nextFilters = (changes.filters ?? state.filters) as Filters
  const nextSort = changes.sort === undefined ? state.sort : changes.sort
  const reset = nextPageSize !== state.pageSize
    || nextQuery !== state.query
    || !sameFilterState(state.filters, nextFilters)
    || (changes.sort !== undefined && !sameSort(state.sort, nextSort))
  if (reset) return resetCursorPager(state, {
    pageSize: nextPageSize,
    query: nextQuery,
    filters: nextFilters,
    ...(changes.sort === undefined ? {} : { sort: nextSort }),
  })

  if (changes.page === undefined && changes.cursor === undefined) {
    return { ...state, pageSize: nextPageSize, query: nextQuery, filters: copyFilters(nextFilters) }
  }

  const page = safePage(changes.page ?? state.page)
  const pageCursors = [...state.pageCursors]
  while (pageCursors.length < page) pageCursors.push(undefined)
  const cursor = changes.cursor === undefined ? pageCursors[page - 1] ?? null : changes.cursor ?? null
  pageCursors[page - 1] = cursor
  return {
    ...state,
    page,
    pageSize: nextPageSize,
    query: nextQuery,
    filters: copyFilters(nextFilters),
    ...(state.sort === undefined ? {} : { sort: copySort(state.sort) }),
    cursor,
    nextCursor: null,
    hasNext: false,
    pageCursors,
  }
}

/** Apply server metadata without inventing an exact total or cursor. */
export function applyCursorPage<T, Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
  page: CursorPage<T>,
): CursorPagerState<Filters> {
  const nextCursor = page.nextCursor ?? null
  return {
    ...state,
    nextCursor,
    hasNext: page.hasNext ?? nextCursor !== null,
    total: safeTotal(page.total),
  }
}

/** Advance only when the response supplies both permission and an opaque token. */
export function nextCursorPager<Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
): CursorPagerState<Filters> {
  if (!state.hasNext || state.nextCursor === null) return state
  const page = state.page + 1
  const pageCursors = state.pageCursors.slice(0, page)
  pageCursors[page - 1] = state.nextCursor
  return {
    ...state,
    page,
    cursor: state.nextCursor,
    nextCursor: null,
    pageCursors,
    hasNext: false,
  }
}

/** Move back using the saved request cursor for the target page. */
export function previousCursorPager<Filters extends TableFilterState = TableFilterState>(
  state: CursorPagerState<Filters>,
): CursorPagerState<Filters> {
  if (state.page <= 1) return state
  const page = state.page - 1
  const pageCursors = state.pageCursors.slice(0, page)
  const cursor = pageCursors[page - 1]
  if (cursor === undefined) return state
  return {
    ...state,
    page,
    cursor,
    nextCursor: null,
    pageCursors,
    hasNext: false,
  }
}

/** Compute a range for already-paged rows without pretending they are all rows. */
export function cursorPageRange(
  page: number,
  pageSize: number,
  itemCount: number,
  total?: number | null,
): { start: number; end: number } {
  if (itemCount <= 0) return { start: 0, end: 0 }
  const start = (safePage(page) - 1) * safePageSize(pageSize) + 1
  const end = start + Math.max(0, itemCount) - 1
  return { start, end: total === null || total === undefined ? end : Math.min(Math.max(0, total), end) }
}

function scalarText(value: unknown): string {
  if (value === null || value === undefined) return ''
  if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') return String(value)
  return ''
}

function collectText(value: unknown, seen: Set<unknown>): string[] {
  const scalar = scalarText(value)
  if (scalar) return [scalar]
  if (!value || typeof value !== 'object' || seen.has(value)) return []
  seen.add(value)
  if (Array.isArray(value)) return value.flatMap(item => collectText(item, seen))
  return Object.values(value as Record<string, unknown>).flatMap(item => collectText(item, seen))
}

export function tableSearchText(row: Record<string, unknown>, keys?: string[]): string {
  const values = keys?.length ? keys.map(key => row[key]) : Object.values(row)
  return values.flatMap(value => collectText(value, new Set())).join(' ').toLocaleLowerCase()
}

export function tableFilterValues(value: unknown): string[] {
  if (Array.isArray(value)) return value.flatMap(tableFilterValues)
  const text = scalarText(value).trim()
  return text ? [text] : []
}

export function deriveTableFilterOptions(
  rows: Array<Record<string, unknown>>,
  definition: TableFilterDefinition,
): TableFilterOption[] {
  if (definition.options) return definition.options
  const values = new Set<string>()
  rows.forEach(row => tableFilterValues(row[definition.key]).forEach(value => values.add(value)))
  return [...values]
    .sort((left, right) => left.localeCompare(right, undefined, { numeric: true, sensitivity: 'base' }))
    .map(value => ({ value, label: value }))
}

export function filterTableRows(
  rows: Array<Record<string, unknown>>,
  query: string,
  searchKeys: string[] | undefined,
  selectedFilters: Record<string, string>,
): Array<Record<string, unknown>> {
  const normalizedQuery = query.trim().toLocaleLowerCase()
  return rows.filter(row => {
    if (normalizedQuery && !tableSearchText(row, searchKeys).includes(normalizedQuery)) return false
    return Object.entries(selectedFilters).every(([key, selected]) =>
      !selected || tableFilterValues(row[key]).some(value => value === selected),
    )
  })
}

export function tablePageCount(total: number, pageSize: number): number {
  return Math.max(1, Math.ceil(Math.max(0, total) / Math.max(1, pageSize)))
}

export function paginateTableRows(
  rows: Array<Record<string, unknown>>,
  page: number,
  pageSize: number,
): Array<Record<string, unknown>> {
  const safeSize = Math.max(1, pageSize)
  const safePage = Math.max(1, Math.min(page, tablePageCount(rows.length, safeSize)))
  const start = (safePage - 1) * safeSize
  return rows.slice(start, start + safeSize)
}

export function tableRange(total: number, page: number, pageSize: number): { start: number; end: number } {
  if (total <= 0) return { start: 0, end: 0 }
  const safeSize = Math.max(1, pageSize)
  const safePage = Math.max(1, Math.min(page, tablePageCount(total, safeSize)))
  const start = (safePage - 1) * safeSize + 1
  return { start, end: Math.min(total, start + safeSize - 1) }
}
