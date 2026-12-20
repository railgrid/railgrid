import { AddonFetchDeniedError, type AddonFetch } from './addonFetch'

export const SHARE_TOKEN_HEADER = 'X-Railgrid-Share-Token'

export interface PublicAddonFetchOptions {
  addon: string
  token: string
  origin?: string
  ended?: AbortSignal
  fetchImpl?: typeof fetch
}

/**
 * Restricted fetch wrapper handed to a core add-on mounted on a chromeless
 * public share route (/s/<addon>/<token>). Only permits GET/HEAD requests to
 * /addons/<addon>/* on the console's own origin, strips any Authorization or
 * Cookie header, omits credentials, and attaches X-Railgrid-Share-Token.
 */
export function createPublicAddonFetch(opts: PublicAddonFetchOptions): AddonFetch {
  const consoleOrigin = opts.origin ?? (typeof window !== 'undefined' ? window.location.origin : '')
  const baseOrigin = consoleOrigin || 'http://localhost'
  const allowedPrefix = `/addons/${encodeURIComponent(opts.addon)}/`
  const doFetch = opts.fetchImpl ?? fetch

  return async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    if (!opts.addon || !opts.token) {
      throw new AddonFetchDeniedError(opts.addon || '', 'Public share context is missing addon or token')
    }
    if (opts.ended?.aborted) {
      throw new DOMException('Public share context ended', 'AbortError')
    }
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    if (method !== 'GET' && method !== 'HEAD') {
      throw new AddonFetchDeniedError(opts.addon, `${method} requests are not allowed in public share mode`)
    }
    const rawUrl = typeof input === 'string'
      ? input
      : input instanceof URL
        ? input.href
        : input.url
    if (/%2e|%2f|%5c/i.test(rawUrl)) {
      throw new AddonFetchDeniedError(opts.addon, rawUrl)
    }
    let resolved: URL
    try {
      resolved = new URL(rawUrl, baseOrigin)
    } catch {
      throw new AddonFetchDeniedError(opts.addon, rawUrl)
    }
    if (resolved.origin !== baseOrigin) {
      throw new AddonFetchDeniedError(opts.addon, resolved.href)
    }
    if (/%2e|%2f|%5c/i.test(resolved.pathname) || !resolved.pathname.startsWith(allowedPrefix) || resolved.pathname === allowedPrefix) {
      throw new AddonFetchDeniedError(opts.addon, resolved.pathname)
    }
    const headers = new Headers(input instanceof Request ? input.headers : undefined)
    if (init?.headers) {
      new Headers(init.headers).forEach((value, key) => headers.set(key, value))
    }
    headers.delete('Authorization')
    headers.delete('Cookie')
    headers.set(SHARE_TOKEN_HEADER, opts.token)

    let signal = init?.signal ?? (input instanceof Request ? input.signal : undefined)
    if (opts.ended && signal) {
      signal = typeof AbortSignal.any === 'function' ? AbortSignal.any([opts.ended, signal]) : opts.ended
    } else if (opts.ended) {
      signal = opts.ended
    }

    return doFetch(resolved.href, {
      ...init,
      method,
      headers,
      credentials: 'omit',
      signal,
    })
  }
}
