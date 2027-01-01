// The console is served at the root of the hub's own origin (Vite `base` "/",
// read at runtime as import.meta.env.BASE_URL). Every service, the sign-in
// included, is kcp's, on the API origin (lib/apiOrigin.ts): authFetch and
// apiUrl send a path there.
export const AUTHENTICATION_API = '/services/authentication'
// The API origin's services.
export const TENANCY_API = '/services/tenancy'
export const EXTENSIONS_API = '/services/extensions'
// Platform management: served only to the hub's platform managers.
export const MANAGEMENT_API = '/services/management'
// Product telemetry relay (anonymous /public and authenticated /events).
export const TELEMETRY_API = '/services/telemetry'

export const API_PATHS = {
  authConfig: `${AUTHENTICATION_API}/config`,
  tokenLogin: `${AUTHENTICATION_API}/token-login`,
  authorize: `${AUTHENTICATION_API}/oidc/authorize`,
  oidcRefresh: `${AUTHENTICATION_API}/oidc/refresh`,
  inviteLookup: `${AUTHENTICATION_API}/invites/lookup`,
  telemetryEvents: `${TELEMETRY_API}/events`,
  telemetryPublic: `${TELEMETRY_API}/public`,
} as const

export const STORAGE_KEYS = {
  auth: 'railgrid-auth',
} as const
