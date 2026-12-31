import { API_PATHS } from '@/lib/constants'
import { apiUrl } from '@/lib/apiOrigin'

export interface OIDCRedirectOptions {
  force?: boolean
  loginHint?: string
}

/**
 * Generates PKCE state and redirects the browser to the hub's OIDC authorize
 * endpoint, optionally forcing an account switch and passing login_hint.
 */
export function startOIDCRedirect(options: OIDCRedirectOptions = {}): void {
  const array = new Uint8Array(32)
  crypto.getRandomValues(array)
  const codeVerifier = btoa(String.fromCharCode(...array))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')

  const sessionId = crypto.randomUUID()

  sessionStorage.setItem('oidc_verifier', codeVerifier)
  sessionStorage.setItem('oidc_session', sessionId)

  const callbackUrl = `${window.location.origin}${import.meta.env.BASE_URL}auth/callback`
  const params = new URLSearchParams({
    redirect_uri: callbackUrl,
    s: sessionId,
    v: codeVerifier,
  })
  if (options.force) params.set('force', '1')
  const hint = options.loginHint?.trim()
  if (hint) params.set('login_hint', hint)

  // The sign-in is kcp's address; it comes back to this origin's callback.
  window.location.href = `${apiUrl(API_PATHS.authorize)}?${params.toString()}`
}
