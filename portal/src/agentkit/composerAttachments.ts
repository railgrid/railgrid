import type { AgentKitAttachmentReceipt } from './composer'

/** Client-side safety bound for the browser upload path (images). */
export const MAX_ASSISTANT_ATTACHMENT_BYTES = 8 << 20
export const MAX_ASSISTANT_TEXT_ATTACHMENT_BYTES = 10 << 20
/** Any other file is uploaded as a "file" attachment (metadata only to the model). */
export const MAX_ASSISTANT_FILE_ATTACHMENT_BYTES = 25 << 20
export const MAX_ASSISTANT_ATTACHMENTS_PER_TURN = 8
export const MAX_ASSISTANT_ATTACHMENT_AGGREGATE_BYTES = 50 << 20
/** Keep ordinary paste inline; larger content becomes a durable text receipt. */
export const ASSISTANT_LARGE_PASTE_BYTES = 10 << 10
/** Read only a small browser-side window when showing a text attachment card. */
export const ASSISTANT_TEXT_PREVIEW_MAX_BYTES = 4 << 10
/** Keep the visible text card compact even when its first line is very long. */
export const ASSISTANT_TEXT_PREVIEW_MAX_CHARS = 180
export const ASSISTANT_IMAGE_ACCEPT = 'image/png,image/jpeg,image/webp'
export const ASSISTANT_TEXT_ACCEPT = '.txt,.md,.markdown,.rst,.adoc,.tex,.org,.json,.jsonc,.jsonl,.ndjson,.yaml,.yml,.toml,.ini,.cfg,.conf,.env,.properties,.csv,.tsv,.log,.xml,.graphql,.gql,.proto,.tf,.tfvars,.hcl,.diff,.patch,.sh,.bash,.zsh,.fish,.ps1,.bat,.cmd,.html,.htm,.css,.scss,.sass,.less,.vue,.svelte,.go,.mod,.sum,.ts,.tsx,.mts,.cts,.js,.jsx,.mjs,.cjs,.py,.pyi,.rb,.rs,.java,.kt,.kts,.scala,.c,.h,.cc,.cpp,.cxx,.hpp,.hh,.cs,.swift,.m,.php,.lua,.pl,.r,.sql,.dockerfile,.makefile,.mk,.cmake,.gradle,.nix,.zig,.ex,.exs,.erl,.hs,.clj,.dart,.gitignore,.dockerignore,.editorconfig,text/*,application/json,application/xml,application/yaml,application/x-yaml,application/toml,application/javascript,application/typescript,application/sql,application/x-sh,application/graphql'
/** Any file type can be attached; images and text keep their model-visible handling. */
export const ASSISTANT_ATTACHMENT_ACCEPT = ''
export const ASSISTANT_ATTACHMENT_RESOLUTION_ERROR = 'Resolve attachment uploads before sending (retry or remove the failed attachment).'

const TEXT_FILE_EXTENSIONS = new Set([
  // Docs/plain
  '.txt', '.md', '.markdown', '.rst', '.adoc', '.tex', '.org',
  // Config/data/logs
  '.json', '.jsonc', '.jsonl', '.ndjson', '.yaml', '.yml', '.toml', '.ini', '.cfg', '.conf', '.env', '.properties',
  '.csv', '.tsv', '.log', '.xml', '.graphql', '.gql', '.proto', '.tf', '.tfvars', '.hcl',
  // Diff/shell
  '.diff', '.patch', '.sh', '.bash', '.zsh', '.fish', '.ps1', '.bat', '.cmd',
  // Web/markup
  '.html', '.htm', '.css', '.scss', '.sass', '.less', '.vue', '.svelte',
  // Source code
  '.go', '.mod', '.sum',
  '.ts', '.tsx', '.mts', '.cts',
  '.js', '.jsx', '.mjs', '.cjs',
  '.py', '.pyi', '.rb', '.rs', '.java', '.kt', '.kts', '.scala',
  '.c', '.h', '.cc', '.cpp', '.cxx', '.hpp', '.hh',
  '.cs', '.swift', '.m', '.php', '.lua', '.pl', '.r', '.sql',
  '.dockerfile', '.makefile', '.mk', '.cmake', '.gradle', '.nix', '.zig', '.ex', '.exs', '.erl', '.hs', '.clj', '.dart',
  // Dotfiles with no secondary extension
  '.gitignore', '.dockerignore', '.editorconfig',
])
const TEXT_FILENAMES = new Set([
  'dockerfile', 'makefile', 'procfile', 'justfile', 'jenkinsfile', 'vagrantfile',
  'gemfile', 'rakefile', 'readme', 'license', 'changelog',
])
const IMAGE_FILE_EXTENSIONS = /\.(?:png|jpe?g|webp)$/iu
const SUPPORTED_IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/webp'])
const SUPPORTED_TEXT_APPLICATION_TYPES = new Set([
  'application/json',
  'application/ld+json',
  'application/ndjson',
  'application/x-ndjson',
  'application/xml',
  'application/xhtml+xml',
  'application/yaml',
  'application/x-yaml',
  'application/toml',
  'application/x-toml',
  'application/javascript',
  'application/x-javascript',
  'application/ecmascript',
  'application/typescript',
  'application/x-typescript',
  'application/sql',
  'application/x-sql',
  'application/x-sh',
  'application/x-shellscript',
  'application/graphql',
  'application/x-httpd-php',
])
const FILENAME_FALLBACK_TYPES = new Set(['application/octet-stream', 'binary/octet-stream'])
const MIME_TYPE_PATTERN = /^[a-z0-9][a-z0-9!#$&^_.+-]*\/[a-z0-9][a-z0-9!#$&^_.+-]*$/u

export type AssistantAttachmentKind = 'image' | 'text' | 'file'

export type AssistantAttachmentStatus = 'staged' | 'uploading' | 'ready' | 'error' | 'deleting'

export interface AssistantStagedAttachment {
  clientID: string
  file: File
  receipt?: AgentKitAttachmentReceipt
  status: AssistantAttachmentStatus
  error?: string
  retryable?: boolean
  retryAction?: 'upload' | 'delete'
}

/**
 * Keep the attachment error banner derived from candidate state. A transient
 * upload error must not survive after that candidate succeeds or is removed,
 * while another failed candidate still keeps an actionable message visible.
 */
export function assistantAttachmentErrorMessage(
  attachments: readonly Pick<AssistantStagedAttachment, 'status' | 'error'>[],
): string {
  const detail = attachments.find((attachment) => attachment.status === 'error' && attachment.error?.trim())?.error?.trim()
  if (detail) return detail
  return attachments.some((attachment) => attachment.status === 'error')
    ? ASSISTANT_ATTACHMENT_RESOLUTION_ERROR
    : ''
}

/** A receipt is still usable only when its immutable content identity matches. */
export function assistantAttachmentReceiptsMatch(
  expected: Pick<AgentKitAttachmentReceipt, 'id' | 'filename' | 'contentType' | 'sizeBytes' | 'sha256'>,
  actual: Pick<AgentKitAttachmentReceipt, 'id' | 'filename' | 'contentType' | 'sizeBytes' | 'sha256'>,
): boolean {
  return expected.id === actual.id &&
    expected.filename === actual.filename &&
    expected.contentType === actual.contentType &&
    expected.sizeBytes === actual.sizeBytes &&
    expected.sha256.toLowerCase() === actual.sha256.toLowerCase()
}

/** Return ready client candidates whose provisional receipt is no longer listed. */
export function staleAssistantAttachmentClientIDs(
  candidates: readonly Pick<AssistantStagedAttachment, 'clientID' | 'receipt' | 'status'>[],
  listedReceipts: readonly AgentKitAttachmentReceipt[],
): string[] {
  return candidates
    .filter((candidate) => candidate.status === 'ready' && candidate.receipt)
    .filter((candidate) => !listedReceipts.some((receipt) => assistantAttachmentReceiptsMatch(candidate.receipt!, receipt)))
    .map((candidate) => candidate.clientID)
}

/** Recognize only a precise attachment receipt failure as retryable recovery. */
export function isAssistantAttachmentReceiptUnavailableError(error: unknown): boolean {
  const record = error && typeof error === 'object' ? error as { status?: unknown } : undefined
  const status = typeof record?.status === 'number' ? record.status : undefined
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : ''
  return (status === 400 || status === 404 || status === 409) &&
    /attachment/i.test(message) &&
    /(expired|invalid|missing|no longer|not available|not found|stale|unavailable|does not exist|receipt)/i.test(message)
}

/** Project untrusted API data into the immutable receipt used by content parts. */
export function agentKitAttachmentReceipt(value: unknown): AgentKitAttachmentReceipt | null {
  if (!value || typeof value !== 'object') return null
  const raw = value as Record<string, unknown>
  const id = typeof raw.id === 'string' ? raw.id.trim() : ''
  const filename = typeof raw.filename === 'string' ? raw.filename.trim() : ''
  const contentType = typeof raw.contentType === 'string' ? raw.contentType.trim().toLowerCase() : ''
  const sizeBytes = typeof raw.sizeBytes === 'number' && Number.isSafeInteger(raw.sizeBytes) ? raw.sizeBytes : -1
  const sha256 = typeof raw.sha256 === 'string' ? raw.sha256.trim().toLowerCase() : ''
  const createdAt = typeof raw.createdAt === 'string' ? raw.createdAt.trim() : ''
  const kind = assistantAttachmentContentTypeKind(contentType, sizeBytes)
  const maxBytes = kind === 'image' ? MAX_ASSISTANT_ATTACHMENT_BYTES : kind === 'text' ? MAX_ASSISTANT_TEXT_ATTACHMENT_BYTES : MAX_ASSISTANT_FILE_ATTACHMENT_BYTES
  if (!id || !filename || !MIME_TYPE_PATTERN.test(contentType) || sizeBytes <= 0 || sizeBytes > maxBytes || !/^[a-f0-9]{64}$/u.test(sha256) || !createdAt) return null
  return { id, filename, contentType, sizeBytes, sha256, createdAt }
}

/** Mirror the backend's KindText content-type check (`text/*` plus text application types). */
export function assistantAttachmentIsTextContentType(contentType: string): boolean {
  const normalized = contentType.trim().toLowerCase()
  return normalized.startsWith('text/') || SUPPORTED_TEXT_APPLICATION_TYPES.has(normalized)
}

/** Mirror the backend's IsTextFilename check for UTF-8 text, config, data, log, and source files. */
export function assistantAttachmentIsTextFilename(filename: string): boolean {
  const name = filename.trim()
  if (!name || /[/\\\0\r\n]/u.test(name) || name === '.' || name === '..') return false
  const dot = name.lastIndexOf('.')
  if (dot >= 0 && dot < name.length - 1) {
    return TEXT_FILE_EXTENSIONS.has(name.slice(dot).toLowerCase())
  }
  return TEXT_FILENAMES.has(name.toLowerCase())
}

/** Receipt kind from its content type: only PNG/JPEG/WebP and readable text reach the model as content. */
export function assistantAttachmentContentTypeKind(contentType: string, sizeBytes?: number): AssistantAttachmentKind {
  const normalized = contentType.trim().toLowerCase()
  const kind: AssistantAttachmentKind = SUPPORTED_IMAGE_TYPES.has(normalized)
    ? 'image'
    : assistantAttachmentIsTextContentType(normalized)
      ? 'text'
      : 'file'
  if (kind === 'image' && typeof sizeBytes === 'number' && sizeBytes > MAX_ASSISTANT_ATTACHMENT_BYTES) return 'file'
  if (kind === 'text' && typeof sizeBytes === 'number' && sizeBytes > MAX_ASSISTANT_TEXT_ATTACHMENT_BYTES) return 'file'
  return kind
}

/** Compact size label for attachment chips ("24.8 MiB"). */
export function assistantAttachmentSizeLabel(bytes: number | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes < 0) return ''
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB']
  let value = bytes / 1024
  let unit = units[0]
  for (let index = 0; value >= 1024 && index < units.length - 1; index++) {
    value /= 1024
    unit = units[index + 1]
  }
  return `${value.toFixed(1)} ${unit}`
}

const CONTENT_TYPE_LABELS: Record<string, string> = {
  'image/png': 'PNG',
  'image/jpeg': 'JPG',
  'image/webp': 'WEBP',
  'text/plain': 'TXT',
  'text/markdown': 'MD',
  'text/csv': 'CSV',
  'text/tab-separated-values': 'TSV',
  'text/html': 'HTML',
  'text/css': 'CSS',
  'text/typescript': 'TS',
  'text/javascript': 'JS',
  'application/json': 'JSON',
  'application/yaml': 'YAML',
  'application/x-yaml': 'YAML',
  'application/toml': 'TOML',
  'application/xml': 'XML',
  'application/sql': 'SQL',
  'application/pdf': 'PDF',
}

/** Short uppercase file type label for compact attachment tiles ("TXT", "PDF", "PNG"). */
export function assistantAttachmentTypeLabel(filename: string, contentType?: string): string {
  const cleanName = filename.trim()
  const dot = cleanName.lastIndexOf('.')
  if (dot > 0 && dot < cleanName.length - 1) {
    const ext = cleanName.slice(dot + 1).replace(/[^a-zA-Z0-9]/gu, '').toUpperCase()
    if (ext && ext.length <= 6) return ext
  }
  const normalizedType = (contentType ?? '').trim().toLowerCase()
  if (normalizedType && CONTENT_TYPE_LABELS[normalizedType]) return CONTENT_TYPE_LABELS[normalizedType]
  return 'FILE'
}

/** Compact one-line metadata label ("TXT · 12 B" or "TXT"). */
export function assistantAttachmentMetaLabel(filename: string, contentType?: string, sizeBytes?: number): string {
  const type = assistantAttachmentTypeLabel(filename, contentType)
  const size = assistantAttachmentSizeLabel(sizeBytes)
  return size ? `${type} · ${size}` : type
}

export function assistantAttachmentIsImage(file: Pick<File, 'name' | 'type'>): boolean {
  const contentType = file.type.trim().toLowerCase()
  return SUPPORTED_IMAGE_TYPES.has(contentType) || ((FILENAME_FALLBACK_TYPES.has(contentType) || !contentType) && IMAGE_FILE_EXTENSIONS.test(file.name.trim()))
}

export function assistantAttachmentIsText(file: Pick<File, 'name' | 'type'>): boolean {
  const contentType = file.type.trim().toLowerCase()
  const name = file.name.trim()
  if (!assistantAttachmentIsTextFilename(name)) return false
  return assistantAttachmentIsTextContentType(contentType)
    || FILENAME_FALLBACK_TYPES.has(contentType)
    || !contentType
    || (contentType === 'video/mp2t' && /\.ts$/iu.test(name))
}

/** Images and text become model content; every other file is a "file" attachment. */
export function assistantAttachmentKind(file: Pick<File, 'name' | 'type'>): AssistantAttachmentKind {
  if (assistantAttachmentIsImage(file)) return 'image'
  if (assistantAttachmentIsText(file)) return 'text'
  return 'file'
}

/** Every file type can be attached; the per-kind size limit still applies. */
export function assistantAttachmentIsSupported(file: Pick<File, 'name' | 'type'>): boolean {
  return typeof file.name === 'string' && typeof file.type === 'string'
}

export function assistantAttachmentMaxBytes(file: Pick<File, 'name' | 'type'>): number {
  const kind = assistantAttachmentKind(file)
  if (kind === 'text') return MAX_ASSISTANT_TEXT_ATTACHMENT_BYTES
  if (kind === 'image') return MAX_ASSISTANT_ATTACHMENT_BYTES
  return MAX_ASSISTANT_FILE_ATTACHMENT_BYTES
}

export function assistantAttachmentPart(receipt: AgentKitAttachmentReceipt) {
  return { type: 'attachment' as const, attachment: receipt }
}

export interface AssistantAttachmentTextPreview {
  text: string
  truncated: boolean
}

/**
 * Read a bounded first-line excerpt for a text attachment card. The returned
 * value is plain text; Vue callers must render it with interpolation rather
 * than v-html so untrusted file contents stay escaped.
 */
export async function readAssistantAttachmentTextPreview(
  file: Pick<File, 'size' | 'slice'>,
): Promise<AssistantAttachmentTextPreview> {
  const source = await file.slice(0, ASSISTANT_TEXT_PREVIEW_MAX_BYTES).text()
  const normalized = source.replace(/\r\n?/gu, '\n')
  const lines = normalized.split('\n')
  const firstContentLine = lines.findIndex((line) => line.trim().length > 0)
  const firstLine = firstContentLine >= 0 ? lines[firstContentLine].trim() : ''
  const excerpt = firstLine || (source.trim() ? source.trim().replace(/\s+/gu, ' ') : 'Empty text file')
  const bounded = Array.from(excerpt).slice(0, ASSISTANT_TEXT_PREVIEW_MAX_CHARS).join('')
  const hasAdditionalLines = firstContentLine >= 0 && firstContentLine < lines.length - 1
  return {
    text: bounded,
    truncated: bounded !== excerpt || hasAdditionalLines || file.size > ASSISTANT_TEXT_PREVIEW_MAX_BYTES,
  }
}

export interface AssistantAttachmentCandidate {
  file?: Pick<File, 'size'>
  receipt?: Pick<AgentKitAttachmentReceipt, 'sizeBytes'>
  status?: AssistantAttachmentStatus
}

/**
 * Apply the same browser-side checks to every attachment surface. Invalid
 * candidates are intentionally not counted against the turn limits so users
 * can correct them without first removing an error chip.
 */
export function assistantAttachmentValidationError(
  file: Pick<File, 'name' | 'type' | 'size'>,
  existing: readonly AssistantAttachmentCandidate[] = [],
): string | null {
  if (file.size <= 0) {
    return 'Empty files cannot be attached. Choose a file with content.'
  }
  const maxBytes = assistantAttachmentMaxBytes(file)
  if (file.size > maxBytes) {
    const limit = `${Math.floor(maxBytes / (1024 * 1024)) || 1} MiB`
    const kind = assistantAttachmentKind(file)
    return kind === 'image'
      ? `Images must be ${limit} or smaller. Choose a smaller file.`
      : kind === 'text'
        ? `Text files must be ${limit} or smaller. Choose a smaller file.`
        : `Files must be ${limit} or smaller. Choose a smaller file.`
  }
  const active = existing.filter((candidate) => candidate.status !== 'error')
  if (active.length >= MAX_ASSISTANT_ATTACHMENTS_PER_TURN) {
    return `A turn can contain at most ${MAX_ASSISTANT_ATTACHMENTS_PER_TURN} attachments.`
  }
  const aggregateBytes = active.reduce((total, candidate) => total + (candidate.file?.size ?? candidate.receipt?.sizeBytes ?? 0), 0)
  if (aggregateBytes + file.size > MAX_ASSISTANT_ATTACHMENT_AGGREGATE_BYTES) {
    return `Attachments in one turn must total ${MAX_ASSISTANT_ATTACHMENT_AGGREGATE_BYTES >> 20} MiB or less.`
  }
  return null
}

export function newAssistantStagedAttachment(file: File, error?: string): AssistantStagedAttachment {
  return {
    clientID: `attachment:${Date.now()}:${Math.random().toString(36).slice(2)}`,
    file,
    status: error ? 'error' : 'staged',
    ...(error ? { error } : {}),
    ...(error ? { retryable: false } : {}),
  }
}
