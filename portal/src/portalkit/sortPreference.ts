import { readPreferenceItem, writePreferenceItem, type PreferenceStorage } from './preferenceStorage'
import { cloneTableSort, type TableSort, type TableSortDirection } from './table'

export type SortPreferenceStorage = PreferenceStorage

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

export function readSortPreference(
  key: string,
  fallback: TableSort | null = null,
  options?: ReadSortPreferenceOptions,
): TableSort | null {
  return parseSortPreference(readPreferenceItem(key, options?.storage), options?.allowedKeys)
    ?? cloneTableSort(fallback)
}

export function writeSortPreference(
  key: string,
  sort: TableSort | null,
  storage?: SortPreferenceStorage | null,
): void {
  if (sort === null) {
    writePreferenceItem(key, null, storage)
    return
  }
  if (isTableSort(sort)) {
    writePreferenceItem(key, JSON.stringify({ key: sort.key, direction: sort.direction }), storage)
  }
}
