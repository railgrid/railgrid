import { uniqueName } from './reasoning'
import type { ToolConnection, ToolConnectionAuthMode, ToolConnectionHeader, ToolConnectionType } from './types'

export interface HeaderDraft {
  id: number
  name: string
  value: string
  secret: boolean
  existingSecretKey?: string
}

const HEADER_NAME_RE = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/

const FORBIDDEN_HEADER_NAMES = new Set([
  'host',
  'content-length',
  'transfer-encoding',
  'connection',
  'keep-alive',
  'proxy-authenticate',
  'proxy-authorization',
  'proxy-connection',
  'te',
  'trailer',
  'upgrade',
  'cookie',
  'accept-encoding',
])

const MCP_MANAGED_HEADERS = new Set([
  'mcp-session-id',
  'mcp-protocol-version',
])

export interface HeaderValidationContext {
  type?: ToolConnectionType
  authMode?: ToolConnectionAuthMode
}

export function isForbiddenHeaderName(name: string, ctx?: HeaderValidationContext): boolean {
  const lower = name.trim().toLowerCase()
  if (FORBIDDEN_HEADER_NAMES.has(lower)) return true
  if (lower === 'authorization' && (ctx?.authMode === 'bearer' || ctx?.authMode === 'oauth')) return true
  if ((ctx?.type === 'mcp' || ctx?.type === 'github') && MCP_MANAGED_HEADERS.has(lower)) return true
  return false
}

export function sanitizeHeaderSecretKey(name: string): string {
  const slug = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^-+|-+$/g, '')
  const base = slug ? `header-${slug}` : 'header-value'
  return base.slice(0, 240)
}

export function parseScopesInput(raw: string): string[] {
  return raw
    .split(/[\s,]+/)
    .map(s => s.trim())
    .filter(Boolean)
}

export function toHeaderDrafts(headers: ToolConnectionHeader[] | undefined, nextId: () => number): HeaderDraft[] {
  return (headers ?? []).map(h => ({
    id: nextId(),
    name: h.name,
    value: h.secretKey ? '' : (h.value ?? ''),
    secret: Boolean(h.secretKey),
    existingSecretKey: h.secretKey,
  }))
}

export function buildHeadersPayload(drafts: HeaderDraft[], ctx?: HeaderValidationContext): {
  headers: ToolConnectionHeader[]
  secretData: Record<string, string>
  error?: string
} {
  const headers: ToolConnectionHeader[] = []
  const secretData: Record<string, string> = {}
  const seenNames = new Set<string>()
  const usedKeys = new Set<string>()

  for (const row of drafts) {
    const name = row.name.trim()
    const value = row.value.trim()
    if (!name && !value) continue
    if (!name) {
      return { headers: [], secretData: {}, error: 'Every custom header row needs a header name.' }
    }
    if (!HEADER_NAME_RE.test(name)) {
      return { headers: [], secretData: {}, error: `Header name “${name}” contains invalid characters.` }
    }
    if (isForbiddenHeaderName(name, ctx)) {
      return { headers: [], secretData: {}, error: `Header “${name}” is managed by the transport and cannot be set as a custom header.` }
    }
    const lower = name.toLowerCase()
    if (seenNames.has(lower)) {
      return { headers: [], secretData: {}, error: `Custom header “${name}” is listed more than once.` }
    }
    seenNames.add(lower)

    if (row.secret) {
      if (!value && !row.existingSecretKey) {
        return { headers: [], secretData: {}, error: `Enter a value for secret header “${name}”.` }
      }
      let secretKey = row.existingSecretKey || sanitizeHeaderSecretKey(name)
      if (usedKeys.has(secretKey)) {
        let suffix = 2
        while (usedKeys.has(`${secretKey}-${suffix}`)) suffix++
        secretKey = `${secretKey}-${suffix}`
      }
      usedKeys.add(secretKey)
      headers.push({ name, secretKey })
      if (value) secretData[secretKey] = value
    } else {
      if (!value) {
        return { headers: [], secretData: {}, error: `Enter a value for header “${name}”.` }
      }
      headers.push({ name, value })
    }
  }

  return { headers, secretData }
}

const KNOWN_TOOL_LABELS: Record<string, string> = {
  linear: 'Linear',
  notion: 'Notion',
  figma: 'Figma',
  github: 'GitHub',
  gitlab: 'GitLab',
  slack: 'Slack',
  asana: 'Asana',
  jira: 'Jira',
  atlassian: 'Atlassian',
  google: 'Google',
  gcal: 'Google Calendar',
}

/** Derive a friendly product/service name from a tool URL (e.g. mcp.linear.app -> Linear). */
export function deriveToolLabel(url: string, fallback = 'Tool'): string {
  const trimmed = url.trim()
  if (!trimmed) return fallback
  try {
    const parsed = new URL(trimmed)
    let host = parsed.hostname.toLowerCase()
    for (const prefix of ['www.', 'mcp.', 'api.', 'app.']) {
      if (host.startsWith(prefix)) host = host.slice(prefix.length)
    }
    const base = host.split('.')[0]
    if (!base) return fallback
    if (KNOWN_TOOL_LABELS[base]) return KNOWN_TOOL_LABELS[base]
    return base.charAt(0).toUpperCase() + base.slice(1)
  } catch {
    return fallback
  }
}

/** Derive a valid unique DNS-1123 ToolConnection resource name. */
export function deriveConnectionSlug(opts: {
  customName?: string
  displayName?: string
  url?: string
  type: ToolConnectionType
  existingNames?: Iterable<string>
}): string {
  const custom = (opts.customName ?? '').trim().toLowerCase()
  if (custom) return custom

  const toSlug = (raw: string) =>
    raw
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 48)
      .replace(/-+$/g, '')

  let base = toSlug(opts.displayName ?? '')
  if (!base && opts.url?.trim()) {
    try {
      let host = new URL(opts.url.trim()).hostname.toLowerCase()
      for (const prefix of ['www.', 'mcp.', 'api.']) {
        if (host.startsWith(prefix)) host = host.slice(prefix.length)
      }
      const part = toSlug(host.split('.')[0] ?? '')
      if (part) base = opts.type === 'mcp' && !part.endsWith('-mcp') ? `${part}-mcp` : part
    } catch {
      // fall back to type below
    }
  }
  if (!base) base = opts.type === 'mcp' ? 'mcp-server' : opts.type
  return uniqueName(base, opts.existingNames ?? [])
}

export function credentialSummary(c: ToolConnection): string {
  if (c.auth?.mode === 'oauth') {
    const scope = c.auth.oauth?.scope === 'workspace' ? 'workspace' : 'per user'
    if (c.auth.oauth?.scope === 'user' && c.authorizedUsers) {
      return `OAuth (${scope}, ${c.authorizedUsers})`
    }
    return `OAuth (${scope})`
  }
  if (c.auth?.mode === 'bearer') return 'Bearer token'
  if (c.headers?.length) return `${c.headers.length} header${c.headers.length === 1 ? '' : 's'}`
  return 'None'
}
