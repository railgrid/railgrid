// The attended mcp-app verb, as the console calls it: one bounded POST, its
// answer checked field by field, and every digest computed again over the
// exact UTF-8 strings received before anything is shown or handed to an
// app. A view whose bytes do not hash to what the add-on says, or whose
// identity is not what the transcript recorded, is not displayed.

import {
  MAX_MCP_APP_HTML_BYTES, MAX_MCP_APP_INPUT_BYTES, MAX_MCP_APP_RESULT_BYTES, MCP_APP_MIME_TYPE,
  sha256Text, utf8Length, validConnection, validDigest, validResourceURI,
} from './host'
import type { ToolApp } from '../types'

// Go's encoder writes <, > and & (and control characters) as six-byte
// escapes; the envelope is small.
export const MAX_MCP_APP_RESPONSE_BYTES = 6 * (MAX_MCP_APP_HTML_BYTES + MAX_MCP_APP_RESULT_BYTES + MAX_MCP_APP_INPUT_BYTES) + 64 * 1024
export const MCP_APP_VIEW_TIMEOUT_MS = 30_000

/** What the verb is asked for: one tool item of a session. */
export interface McpAppViewRequest {
  sessionID: string
  itemID: string
  seq: number
}

/** A view whose every byte was checked: safe to hand to the sandboxed app. */
export interface VerifiedMcpAppView {
  connection: string
  resourceUri: string
  html: string
  sha256: string
  result: string
  input?: string
}

/** A refusal, with the add-on's reason (AppNotReviewed, AppDigestNotApproved, ...) or the console's own. */
export class McpAppViewError extends Error {
  readonly status: number
  readonly reason: string
  constructor(status: number, reason: string, message: string) {
    super(message)
    this.name = 'McpAppViewError'
    this.status = status
    this.reason = reason
  }
}

function record(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : null
}

function checkDeclaredLength(response: Response, limit: number): void {
  const declared = Number(response.headers.get('content-length'))
  if (Number.isFinite(declared) && declared > limit) throw new McpAppViewError(502, 'Oversized', 'The add-on returned an oversized response.')
}

/** The body as text, refused past limit bytes whatever the headers say. */
export async function readBoundedText(response: Response, limit: number, signal?: AbortSignal): Promise<string> {
  checkDeclaredLength(response, limit)
  const reader = response.body?.getReader()
  if (!reader) return ''
  const decoder = new TextDecoder()
  let text = ''
  let size = 0
  try {
    for (;;) {
      if (signal?.aborted) throw new DOMException('The view request was aborted.', 'AbortError')
      const { done, value } = await reader.read()
      if (done) break
      size += value.byteLength
      if (size > limit) throw new McpAppViewError(502, 'Oversized', 'The add-on returned an oversized response.')
      text += decoder.decode(value, { stream: true })
    }
    return text + decoder.decode()
  } finally {
    try { void reader.cancel().catch(() => undefined) } catch { /* already closed */ }
  }
}

/**
 * Checks an answer of the verb against the tool item it was asked about:
 * the connection and resource the transcript recorded, the result digest the
 * receipt kept, and every digest over the exact strings. Null when anything
 * does not hold; nothing of it may be shown then.
 */
export async function verifyMcpAppView(raw: unknown, expected: ToolApp): Promise<VerifiedMcpAppView | null> {
  const body = record(raw)
  if (!body) return null
  const { connection, resourceUri, mimeType, html, sha256, result, resultDigest, input, inputDigest } = body
  if (!validConnection(connection) || connection !== expected.connection) return null
  if (!validResourceURI(resourceUri) || resourceUri !== expected.resourceUri) return null
  if (mimeType !== MCP_APP_MIME_TYPE) return null
  if (typeof html !== 'string' || !html || utf8Length(html) > MAX_MCP_APP_HTML_BYTES || !validDigest(sha256)) return null
  if (typeof result !== 'string' || utf8Length(result) > MAX_MCP_APP_RESULT_BYTES || !validDigest(resultDigest)) return null
  // The receipt the transcript holds names the result; the add-on cannot
  // swap it for another one that merely hashes to what it says.
  if (resultDigest !== expected.resultSha256) return null
  if (input !== undefined && (typeof input !== 'string' || utf8Length(input) > MAX_MCP_APP_INPUT_BYTES || !validDigest(inputDigest))) return null
  if (input === undefined && inputDigest !== undefined) return null
  const [htmlSum, resultSum, inputSum] = await Promise.all([
    sha256Text(html), sha256Text(result), typeof input === 'string' ? sha256Text(input) : Promise.resolve(undefined),
  ])
  if (!htmlSum || htmlSum !== sha256 || resultSum !== resultDigest) return null
  if (typeof input === 'string' && inputSum !== inputDigest) return null
  return { connection, resourceUri, html, sha256, result, ...(typeof input === 'string' ? { input } : {}) }
}

/** Asks the mcp-app verb for one tool item's view and verifies it (verifyMcpAppView). */
export async function fetchMcpAppView(
  fetcher: (path: string, init?: RequestInit) => Promise<Response>,
  path: string,
  request: McpAppViewRequest,
  expected: ToolApp,
  signal?: AbortSignal,
  timeoutMs = MCP_APP_VIEW_TIMEOUT_MS,
): Promise<VerifiedMcpAppView> {
  const controller = new AbortController()
  const abort = () => controller.abort()
  if (signal?.aborted) abort()
  else signal?.addEventListener('abort', abort, { once: true })
  const timeout = setTimeout(abort, timeoutMs)
  try {
    const response = await fetcher(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ sessionID: request.sessionID, itemID: request.itemID, seq: request.seq }),
      signal: controller.signal,
    })
    const text = await readBoundedText(response, MAX_MCP_APP_RESPONSE_BYTES, controller.signal)
    let parsed: unknown
    try { parsed = text ? JSON.parse(text) as unknown : null } catch { parsed = null }
    if (!response.ok) {
      const status = record(parsed)
      const reason = typeof status?.reason === 'string' ? status.reason : ''
      const message = typeof status?.message === 'string' && status.message ? status.message : `HTTP ${response.status}`
      throw new McpAppViewError(response.status, reason, message)
    }
    const view = await verifyMcpAppView(parsed, expected)
    if (!view) throw new McpAppViewError(502, 'IntegrityMismatch', 'The app view did not match its receipt; it is not shown.')
    return view
  } catch (error) {
    if (controller.signal.aborted && !(error instanceof McpAppViewError)) {
      if (signal?.aborted) throw new DOMException('The view request was aborted.', 'AbortError')
      throw new McpAppViewError(504, 'Timeout', 'The app view did not answer in time.')
    }
    throw error
  } finally {
    clearTimeout(timeout)
    signal?.removeEventListener('abort', abort)
  }
}
