import type { TableSort, TableSortDirection } from './table'

export interface SortPreferenceStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem?(key: string): void
}

export interface ReadSortPreferenceOptions {
  allowedKeys?: readonly string[] | ReadonlySet<string>
  storage?: SortPreferenceStorage | null
}

export function isTableSortDirection(value: unknown): value is TableSortDirection {
  return value === 'asc' || value === 'desc'
}

export function isTableSort(value: unknown): value is TableSort {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const candidate = value as Record<string, unknown>
  return typeof candidate.key === 'string'
    && candidate.key.length > 0
    && isTableSortDirection(candidate.direction)
}

function isAllowedKey(key: string, allowedKeys?: readonly string[] | ReadonlySet<string>): boolean {
  if (allowedKeys === undefined) return true
  if (allowedKeys instanceof Set) return allowedKeys.has(key)
  return Array.isArray(allowedKeys) ? allowedKeys.includes(key) : false
}

export function parseSortPreference(
  raw: string | null | undefined,
  allowedKeys?: readonly string[] | ReadonlySet<string>,
): TableSort | null {
  if (!raw) return null
  try {
    const parsed: unknown = JSON.parse(raw)
    if (!isTableSort(parsed)) return null
    if (!isAllowedKey(parsed.key, allowedKeys)) return null
    return { key: parsed.key, direction: parsed.direction }
  } catch {
    return null
  }
}

function cloneSort(sort: TableSort | null | undefined): TableSort | null {
  return sort ? { key: sort.key, direction: sort.direction } : null
}

export function readSortPreference(
  key: string,
  fallback: TableSort | null = null,
  options?: ReadSortPreferenceOptions,
): TableSort | null {
  const normalizedKey = typeof key === 'string' ? key.trim() : ''
  if (!normalizedKey) return cloneSort(fallback)
  try {
    const target = resolveStorage(options?.storage)
    if (!target) return cloneSort(fallback)
    return parseSortPreference(target.getItem(normalizedKey), options?.allowedKeys) ?? cloneSort(fallback)
  } catch {
    return cloneSort(fallback)
  }
}

export function writeSortPreference(
  key: string,
  sort: TableSort | null,
  storage?: SortPreferenceStorage | null,
): void {
  const normalizedKey = typeof key === 'string' ? key.trim() : ''
  if (!normalizedKey) return
  try {
    const target = resolveStorage(storage)
    if (!target) return
    if (sort === null) {
      target.removeItem?.(normalizedKey)
      return
    }
    if (isTableSort(sort)) {
      target.setItem(normalizedKey, JSON.stringify({ key: sort.key, direction: sort.direction }))
    }
  } catch {
    // Sort is a progressive preference. Storage policy or quota failures
    // must not interrupt the UI state owned by the caller.
  }
}

function resolveStorage(storage?: SortPreferenceStorage | null): SortPreferenceStorage | null {
  if (storage !== undefined) return storage
  try {
    const candidate = typeof window !== 'undefined'
      ? window.localStorage
      : typeof globalThis !== 'undefined'
        ? (globalThis as { localStorage?: unknown }).localStorage
        : undefined
    if (
      candidate
      && typeof (candidate as SortPreferenceStorage).getItem === 'function'
      && typeof (candidate as SortPreferenceStorage).setItem === 'function'
    ) {
      return candidate as SortPreferenceStorage
    }
    return null
  } catch {
    return null
  }
}
