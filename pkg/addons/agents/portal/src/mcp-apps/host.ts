// The console side of an attended MCP App result view (README, MCP App
// views). The add-on's mcp-app verb hands over an app's HTML only when its
// exact SHA-256 is one the operator reviewed; this side checks the digests
// again over the exact UTF-8 strings it got, constrains the HTML, and frames
// it two levels deep in opaque-origin sandboxes: the hub's proxy document
// (MCP_APP_PROXY_URL), and inside it the app as srcdoc. The bundle itself
// stays trusted code in the console; the app never is.

import { sha256Hex } from '../run-artifacts'

/** The hub serves the proxy document from the console's own path (pkg/virtual-workspaces/portal/mcpapp.go). */
export const MCP_APP_PROXY_URL = '/services/portal/mcp-app-sandbox.html'

export const MCP_APP_MIME_TYPE = 'text/html;profile=mcp-app'
export const MAX_MCP_APP_HTML_BYTES = 1 << 20
export const MAX_MCP_APP_RESULT_BYTES = 64 << 10
export const MAX_MCP_APP_INPUT_BYTES = 16 * 1024
export const MCP_APP_INLINE_MIN_HEIGHT = 96
export const MCP_APP_INLINE_MAX_HEIGHT = 1600

/** The only sandbox either frame gets: scripts, in an opaque origin, and nothing else. */
export const MCP_APP_SANDBOX = 'allow-scripts'

/** A size the app asks for, as a height the inline view takes: clamped, or null for a non-number. */
export function boundedMcpAppInlineHeight(value: unknown): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value)) return null
  return Math.max(MCP_APP_INLINE_MIN_HEIGHT, Math.min(MCP_APP_INLINE_MAX_HEIGHT, Math.ceil(value)))
}

/** Humanize only the backend-pinned connection name, never arbitrary app URI text. */
export function mcpAppConnectionLabel(connection: string): string {
  if (!/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(connection)) return 'Tool connection'
  const acronyms = new Set(['ai', 'api', 'bi', 'mcp', 'sql', 'ui'])
  const words = connection.split('-').filter(Boolean)
  if (!words.length) return 'Tool connection'
  return words.map(word => acronyms.has(word) ? word.toUpperCase() : `${word.charAt(0).toUpperCase()}${word.slice(1)}`).join(' ')
}

/** The app's own policy, ahead of its HTML; the proxy's header policy, which it inherits, binds it too. */
export const MCP_APP_CSP = [
  "default-src 'none'",
  "script-src 'unsafe-inline'",
  "style-src 'unsafe-inline'",
  'img-src data: blob:',
  'font-src data:',
  "connect-src 'none'",
  "media-src 'none'",
  "object-src 'none'",
  "frame-src 'none'",
  "child-src 'none'",
  "worker-src 'none'",
  "manifest-src 'none'",
  "form-action 'none'",
  "base-uri 'none'",
].join('; ')

/** Add a stricter policy ahead of the app's code; policies only combine restrictively. */
export function constrainMcpAppHTML(html: string): string {
  const meta = `<meta http-equiv="Content-Security-Policy" content="${MCP_APP_CSP}">`
  const body = html.replace(/^\s*<!doctype\s+html\s*>/i, '')
  return `<!doctype html>${meta}${body}`
}

const CREDENTIAL_KEY = /authorization|bearer|token|secret|password|credential|api[-_]?key/i
const PROTOTYPE_KEYS = new Set(['__proto__', 'constructor', 'prototype'])

/**
 * Recorded arguments as the app may see them. The add-on filtered them
 * already; this is defense in depth with the same limited key-name filter,
 * which cannot find a secret under another name or inside a value.
 */
export function safeMcpAppToolInput(input: string | undefined): Record<string, unknown> | undefined {
  if (!input || utf8Length(input) > MAX_MCP_APP_INPUT_BYTES) return undefined
  let parsed: unknown
  try { parsed = JSON.parse(input) as unknown } catch { return undefined }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined
  const clean = (value: unknown, depth: number): unknown => {
    if (depth > 12) return undefined
    if (Array.isArray(value)) return value.slice(0, 256).map(item => clean(item, depth + 1)).filter(item => item !== undefined)
    if (value && typeof value === 'object') {
      const result: Record<string, unknown> = {}
      for (const [key, child] of Object.entries(value).slice(0, 256)) {
        if (PROTOTYPE_KEYS.has(key) || CREDENTIAL_KEY.test(key)) continue
        const nested = clean(child, depth + 1)
        if (nested !== undefined) result[key] = nested
      }
      return result
    }
    if (typeof value === 'string') return value.slice(0, 16 * 1024)
    if (typeof value === 'number' || typeof value === 'boolean' || value === null) return value
    return undefined
  }
  return clean(parsed, 0) as Record<string, unknown>
}

export function utf8Length(value: string): number {
  return new TextEncoder().encode(value).byteLength
}

/** sha256 of a string's exact UTF-8 bytes, lower-case hex; null where the browser offers no digest. */
export async function sha256Text(value: string): Promise<string | null> {
  return sha256Hex(new TextEncoder().encode(value))
}

/** A connection name as the add-on's allowlist keys it. */
export function validConnection(value: unknown): value is string {
  return typeof value === 'string' && /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(value)
}

/** A bounded ui:// resource URI with a host. */
export function validResourceURI(value: unknown): value is string {
  if (typeof value !== 'string' || !value || value.length > 2048 || value.trim() !== value || /[\s\0]/.test(value)) return false
  return /^ui:\/\/[^/?#@\s]+(?:\/[^#\s]*)?$/.test(value)
}

export function validDigest(value: unknown): value is string {
  return typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
}
