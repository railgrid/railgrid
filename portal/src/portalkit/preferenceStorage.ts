export interface PreferenceStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem?(key: string): void
}

export function resolvePreferenceStorage(storage?: PreferenceStorage | null): PreferenceStorage | null {
  if (storage !== undefined) return storage
  try {
    const candidate = typeof window !== 'undefined'
      ? window.localStorage
      : typeof globalThis !== 'undefined'
        ? (globalThis as { localStorage?: unknown }).localStorage
        : undefined
    if (
      candidate
      && typeof (candidate as PreferenceStorage).getItem === 'function'
      && typeof (candidate as PreferenceStorage).setItem === 'function'
    ) {
      return candidate as PreferenceStorage
    }
    return null
  } catch {
    return null
  }
}

export function readPreferenceItem(
  key: string,
  storage?: PreferenceStorage | null,
): string | null {
  const normalizedKey = typeof key === 'string' ? key.trim() : ''
  if (!normalizedKey) return null
  try {
    return resolvePreferenceStorage(storage)?.getItem(normalizedKey) ?? null
  } catch {
    return null
  }
}

export function writePreferenceItem(
  key: string,
  value: string | null,
  storage?: PreferenceStorage | null,
): void {
  const normalizedKey = typeof key === 'string' ? key.trim() : ''
  if (!normalizedKey) return
  try {
    const target = resolvePreferenceStorage(storage)
    if (!target) return
    if (value === null) {
      target.removeItem?.(normalizedKey)
      return
    }
    target.setItem(normalizedKey, value)
  } catch {
    // View preferences are progressive enhancements. Storage policy or quota
    // failures must not interrupt the UI state owned by the caller.
  }
}
