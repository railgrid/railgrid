// Single source of truth for "the session is dead — bounce to /login".
//
// Before this module the detection was scattered: every REST `fetch` in
// the stores re-implemented its own `if (!res.ok)` check and silently
// swallowed an expired token (the user kept seeing errors instead of being
// sent to login). Now every path funnels through here:
//   - REST callers use authFetch(), which injects the bearer and fires
//     notifySessionExpired() on a 401.
//   - The auth store calls notifySessionExpired() directly.
//
// The redirect itself lives in the shell (App.vue), reached via a window
// event. We deliberately do NOT import `@/router` or any Pinia store
// here: depending only on `@/auth/token` (pure functions) and the DOM keeps
// this leaf-level and cycle-free.
import { loadAuth, isExpired, refreshToken, authSessionRevision, assertAuthSession } from '@/auth/token'
import { requestUrl } from '@/lib/apiOrigin'

// Window event the shell listens for to drop a dead session and redirect
// to /login (see portal/src/App.vue).
export const SESSION_EXPIRED_EVENT = 'railgrid-session-expired'

// One page load can fan out a dozen authenticated requests (org list + N
// workspace reads). When the token dies they all
// come back 401 at once; without this latch each one would fire the event
// and race a separate logout()+router.replace(). Latch until the next
// successful login re-arms it via resetSessionExpired().
let notified = false

// notifySessionExpired signals the shell that the persisted session can
// no longer authenticate the user, exactly once per dead session.
export function notifySessionExpired(): void {
  if (notified) return
  notified = true
  window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT))
}

// resetSessionExpired re-arms the latch. Call it on a successful login so
// a later expiry triggers the redirect again.
export function resetSessionExpired(): void {
  notified = false
}

// getBearerToken returns a usable bearer, refreshing an expired one
// in-place. Returns null when there is no session, or when an expired
// token is permanently rejected — in the latter case it also fires
// notifySessionExpired(), so callers don't have to detect dead sessions
// themselves. Transient refresh failures (TokenRefreshTransientError) and
// session-change aborts propagate without firing notifySessionExpired() so
// the stored session stays intact for retry. This is the store-free core;
// useAuthStore.getValidToken() wraps it to also sync the reactive token ref.
export async function getBearerToken(): Promise<string | null> {
  const revision = authSessionRevision()
  const stored = loadAuth()
  if (!stored) return null
  if (!isExpired(stored)) return stored.idToken

  const refreshed = await refreshToken(stored)
  assertAuthSession(revision)
  if (refreshed) return refreshed.idToken

  // Expired and unrefreshable: the session is dead.
  notifySessionExpired()
  return null
}

// authFetch is the single entrypoint for authenticated REST calls to the
// platform. path is a hub path (/clusters/…, /services/tenancy/…): an API
// path is fetched from the API origin (lib/apiOrigin.ts), what the hub serves
// itself (the sign-in API, MCP) from the console's own; an absolute URL is
// fetched as given. It injects a
// refreshed bearer and centrally detects a dead session: a 401
// means the token was rejected, so it fires notifySessionExpired() before
// returning the response. Callers keep their own `if (!res.ok)` handling
// for endpoint-specific errors.
//
// 403 and 404 are intentionally NOT treated as session failures here:
// for an authenticated user they're legitimate authorization / not-found
// answers, and logging the user out on them would be wrong.
export async function authFetch(
  path: string,
  opts: RequestInit = {},
): Promise<Response> {
  const { headers, ...init } = opts
  const revision = authSessionRevision()
  const token = await getBearerToken()
  assertAuthSession(revision)

  // Build via the Headers API so every HeadersInit shape a caller might
  // pass (plain object, [name,value][], or a Headers instance) is merged
  // correctly — a plain spread/cast would silently drop the latter two.
  // Authorization is set last so it always wins.
  const merged = new Headers(headers)
  if (token) merged.set('Authorization', `Bearer ${token}`)

  const res = await fetch(requestUrl(path), {
    ...init,
    headers: merged,
  })

  assertAuthSession(revision)
  if (res.status === 401) notifySessionExpired()
  return res
}
