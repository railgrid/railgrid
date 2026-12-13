import { describe, expect, it, vi } from 'vitest'
import { OAUTH_CALLBACK_PATH, OAUTH_RESULT_ID, buildAuthorizeURL, generatePKCE, readMCPOAuthCallback, runMCPOAuthPopup } from './mcpOAuth'

describe('mcpOAuth', () => {
  it('generates URL-safe PKCE S256 pairs and state', async () => {
    const pkce = await generatePKCE()
    expect(pkce.codeVerifier.length).toBeGreaterThanOrEqual(40)
    expect(pkce.codeChallenge.length).toBeGreaterThanOrEqual(40)
    expect(pkce.state.length).toBeGreaterThanOrEqual(24)
    expect(pkce.codeVerifier).not.toMatch(/[+/=]/)
    expect(pkce.codeChallenge).not.toMatch(/[+/=]/)
    expect(pkce.state).not.toMatch(/[+/=]/)
  })

  it('builds an authorization URL with PKCE, scopes, and RFC 8707 resource', () => {
    const url = new URL(buildAuthorizeURL({
      authorizationEndpoint: 'https://auth.example.com/authorize?prompt=consent',
      clientID: 'client-123',
      redirectURI: `https://console.example.com${OAUTH_CALLBACK_PATH}`,
      state: 'state-xyz',
      codeChallenge: 'challenge-abc',
      scopes: ['calendar.readonly', 'profile'],
      resource: 'https://mcp.example.com/mcp',
    }))
    expect(url.searchParams.get('prompt')).toBe('consent')
    expect(url.searchParams.get('response_type')).toBe('code')
    expect(url.searchParams.get('client_id')).toBe('client-123')
    expect(url.searchParams.get('redirect_uri')).toBe(`https://console.example.com${OAUTH_CALLBACK_PATH}`)
    expect(url.searchParams.get('state')).toBe('state-xyz')
    expect(url.searchParams.get('code_challenge')).toBe('challenge-abc')
    expect(url.searchParams.get('code_challenge_method')).toBe('S256')
    expect(url.searchParams.get('scope')).toBe('calendar.readonly profile')
    expect(url.searchParams.get('resource')).toBe('https://mcp.example.com/mcp')
    expect(url.searchParams.has('token_access_type')).toBe(false)
    expect(url.searchParams.has('access_type')).toBe(false)
  })

  it('adds offline-access query parameters for Dropbox and Google without overriding explicit params', () => {
    const dbx = new URL(buildAuthorizeURL({
      authorizationEndpoint: 'https://www.dropbox.com/oauth2/authorize',
      clientID: 'dbx-cid',
      redirectURI: `https://console.example.com${OAUTH_CALLBACK_PATH}`,
      state: 'st-dbx',
      codeChallenge: 'ch-dbx',
    }))
    expect(dbx.searchParams.get('token_access_type')).toBe('offline')

    const dbxExplicit = new URL(buildAuthorizeURL({
      authorizationEndpoint: 'https://dropbox.com/oauth2/authorize?token_access_type=online',
      clientID: 'dbx-cid',
      redirectURI: `https://console.example.com${OAUTH_CALLBACK_PATH}`,
      state: 'st-dbx',
      codeChallenge: 'ch-dbx',
    }))
    expect(dbxExplicit.searchParams.get('token_access_type')).toBe('online')

    const google = new URL(buildAuthorizeURL({
      authorizationEndpoint: 'https://accounts.google.com/o/oauth2/v2/auth',
      clientID: 'g-cid',
      redirectURI: `https://console.example.com${OAUTH_CALLBACK_PATH}`,
      state: 'st-g',
      codeChallenge: 'ch-g',
    }))
    expect(google.searchParams.get('access_type')).toBe('offline')
    expect(google.searchParams.get('prompt')).toBe('consent')

    const googleExplicit = new URL(buildAuthorizeURL({
      authorizationEndpoint: 'https://accounts.google.com/o/oauth2/v2/auth?access_type=online&prompt=select_account',
      clientID: 'g-cid',
      redirectURI: `https://console.example.com${OAUTH_CALLBACK_PATH}`,
      state: 'st-g',
      codeChallenge: 'ch-g',
    }))
    expect(googleExplicit.searchParams.get('access_type')).toBe('online')
    expect(googleExplicit.searchParams.get('prompt')).toBe('select_account')
  })

  it('returns null for cross-origin popup and parses inert JSON callback payload on matching origin', () => {
    const crossOriginPopup = {
      get location() {
        throw new Error('Blocked a frame with origin')
      },
    } as unknown as Window
    expect(readMCPOAuthCallback(crossOriginPopup, 'https://console.example.com')).toBeNull()

    const wrongPathPopup = {
      location: { origin: 'https://console.example.com', pathname: '/other' },
      document: { readyState: 'complete' },
    } as unknown as Window
    expect(readMCPOAuthCallback(wrongPathPopup, 'https://console.example.com')).toBeNull()

    const validPopup = {
      location: { origin: 'https://console.example.com', pathname: OAUTH_CALLBACK_PATH },
      document: {
        readyState: 'complete',
        getElementById: (id: string) => id === OAUTH_RESULT_ID
          ? { textContent: JSON.stringify({ type: OAUTH_RESULT_ID, state: 'st-1', code: 'auth-code' }) }
          : null,
      },
    } as unknown as Window
    expect(readMCPOAuthCallback(validPopup, 'https://console.example.com')).toEqual({
      state: 'st-1',
      code: 'auth-code',
      error: undefined,
    })

    const missingElemPopup = {
      location: { origin: 'https://console.example.com', pathname: OAUTH_CALLBACK_PATH },
      document: {
        readyState: 'complete',
        getElementById: () => null,
      },
    } as unknown as Window
    expect(readMCPOAuthCallback(missingElemPopup, 'https://console.example.com')?.error).toContain('no authorization result')
  })

  it('navigates a pre-opened popup handle without calling window.open again', async () => {
    const fakePopup = {
      closed: false,
      location: { origin: 'https://console.example.com', pathname: OAUTH_CALLBACK_PATH, href: 'about:blank' },
      document: {
        readyState: 'complete',
        getElementById: (id: string) => id === OAUTH_RESULT_ID
          ? { textContent: JSON.stringify({ type: OAUTH_RESULT_ID, state: 'st-pre', code: 'code-pre' }) }
          : null,
      },
      close: vi.fn(),
    } as unknown as Window
    const openSpy = vi.fn()
    const origWindow = globalThis.window
    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      value: {
        location: { origin: 'https://console.example.com' },
        open: openSpy,
        setInterval: globalThis.setInterval.bind(globalThis),
        clearInterval: globalThis.clearInterval.bind(globalThis),
        setTimeout: globalThis.setTimeout.bind(globalThis),
        clearTimeout: globalThis.clearTimeout.bind(globalThis),
      },
    })
    try {
      const out = await runMCPOAuthPopup({
        authorizeURL: 'https://auth.example.com/authorize?state=st-pre',
        state: 'st-pre',
        origin: 'https://console.example.com',
        popup: fakePopup,
      })
      expect(openSpy).not.toHaveBeenCalled()
      expect(fakePopup.location.href).toBe('https://auth.example.com/authorize?state=st-pre')
      expect(out).toEqual({ code: 'code-pre' })
    } finally {
      Object.defineProperty(globalThis, 'window', { configurable: true, value: origWindow })
    }
  })

  it('rejects non-HTTP(S) authorization endpoints and delivers results over BroadcastChannel under COOP', async () => {
    expect(() => buildAuthorizeURL({
      authorizationEndpoint: 'javascript:alert(1)',
      clientID: 'c',
      redirectURI: 'https://console.example.com/addons/ai/oauth-callback',
      state: 'st',
      codeChallenge: 'cc',
    })).toThrow(/HTTP or HTTPS/)

    const listeners: Array<(event: MessageEvent) => void> = []
    class FakeBroadcastChannel {
      name: string
      set onmessage(fn: ((event: MessageEvent) => void) | null) {
        if (fn) listeners.push(fn)
      }
      constructor(name: string) {
        this.name = name
      }
      close = vi.fn()
    }
    const fakePopup = {
      closed: false,
      location: { href: 'about:blank' },
      close: vi.fn(),
    } as unknown as Window
    const origWindow = globalThis.window
    const origBC = (globalThis as { BroadcastChannel?: unknown }).BroadcastChannel
    Object.defineProperty(globalThis, 'BroadcastChannel', { configurable: true, value: FakeBroadcastChannel })
    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      value: {
        location: { origin: 'https://console.example.com' },
        setInterval: globalThis.setInterval.bind(globalThis),
        clearInterval: globalThis.clearInterval.bind(globalThis),
        setTimeout: globalThis.setTimeout.bind(globalThis),
        clearTimeout: globalThis.clearTimeout.bind(globalThis),
      },
    })
    try {
      const ac = new AbortController()
      const promise = runMCPOAuthPopup({
        authorizeURL: 'https://idp.example.com/authorize',
        state: 'st-coop',
        origin: 'https://console.example.com',
        popup: fakePopup,
        signal: ac.signal,
      })
      // Simulate COOP severing popup.closed = true before callback completes.
      ;(fakePopup as unknown as { closed: boolean }).closed = true
      await new Promise(r => setTimeout(r, 20))
      listeners[0]?.({
        data: { type: OAUTH_RESULT_ID, state: 'st-coop', code: 'coop-code' },
      } as MessageEvent)
      await expect(promise).resolves.toEqual({ code: 'coop-code' })
    } finally {
      Object.defineProperty(globalThis, 'window', { configurable: true, value: origWindow })
      Object.defineProperty(globalThis, 'BroadcastChannel', { configurable: true, value: origBC })
    }
  })
})
