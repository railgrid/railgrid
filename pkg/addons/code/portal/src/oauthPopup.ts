// Reading what GitHub sent back out of a popup: the sign-in's result here, a
// created App's in githubApp.ts.
//
// The popup ends on a page of the add-on's, such as oauth-callback, which the console serves on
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

// PopupResult is what a page of the add-on's holds for the page that opened
// it; error is set when it holds nothing usable.
export interface PopupResult {
  data: Record<string, unknown>
  text: (key: string) => string | undefined
  error?: string
}

// readPopupResult is the result in the popup once it is on the console's page
// at path, or null while it is anywhere else (GitHub, which this page may not
// read) or still loading. id names both the element and the result's type.
export function readPopupResult(popup: Window, path: string, id: string, origin: string = window.location.origin): PopupResult | null {
  const failed = (error: string): PopupResult => ({ data: {}, text: () => undefined, error })
  let element: Element | null
  try {
    if (popup.location.origin !== origin || popup.location.pathname !== path) return null
    if (popup.document.readyState !== 'complete') return null
    element = popup.document.getElementById(id)
  } catch {
    // Another origin: GitHub's pages, before the redirect back.
    return null
  }
  if (!element) return failed('GitHub’s answer could not be read: no result')
  let parsed: unknown
  try {
    parsed = JSON.parse(element.textContent ?? '')
  } catch {
    return failed('GitHub’s answer could not be read: malformed result')
  }
  const data = (parsed && typeof parsed === 'object' ? parsed : {}) as Record<string, unknown>
  if (data.type !== id) return failed('GitHub’s answer could not be read: malformed result')
  return { data, text: key => (typeof data[key] === 'string' ? (data[key] as string) : undefined) }
}

// readOAuthResult is the sign-in's result once the popup is on the callback,
// or null before.
export function readOAuthResult(popup: Window, origin?: string): OAuthResult | null {
  const read = readPopupResult(popup, OAUTH_CALLBACK_PATH, OAUTH_RESULT_ID, origin)
  if (!read) return null
  if (read.error) return { state: '', error: read.error }
  const { text } = read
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
