// Everything the hub serves is mounted on the page's own origin under
// /services/<name>. The portal itself is /services/portal/ (Vite `base`,
// read at runtime as import.meta.env.BASE_URL).
export const AUTHENTICATION_API = '/services/authentication'
export const TENANCY_API = '/services/tenancy'
export const EXTENSIONS_API = '/services/extensions'

export const API_PATHS = {
  authConfig: `${AUTHENTICATION_API}/config`,
  tokenLogin: `${AUTHENTICATION_API}/token-login`,
  authorize: `${AUTHENTICATION_API}/authorize`,
} as const

export const STORAGE_KEYS = {
  auth: 'railgrid-auth',
} as const
