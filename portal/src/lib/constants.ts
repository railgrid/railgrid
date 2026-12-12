// The console is served at the root of the hub's own origin (Vite `base` "/",
// read at runtime as import.meta.env.BASE_URL). The sign-in API is on that
// same origin; the other services are kcp's, on the API origin
// (lib/apiOrigin.ts), and authFetch sends a path there.
export const AUTHENTICATION_API = '/services/authentication'
// The API origin's services.
export const TENANCY_API = '/services/tenancy'
export const EXTENSIONS_API = '/services/extensions'
// Platform management: served only to the hub's platform managers.
export const MANAGEMENT_API = '/services/management'

export const API_PATHS = {
  authConfig: `${AUTHENTICATION_API}/config`,
  tokenLogin: `${AUTHENTICATION_API}/token-login`,
  authorize: `${AUTHENTICATION_API}/authorize`,
} as const

export const STORAGE_KEYS = {
  auth: 'railgrid-auth',
} as const
