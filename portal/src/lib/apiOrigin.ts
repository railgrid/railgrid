// The platform has two public addresses, and the console is served from one
// of them:
//
//   - the console origin (window.location.origin): the hub's own host. The
//     console itself, the add-ons' micro-frontends (/addons, /organization-
//     addons), the MCP App sandbox document and the console's configuration
//     (/config.json) are served here, and nothing else.
//   - the API origin: kcp. Every /services path is there, the sign-in
//     (/services/authentication) included, and every Kubernetes-style
//     request: /clusters/<cluster>/…, /services/tenancy, /services/extensions,
//     /services/management, /services/mcp.
//
// The hub tells the console the API origin in /config.json (field apiUrl);
// kcp answers the console's origin with CORS headers. Until the configuration
// has been read, and when it names no API origin (the standalone Vite dev
// server, tests), the API is taken to be on the console's own origin.

let configured = ''

// CONSOLE_PATH_PREFIXES are the paths the hub serves on the console origin;
// a request to one of them never goes to the API origin.
const CONSOLE_PATH_PREFIXES = [
  '/addons',
  '/organization-addons',
  '/mcp-app-sandbox.html',
  '/config.json',
]

function trimOrigin(url: string): string {
  return url.trim().replace(/\/+$/, '')
}

// setApiOrigin records the API origin the hub named. An empty value forgets
// it, so the console's own origin is used again.
export function setApiOrigin(url: string | undefined | null): void {
  if (!url) {
    configured = ''
    return
  }
  try {
    configured = new URL(trimOrigin(url)).origin
  } catch {
    configured = ''
  }
}

// apiOrigin is where the API is: the configured origin, or the console's
// own origin while none is known.
export function apiOrigin(): string {
  if (configured) return configured
  if (typeof window !== 'undefined' && window.location?.origin) return window.location.origin
  return ''
}

// isApiPath says whether a request path belongs on the API origin: anything
// the hub does not serve on the console's own origin.
export function isApiPath(path: string): boolean {
  const pathname = path.split(/[?#]/, 1)[0]
  return !CONSOLE_PATH_PREFIXES.some(prefix => pathname === prefix || pathname.startsWith(prefix + '/'))
}

// apiUrl is path on the API origin, as an absolute URL. An absolute URL is
// returned as it is.
export function apiUrl(path: string): string {
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(path)) return path
  const origin = apiOrigin()
  if (!origin) return path
  return origin + (path.startsWith('/') ? '' : '/') + path
}

// requestUrl is where a hub request path is fetched from: the API origin for
// an API path, the console's own origin for what the hub serves there.
export function requestUrl(path: string): string {
  return isApiPath(path) ? apiUrl(path) : path
}

// apiWebSocketUrl is path on the API origin as a WebSocket address.
export function apiWebSocketUrl(path: string): string {
  const http = new URL(apiUrl(path))
  http.protocol = http.protocol === 'https:' ? 'wss:' : 'ws:'
  return http.toString()
}
