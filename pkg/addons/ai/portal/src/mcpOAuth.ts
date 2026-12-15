export const OAUTH_CALLBACK_PATH = '/addons/ai/oauth-callback'
export const OAUTH_RESULT_ID = 'railgrid-ai-oauth'

export interface PKCEPair {
  codeVerifier: string
  codeChallenge: string
  state: string
}

export interface MCPOAuthCallbackResult {
  state: string
  code?: string
  error?: string
}

function toBase64URL(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i])
  }
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
}

function randomURLToken(byteLength: number): string {
  const buf = new Uint8Array(byteLength)
  crypto.getRandomValues(buf)
  return toBase64URL(buf)
}

/** Generate a PKCE S256 verifier/challenge pair and CSRF state token. */
export async function generatePKCE(): Promise<PKCEPair> {
  const codeVerifier = randomURLToken(32)
  const state = randomURLToken(24)
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(codeVerifier))
  const codeChallenge = toBase64URL(new Uint8Array(digest))
  return { codeVerifier, codeChallenge, state }
}

/** Build the OAuth 2.1 authorization URL with PKCE S256 and optional RFC 8707 resource. */
export function buildAuthorizeURL(params: {
  authorizationEndpoint: string
  clientID: string
  redirectURI: string
  state: string
  codeChallenge: string
  scopes?: string[]
  resource?: string
}): string {
  const url = new URL(params.authorizationEndpoint)
  if (url.protocol !== 'https:' && url.protocol !== 'http:') {
    throw new Error('Authorization endpoint must use HTTP or HTTPS.')
  }
  url.searchParams.set('response_type', 'code')
  url.searchParams.set('client_id', params.clientID)
  url.searchParams.set('redirect_uri', params.redirectURI)
  url.searchParams.set('state', params.state)
  url.searchParams.set('code_challenge', params.codeChallenge)
  url.searchParams.set('code_challenge_method', 'S256')
  const scopes = (params.scopes ?? []).map(s => s.trim()).filter(Boolean)
  if (scopes.length) {
    url.searchParams.set('scope', scopes.join(' '))
  }
  if (params.resource?.trim()) {
    url.searchParams.set('resource', params.resource.trim())
  }
  // Dropbox and Google require provider-specific query parameters on the
  // authorization endpoint to issue a refresh_token alongside access_token.
  if (url.protocol === 'https:') {
    const host = url.hostname.toLowerCase()
    if (host === 'www.dropbox.com' || host === 'dropbox.com') {
      if (!url.searchParams.has('token_access_type')) {
        url.searchParams.set('token_access_type', 'offline')
      }
    } else if (host === 'accounts.google.com') {
      if (!url.searchParams.has('access_type')) {
        url.searchParams.set('access_type', 'offline')
      }
      if (!url.searchParams.has('prompt')) {
        url.searchParams.set('prompt', 'consent')
      }
    }
  }
  return url.toString()
}

/**
 * Read the inert JSON callback payload from the same-origin OAuth callback popup,
 * or return null while the popup is still on another origin or loading.
 */
export function readMCPOAuthCallback(
  popup: Window,
  origin: string = window.location.origin,
): MCPOAuthCallbackResult | null {
  let element: Element | null
  try {
    if (popup.location.origin !== origin || popup.location.pathname !== OAUTH_CALLBACK_PATH) return null
    if (popup.document.readyState !== 'complete') return null
    element = popup.document.getElementById(OAUTH_RESULT_ID)
  } catch {
    return null
  }
  if (!element) {
    return { state: '', error: 'The OAuth callback page returned no authorization result.' }
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(element.textContent ?? '')
  } catch {
    return { state: '', error: 'The OAuth callback page returned a malformed result.' }
  }
  const data = (parsed && typeof parsed === 'object' ? parsed : {}) as Record<string, unknown>
  if (data.type !== OAUTH_RESULT_ID) {
    return { state: '', error: 'The OAuth callback page returned an unrecognized result.' }
  }
  const text = (key: string) => (typeof data[key] === 'string' && data[key] ? (data[key] as string) : undefined)
  return {
    state: text('state') ?? '',
    code: text('code'),
    error: text('error'),
  }
}

/** Open a centered popup synchronously inside a user gesture before async work. */
export function openMCPOAuthPopupWindow(initialURL = 'about:blank'): Window | null {
  const width = 620
  const height = 720
  const left = Math.max(0, Math.round((window.screenX || 0) + (window.outerWidth - width) / 2))
  const top = Math.max(0, Math.round((window.screenY || 0) + (window.outerHeight - height) / 2))
  const features = `popup=yes,width=${width},height=${height},left=${left},top=${top}`
  const target = `railgrid-ai-oauth-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
  return window.open(initialURL, target, features)
}

/** Open (or navigate) the authorization popup and wait for the same-origin callback code. */
export function runMCPOAuthPopup(params: {
  authorizeURL: string
  state: string
  origin?: string
  timeoutMs?: number
  popup?: Window | null
  signal?: AbortSignal
}): Promise<{ code: string }> {
  let popup: Window | null
  if (params.popup !== undefined) {
    popup = params.popup
    if (popup && !popup.closed) {
      popup.location.href = params.authorizeURL
    }
  } else {
    popup = openMCPOAuthPopupWindow(params.authorizeURL)
  }
  if (!popup || popup.closed) {
    return Promise.reject(new Error('Your browser blocked the sign-in popup window. Allow popups for this site and try again.'))
  }
  if (params.signal?.aborted) {
    try { popup.close() } catch { /* ignore close errors */ }
    return Promise.reject(new Error('Sign-in was canceled.'))
  }

  const origin = params.origin ?? window.location.origin
  const timeoutMs = params.timeoutMs ?? 5 * 60 * 1000

  return new Promise<{ code: string }>((resolve, reject) => {
    let settled = false
    let pollTimer = 0
    let deadlineTimer = 0
    let channel: BroadcastChannel | null = null

    const cleanup = () => {
      if (pollTimer) window.clearInterval(pollTimer)
      if (deadlineTimer) window.clearTimeout(deadlineTimer)
      try { channel?.close() } catch { /* ignore */ }
      if (params.signal) params.signal.removeEventListener('abort', onAbort)
    }

    const finish = (fn: () => void) => {
      if (settled) return
      settled = true
      cleanup()
      try { popup?.close() } catch { /* ignore */ }
      fn()
    }

    const handleResult = (res: MCPOAuthCallbackResult, allowForeignStateIgnore: boolean) => {
      if (allowForeignStateIgnore && res.state && res.state !== params.state) return
      if (res.error) {
        finish(() => reject(new Error(res.error)))
        return
      }
      if (!res.state || res.state !== params.state) {
        finish(() => reject(new Error('OAuth state mismatch; please try signing in again.')))
        return
      }
      if (!res.code) {
        finish(() => reject(new Error('OAuth provider did not return an authorization code.')))
        return
      }
      const code = res.code
      finish(() => resolve({ code }))
    }

    const onAbort = () => finish(() => reject(new Error('Sign-in was canceled.')))
    if (params.signal) {
      params.signal.addEventListener('abort', onAbort, { once: true })
    }

    if (typeof BroadcastChannel === 'function') {
      try {
        channel = new BroadcastChannel(OAUTH_RESULT_ID)
        channel.onmessage = (event: MessageEvent) => {
          const raw = event?.data
          if (!raw || typeof raw !== 'object') return
          const record = raw as Record<string, unknown>
          if (record.type !== OAUTH_RESULT_ID) return
          const text = (k: string) => (typeof record[k] === 'string' && record[k] ? (record[k] as string) : undefined)
          handleResult({ state: text('state') ?? '', code: text('code'), error: text('error') }, true)
        }
      } catch {
        channel = null
      }
    }

    deadlineTimer = window.setTimeout(() => {
      finish(() => reject(new Error('Sign-in timed out before completing authorization.')))
    }, timeoutMs)

    pollTimer = window.setInterval(() => {
      if (popup.closed) {
        // When BroadcastChannel is unavailable, closed means user canceled.
        // Under COOP: same-origin, popup.closed flips true before callback
        // delivery, so wait for BroadcastChannel or timeout instead.
        if (!channel) {
          finish(() => reject(new Error('Sign-in was canceled before authorization completed.')))
        }
        return
      }
      const res = readMCPOAuthCallback(popup, origin)
      if (!res) return
      handleResult(res, false)
    }, 250)
  })
}
