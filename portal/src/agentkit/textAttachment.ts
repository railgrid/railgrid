// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
// Pure text-attachment helpers shared by AIAttachmentReceipts and AITextAttachmentReader.
import type { AgentKitAttachmentReceipt } from './composer'
import { assistantAttachmentContentTypeKind, assistantAttachmentSizeLabel } from './composerAttachments'

export const MAX_TEXT_ATTACHMENT_HOVER_BYTES = 8 << 10
export const MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES = 256 << 10
export const MAX_TEXT_ATTACHMENT_READER_BYTES = 1 << 20
export const MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES = 500

const PROSE_TEXT_EXTENSIONS = new Set(['.txt', '.md', '.markdown', '.mdown', '.mkd', '.mkdn', '.rst', '.adoc', '.org'])
const PROSE_TEXT_CONTENT_TYPES = new Set(['text/plain', 'text/markdown', 'text/x-markdown'])
const MARKDOWN_EXTENSIONS = new Set(['.md', '.markdown', '.mdown', '.mkd', '.mkdn'])
const MARKDOWN_CONTENT_TYPES = new Set(['text/markdown', 'text/x-markdown'])

export function isPastedTextAttachment(
  receipt: Pick<AgentKitAttachmentReceipt, 'filename' | 'contentType'>,
): boolean {
  return receipt.filename.trim().toLowerCase() === 'pasted-text.txt'
    && assistantAttachmentContentTypeKind(receipt.contentType) === 'text'
}

export function attachmentDisplayLabel(
  receipt: Pick<AgentKitAttachmentReceipt, 'filename' | 'contentType'>,
): string {
  return isPastedTextAttachment(receipt) ? 'Pasted text' : receipt.filename
}

function normalizeMimeType(contentType?: string): string {
  return (contentType ?? '').split(';')[0].trim().toLowerCase()
}

function fileBasename(filename: string): string {
  const trimmed = filename.trim().toLowerCase()
  const slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'))
  return slash >= 0 ? trimmed.slice(slash + 1) : trimmed
}

export function isMarkdownTextAttachment(filename: string, contentType?: string): boolean {
  const cleanName = fileBasename(filename)
  const dot = cleanName.lastIndexOf('.')
  if (dot >= 0 && dot < cleanName.length - 1) {
    return MARKDOWN_EXTENSIONS.has(cleanName.slice(dot))
  }
  return MARKDOWN_CONTENT_TYPES.has(normalizeMimeType(contentType))
}

export function isMonospaceTextAttachment(filename: string, contentType?: string): boolean {
  const cleanName = fileBasename(filename)
  const dot = cleanName.lastIndexOf('.')
  if (dot >= 0 && dot < cleanName.length - 1) {
    const ext = cleanName.slice(dot)
    return !PROSE_TEXT_EXTENSIONS.has(ext)
  }
  const normalizedType = normalizeMimeType(contentType)
  if (MARKDOWN_CONTENT_TYPES.has(normalizedType)) {
    return false
  }
  if (!cleanName && normalizedType && PROSE_TEXT_CONTENT_TYPES.has(normalizedType)) {
    return false
  }
  return true
}

export function slugifyMarkdownHeading(text: string): string {
  return text
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .replace(/\s/gu, '-')
}

export function findMarkdownHeadingByAnchor(
  headingTexts: readonly string[],
  rawAnchor: string,
): number {
  const stripped = rawAnchor.trim().replace(/^#+/u, '')
  if (!stripped) return -1
  let decoded = stripped
  try {
    decoded = decodeURIComponent(stripped)
  } catch {
    decoded = stripped
  }
  const target = decoded.trim().toLowerCase()
  if (!target) return -1

  const seen = new Map<string, number>()
  const slugs = headingTexts.map((text) => {
    const base = slugifyMarkdownHeading(text)
    if (!base) return ''
    const count = seen.get(base) ?? 0
    seen.set(base, count + 1)
    return count === 0 ? base : `${base}-${count}`
  })

  const exactIdx = slugs.indexOf(target)
  if (exactIdx >= 0) return exactIdx

  const collapsedTarget = target.replace(/-+/gu, '-')
  return slugs.findIndex(slug => Boolean(slug) && slug.replace(/-+/gu, '-') === collapsedTarget)
}

export function formatLineCountLabel(lineCount: number): string {
  const safe = Math.max(0, Math.floor(Number.isFinite(lineCount) ? lineCount : 0))
  return safe === 1 ? '1 line' : `${safe.toLocaleString('en-US')} lines`
}

export function formatAttachmentReaderStats(
  sizeBytes: number | undefined,
  lineCount?: number,
  wordCount?: number,
): string {
  const parts: string[] = []
  const size = assistantAttachmentSizeLabel(sizeBytes)
  if (size) parts.push(size)
  if (typeof lineCount === 'number' && Number.isFinite(lineCount) && lineCount >= 0) {
    parts.push(formatLineCountLabel(lineCount))
  }
  if (typeof wordCount === 'number' && Number.isFinite(wordCount) && wordCount >= 0) {
    const safeWords = Math.floor(wordCount)
    parts.push(safeWords === 1 ? '1 word' : `${safeWords.toLocaleString('en-US')} words`)
  }
  return parts.join(' · ')
}

export interface TextAttachmentSummary {
  lineCount: number
  wordCount: number
  excerpt: string
  truncated: boolean
}

export function splitTextAttachmentLines(content: string): string[] {
  const normalized = content.replace(/\r\n?/gu, '\n')
  if (normalized.length === 0) return []
  const body = normalized.endsWith('\n') ? normalized.slice(0, -1) : normalized
  return body.split('\n')
}

export function summarizeTextAttachment(
  content: string,
  maxLines = 4,
  maxChars = 280,
): TextAttachmentSummary {
  const lines = splitTextAttachmentLines(content)
  if (lines.length === 0) {
    return {
      lineCount: 0,
      wordCount: 0,
      excerpt: 'Empty text file',
      truncated: false,
    }
  }
  const normalized = content.replace(/\r\n?/gu, '\n')
  const lineCount = lines.length
  const trimmedAll = normalized.trim()
  const wordCount = trimmedAll ? trimmedAll.split(/\s+/u).length : 0

  const nonEmpty = lines
    .map(line => line.trimEnd())
    .filter(line => line.trim().length > 0)
  const joined = nonEmpty.length > 0
    ? nonEmpty.slice(0, Math.max(1, maxLines)).join('\n')
    : 'Empty text file'
  const chars = Array.from(joined)
  const bounded = chars.length > maxChars ? chars.slice(0, maxChars).join('').trimEnd() : joined
  const truncated = chars.length > maxChars || nonEmpty.length > Math.max(1, maxLines)

  return {
    lineCount,
    wordCount,
    excerpt: bounded,
    truncated,
  }
}

export interface TextMatchSegment {
  text: string
  match: boolean
}

export interface TextMatchPosition {
  lineIndex: number
  start: number
  end: number
}

export interface TextMatchResult {
  matches: TextMatchPosition[]
  capped: boolean
}

export function splitLineByMatches(line: string, query: string): TextMatchSegment[] {
  const q = query.trim()
  if (!q || !line) return [{ text: line, match: false }]
  const lower = line.toLowerCase()
  const qLower = q.toLowerCase()
  if (!qLower) return [{ text: line, match: false }]

  const segments: TextMatchSegment[] = []
  let pos = 0
  while (pos < line.length) {
    const idx = lower.indexOf(qLower, pos)
    if (idx === -1) {
      segments.push({ text: line.slice(pos), match: false })
      break
    }
    if (idx > pos) {
      segments.push({ text: line.slice(pos, idx), match: false })
    }
    segments.push({ text: line.slice(idx, idx + q.length), match: true })
    pos = idx + q.length
  }
  return segments.length ? segments : [{ text: line, match: false }]
}

export function findTextMatches(
  lines: readonly string[],
  query: string,
  limit = MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES,
): TextMatchResult {
  const q = query.trim()
  if (!q) return { matches: [], capped: false }
  const qLower = q.toLowerCase()
  if (!qLower) return { matches: [], capped: false }

  const matches: TextMatchPosition[] = []
  let capped = false
  for (let lineIndex = 0; lineIndex < lines.length; lineIndex++) {
    const line = lines[lineIndex]
    const lower = line.toLowerCase()
    let pos = 0
    while (pos < lower.length) {
      const idx = lower.indexOf(qLower, pos)
      if (idx === -1) break
      if (matches.length >= limit) {
        capped = true
        return { matches, capped }
      }
      matches.push({ lineIndex, start: idx, end: idx + q.length })
      pos = idx + q.length
    }
  }
  return { matches, capped }
}

export function saveBlobAsDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(new Blob([blob], { type: 'application/octet-stream' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename || 'attachment'
  anchor.rel = 'noopener'
  try {
    document.body.append(anchor)
    anchor.click()
  } finally {
    anchor.remove?.()
    window.setTimeout(() => URL.revokeObjectURL(url), 30_000)
  }
}
