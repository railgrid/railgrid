import { describe, expect, it } from 'vitest'
import { readOAuthResult } from './oauthPopup'

const ORIGIN = 'https://console.example'
const CALLBACK = '/services/portal/addons/code/oauth-callback'

function popup(options: { origin?: string; pathname?: string; readyState?: string; json?: string | null; throws?: boolean }): Window {
  const location = {
    get origin() {
      if (options.throws) throw new DOMException('cross-origin', 'SecurityError')
      return options.origin ?? ORIGIN
    },
    pathname: options.pathname ?? CALLBACK,
  }
  const document = {
    readyState: options.readyState ?? 'complete',
    getElementById: (id: string) => (id === 'railgrid-github-oauth' && options.json !== null ? { textContent: options.json ?? '' } : null),
  }
  return { location, document } as unknown as Window
}

describe('readOAuthResult', () => {
  it('reads the result once the popup is back on the console', () => {
    const json = JSON.stringify({ type: 'railgrid-github-oauth', state: 's1', token: 'gho_x', refreshToken: 'ghr_x', expiry: '2026-12-05T06:00:00Z', login: 'octo', scopes: 'repo' })
    expect(readOAuthResult(popup({ json }), ORIGIN)).toEqual({
      state: 's1', token: 'gho_x', refreshToken: 'ghr_x', expiry: '2026-12-05T06:00:00Z', login: 'octo', scopes: 'repo', error: undefined,
    })
  })

  it('waits while the popup is on GitHub or still loading', () => {
    expect(readOAuthResult(popup({ throws: true }), ORIGIN)).toBeNull()
    expect(readOAuthResult(popup({ origin: 'https://github.com' }), ORIGIN)).toBeNull()
    expect(readOAuthResult(popup({ pathname: '/services/portal/addons/code/oauth-start' }), ORIGIN)).toBeNull()
    expect(readOAuthResult(popup({ readyState: 'loading' }), ORIGIN)).toBeNull()
  })

  it('reports a callback page that holds no usable result', () => {
    expect(readOAuthResult(popup({ json: null }), ORIGIN)?.error).toMatch(/no result/)
    expect(readOAuthResult(popup({ json: '{' }), ORIGIN)?.error).toMatch(/malformed/)
    expect(readOAuthResult(popup({ json: JSON.stringify({ type: 'other', token: 'x' }) }), ORIGIN)?.error).toMatch(/malformed/)
  })

  it('passes GitHub\'s refusal on', () => {
    const json = JSON.stringify({ type: 'railgrid-github-oauth', state: 's1', error: 'access_denied: no' })
    expect(readOAuthResult(popup({ json }), ORIGIN)).toMatchObject({ state: 's1', error: 'access_denied: no' })
  })
})
