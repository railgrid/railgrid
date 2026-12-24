export const CHUNK_RELOAD_STORAGE_KEY = 'railgrid:chunk-reload'
export const CHUNK_RELOAD_WINDOW_MS = 15_000

const CHUNK_LOAD_ERROR_PATTERNS = [
  /Failed to fetch dynamically imported module/i,
  /Importing a module script failed/i,
  /error loading dynamically imported module/i,
  /Unable to preload CSS/i,
  /Loading chunk [\d\w-]+ failed/i,
]

let pendingHardNavigation = false
let recoveryAttempts = 0

export function resetChunkRecoveryState(): void {
  pendingHardNavigation = false
  recoveryAttempts = 0
}

export function chunkRecoveryAttemptCount(): number {
  return recoveryAttempts
}

function isSafeRelativeUrl(value: string): boolean {
  return (
    value.startsWith('/') &&
    !value.startsWith('//') &&
    !value.startsWith('/\\') &&
    !/[\x00-\x1f]/.test(value)
  )
}

function parseRelativeUrl(value: string): { pathname: string; search: string; hash: string } | null {
  try {
    const parsed = new URL(value, 'https://railgrid.invalid')
    return { pathname: parsed.pathname, search: parsed.search, hash: parsed.hash }
  } catch {
    return null
  }
}

function urlPathname(value: string): string {
  return parseRelativeUrl(value)?.pathname ?? ''
}

export function isChunkLoadError(error: unknown): boolean {
  const message = error instanceof Error
    ? error.message
    : (typeof error === 'object' && error !== null && 'message' in error
        ? String((error as { message?: unknown }).message ?? '')
        : String(error ?? ''))
  return CHUNK_LOAD_ERROR_PATTERNS.some(pattern => pattern.test(message))
}

export interface RecoverFromChunkErrorOptions {
  replace?: boolean
  storage?: Pick<Storage, 'getItem' | 'setItem'> | null
  location?: (Pick<Location, 'assign' | 'replace'> & Partial<Pick<Location, 'pathname' | 'search' | 'hash' | 'reload'>>) | null
  now?: () => number
}

export function recoverFromChunkError(
  targetUrl: string,
  options?: RecoverFromChunkErrorOptions,
): boolean {
  if (!targetUrl || !isSafeRelativeUrl(targetUrl)) return false
  if (pendingHardNavigation && !options?.location) return false

  const loc = options?.location !== undefined
    ? options.location
    : (typeof window !== 'undefined' ? window.location : null)
  if (!loc) return false

  const parsedTarget = parseRelativeUrl(targetUrl)
  if (!parsedTarget) return false

  // Assigning/replacing a URL on the current document that includes a #hash is a
  // same-document fragment navigation under the HTML spec, not a reload. Reload
  // directly when targeting the exact same URL with hash, or strip the hash so
  // the browser performs a real document fetch.
  const sameDocumentWithHash =
    parsedTarget.hash !== '' &&
    typeof loc.pathname === 'string' &&
    loc.pathname === parsedTarget.pathname &&
    (loc.search ?? '') === parsedTarget.search

  let performNavigation: (() => void) | null = null
  if (sameDocumentWithHash && (loc.hash ?? '') === parsedTarget.hash && typeof loc.reload === 'function') {
    performNavigation = () => loc.reload!()
  } else {
    const navUrl = sameDocumentWithHash ? (parsedTarget.pathname + parsedTarget.search) : targetUrl
    const nav = options?.replace ? loc.replace : loc.assign
    if (typeof nav === 'function') {
      performNavigation = () => nav.call(loc, navUrl)
    }
  }
  if (!performNavigation) return false

  recoveryAttempts++

  const storage = options?.storage !== undefined
    ? options.storage
    : (typeof sessionStorage !== 'undefined' ? sessionStorage : null)
  const now = options?.now ? options.now() : Date.now()
  const targetPath = parsedTarget.pathname

  try {
    const raw = storage?.getItem(CHUNK_RELOAD_STORAGE_KEY)
    if (raw) {
      const parsed = JSON.parse(raw) as { url?: unknown; at?: unknown }
      if (
        typeof parsed.url === 'string' &&
        typeof parsed.at === 'number' &&
        now - parsed.at >= 0 &&
        now - parsed.at < CHUNK_RELOAD_WINDOW_MS
      ) {
        const sameTarget = parsed.url === targetUrl
          || (targetPath === '/login' && urlPathname(parsed.url) === '/login')
        if (sameTarget) return false
      }
    }
  } catch {
    /* ignore storage / parse errors */
  }

  try {
    storage?.setItem(CHUNK_RELOAD_STORAGE_KEY, JSON.stringify({ url: targetUrl, at: now }))
  } catch {
    /* ignore storage quota / private-mode errors */
  }

  if (!options?.location) {
    pendingHardNavigation = true
  }
  performNavigation()
  return true
}
