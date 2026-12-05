// Reading the GitHub sign-in's result out of its popup.
//
// The popup ends on the add-on's oauth-callback, which the console serves on
// its own origin. That page runs no script: it holds the result as inert JSON
// in one element. The page that opened the popup reads it from there, which
// only a page of the same origin can, so nothing is posted between windows.

import { OAUTH_CALLBACK_PATH, OAUTH_RESULT_ID } from './api'

export interface OAuthResult {
  state: string
  token?: string
  // Set for an expiring token, which the add-on renews with them.
  refreshToken?: string
  expiry?: string
  login?: string
  scopes?: string
  error?: string
}

// readOAuthResult is the popup's result once it is on the callback, or null
// while it is anywhere else (GitHub, which this page may not read) or still
// loading.
export function readOAuthResult(popup: Window, origin: string = window.location.origin): OAuthResult | null {
  let element: Element | null
  try {
    if (popup.location.origin !== origin || popup.location.pathname !== OAUTH_CALLBACK_PATH) return null
    if (popup.document.readyState !== 'complete') return null
    element = popup.document.getElementById(OAUTH_RESULT_ID)
  } catch {
    // Another origin: GitHub's pages, before the redirect back.
    return null
  }
  if (!element) return { state: '', error: 'the GitHub sign-in answered no result' }
  let parsed: unknown
  try {
    parsed = JSON.parse(element.textContent ?? '')
  } catch {
    return { state: '', error: 'the GitHub sign-in answered a malformed result' }
  }
  const data = (parsed && typeof parsed === 'object' ? parsed : {}) as Record<string, unknown>
  const text = (key: string) => (typeof data[key] === 'string' ? (data[key] as string) : undefined)
  if (data.type !== OAUTH_RESULT_ID) return { state: '', error: 'the GitHub sign-in answered a malformed result' }
  return {
    state: text('state') ?? '',
    token: text('token'),
    refreshToken: text('refreshToken'),
    expiry: text('expiry'),
    login: text('login'),
    scopes: text('scopes'),
    error: text('error'),
  }
}
