// Shared, framework-free helpers for importing GitHub repositories and
// uploading local code files/folders into a Railgrid Cloud project.
// Limits mirror pkg/addons/apps/virtual-workspaces/apps/projects/files.go
// and pkg/addons/apps/workspace/store.go.

/** Per-file ceiling for binary workspace writes (decoded bytes). */
export const PROJECT_FILE_MAX_BYTES = 25 * 1024 * 1024

/** Per-file ceiling for text (valid UTF-8, NUL-free) workspace writes; mirrors workspace.MaxTextFileBytes and codecommit.TextFileMaxBytes. */
export const PROJECT_TEXT_FILE_MAX_BYTES = 2 * 1024 * 1024

/** Server ceiling on files per files-upload request. */
export const PROJECT_UPLOAD_MAX_FILES_PER_BATCH = 100

/** Server ceiling on decoded bytes per files-upload request. */
export const PROJECT_UPLOAD_MAX_BYTES_PER_BATCH = 48 * 1024 * 1024

export const IGNORED_UPLOAD_DIRS = new Set([
  '.git',
  '.assistant-snapshots',
  'node_modules',
  'dist',
  'build',
  '.next',
  '.nuxt',
  '.svelte-kit',
  '.venv',
  'venv',
  '__pycache__',
  '.cache',
  'target',
  '.turbo',
])

const WORKSPACE_WRITE_TEMP_PREFIX = '.workspace-write-'

/** Returns true when a directory segment should be ignored during project upload. */
export function isIgnoredUploadDir(segment: string): boolean {
  const lower = segment.toLowerCase()
  return lower === '.git'
    || lower.startsWith(WORKSPACE_WRITE_TEMP_PREFIX)
    || IGNORED_UPLOAD_DIRS.has(segment)
}

export const IGNORED_UPLOAD_FILES = new Set([
  '.DS_Store',
  'Thumbs.db',
])

const REPO_SEGMENT_RE = /^[A-Za-z0-9_.-]+$/

export interface ParsedGitHubRepo {
  owner: string
  repo: string
  fullName: string
  branch?: string
  path?: string
}

export interface UploadCandidate {
  file: File
  relativePath?: string
}

export interface PreparedUploadFile {
  path: string
  file: File
  size: number
}

export interface OversizedUploadFile {
  path: string
  size: number
  limit: number
  kind: 'text' | 'binary'
}

export interface PreparedProjectUpload {
  files: PreparedUploadFile[]
  skippedIgnored: number
  skippedIgnoredGroups: string[]
  oversized: OversizedUploadFile[]
  totalBytes: number
  batchCount: number
  rootFolderName: string
}

export interface EncodedProjectUploadFile {
  name: string
  content: string
  encoding?: 'base64'
}

/**
 * Parse an "owner/repo" slug, GitHub repository URL, or monorepo tree URL
 * ("https://github.com/owner/repo/tree/<branch>/<path>" or
 * "owner/repo/tree/<branch>/<path>") into normalized segments.
 * Returns null if the string is not a valid GitHub repository reference.
 */
export function parseGitHubRepoInput(raw: string): ParsedGitHubRepo | null {
  let cleaned = (raw ?? '').trim()
  if (!cleaned) return null
  cleaned = cleaned
    .replace(/^https?:\/\/(?:www\.)?github\.com\//i, '')
    .replace(/^git@github\.com:/i, '')
    .replace(/[?#].*$/, '')
    .replace(/\/+$/, '')
    .replace(/\.git$/i, '')
    .replace(/\/+$/, '')
  const parts = cleaned.split('/')
  if (parts.length < 2) return null
  const owner = parts[0]
  const repo = parts[1]
  if (!owner || !repo) return null
  if (owner === '.' || owner === '..' || repo === '.' || repo === '..') return null
  if (owner.length > 100 || repo.length > 100) return null
  if (!REPO_SEGMENT_RE.test(owner) || !REPO_SEGMENT_RE.test(repo)) return null
  if (parts.length === 2) {
    return { owner, repo, fullName: `${owner}/${repo}` }
  }
  if (parts[2] !== 'tree' || parts.length < 4) return null
  const decodeSeg = (seg: string): string | null => {
    try {
      const decoded = decodeURIComponent(seg).trim()
      if (!decoded || decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) return null
      return decoded
    } catch {
      return null
    }
  }
  const branch = decodeSeg(parts[3])
  if (!branch) return null
  const result: ParsedGitHubRepo = { owner, repo, fullName: `${owner}/${repo}`, branch }
  if (parts.length > 4) {
    const pathSegments: string[] = []
    for (let i = 4; i < parts.length; i++) {
      const seg = decodeSeg(parts[i])
      if (!seg) return null
      pathSegments.push(seg)
    }
    if (pathSegments.length > 0) {
      result.path = pathSegments.join('/')
    }
  }
  return result
}

/**
 * Derive a readable project display name from a repo slug ("acme/billing-ui")
 * or folder name ("invoice-importer").
 */
export function deriveDisplayNameFromSource(raw: string): string {
  const leaf = (raw ?? '')
    .trim()
    .replace(/\\/g, '/')
    .replace(/\/+$/, '')
    .split('/')
    .filter(Boolean)
    .pop() ?? ''
  const withoutExt = leaf.replace(/\.git$/i, '').replace(/\.[^.]+$/, (ext) => (leaf.includes('.') && !leaf.startsWith('.') ? ext : ''))
  const cleanLeaf = leaf.replace(/\.git$/i, '') || withoutExt
  const words = cleanLeaf
    .split(/[-_\s.]+/)
    .map(w => w.trim())
    .filter(Boolean)
  if (!words.length) return ''
  return words
    .map((word) => {
      const lower = word.toLowerCase()
      if (lower === 'ui' || lower === 'api' || lower === 'sdk' || lower === 'cli' || lower === 'ai' || lower === 'db') {
        return lower.toUpperCase()
      }
      return word.charAt(0).toUpperCase() + word.slice(1)
    })
    .join(' ')
    .slice(0, 128)
}

/**
 * Normalize a relative upload path to forward slashes without leading "./" or "/".
 * Returns '' if the path is empty, ends in a slash, or tries to escape with "..".
 */
export function normalizeRelativeUploadPath(raw: string): string {
  const cleaned = (raw ?? '').trim().replace(/\\/g, '/')
  if (!cleaned || cleaned.endsWith('/')) return ''
  const rawSegments = cleaned.split('/')
  const segments: string[] = []
  for (const seg of rawSegments) {
    if (!seg || seg === '.') continue
    if (seg === '..') return ''
    segments.push(seg)
  }
  return segments.join('/')
}

/** Returns true when a normalized path falls inside an ignored dir or is an ignored file. */
export function shouldIgnoreUploadPath(relPath: string): boolean {
  const segments = relPath.split('/').filter(Boolean)
  if (!segments.length) return true
  for (let i = 0; i < segments.length - 1; i++) {
    if (isIgnoredUploadDir(segments[i])) return true
  }
  const leaf = segments[segments.length - 1]
  return isIgnoredUploadDir(leaf) || IGNORED_UPLOAD_FILES.has(leaf)
}

function ignoredGroupName(relPath: string): string {
  const segments = relPath.split('/').filter(Boolean)
  for (let i = 0; i < segments.length - 1; i++) {
    if (isIgnoredUploadDir(segments[i])) return `${segments[i]}/`
  }
  return segments[segments.length - 1] ?? relPath
}

/**
 * Validate, optionally strip a single common root directory, filter ignored build/VCS
 * entries, deduplicate, and compute batch counts for a list of upload candidates.
 */
export function prepareProjectUploadFiles(
  candidates: readonly UploadCandidate[],
  opts: { stripSingleRootDir?: boolean } = {},
): PreparedProjectUpload {
  const normalized: Array<{ path: string; file: File }> = []
  for (const entry of candidates) {
    const rawPath = entry.relativePath
      || (entry.file as File & { webkitRelativePath?: string }).webkitRelativePath
      || entry.file.name
    const clean = normalizeRelativeUploadPath(rawPath)
    if (!clean) continue
    normalized.push({ path: clean, file: entry.file })
  }

  let rootFolderName = ''
  if (opts.stripSingleRootDir && normalized.length > 0) {
    const firstSegments = normalized.map(item => item.path.split('/'))
    const allHaveDir = firstSegments.every(segs => segs.length > 1)
    if (allHaveDir) {
      const candidateRoot = firstSegments[0][0]
      if (candidateRoot && firstSegments.every(segs => segs[0] === candidateRoot)) {
        rootFolderName = candidateRoot
      }
    }
  }

  const seen = new Set<string>()
  const files: PreparedUploadFile[] = []
  const oversized: OversizedUploadFile[] = []
  const ignoredGroupsSet = new Set<string>()
  let skippedIgnored = 0
  let totalBytes = 0

  for (const item of normalized) {
    const relPath = rootFolderName ? item.path.slice(rootFolderName.length + 1) : item.path
    if (!relPath) continue
    if (shouldIgnoreUploadPath(relPath)) {
      skippedIgnored += 1
      ignoredGroupsSet.add(ignoredGroupName(relPath))
      continue
    }
    if (seen.has(relPath)) continue
    seen.add(relPath)
    const size = Number.isFinite(item.file.size) ? item.file.size : 0
    if (size > PROJECT_FILE_MAX_BYTES) {
      oversized.push({ path: relPath, size, limit: PROJECT_FILE_MAX_BYTES, kind: 'binary' })
      continue
    }
    files.push({ path: relPath, file: item.file, size })
    totalBytes += size
  }

  const batches = chunkProjectUploadFiles(files)
  return {
    files,
    skippedIgnored,
    skippedIgnoredGroups: Array.from(ignoredGroupsSet).sort(),
    oversized,
    totalBytes,
    batchCount: batches.length,
    rootFolderName,
  }
}

/**
 * Partition files into sequential batches respecting both the 100-file count
 * limit and the 48 MiB decoded byte limit.
 */
export function chunkProjectUploadFiles(files: readonly PreparedUploadFile[]): PreparedUploadFile[][] {
  if (!files.length) return []
  const batches: PreparedUploadFile[][] = []
  let current: PreparedUploadFile[] = []
  let currentBytes = 0

  for (const entry of files) {
    const size = Math.max(0, entry.size)
    const exceedsCount = current.length >= PROJECT_UPLOAD_MAX_FILES_PER_BATCH
    const exceedsBytes = current.length > 0 && currentBytes + size > PROJECT_UPLOAD_MAX_BYTES_PER_BATCH
    if (exceedsCount || exceedsBytes) {
      batches.push(current)
      current = []
      currentBytes = 0
    }
    current.push(entry)
    currentBytes += size
  }
  if (current.length > 0) batches.push(current)
  return batches
}

function bytesToBase64(bytes: Uint8Array): string {
  const chunkSize = 0x8000
  let binary = ''
  for (let i = 0; i < bytes.length; i += chunkSize) {
    const slice = bytes.subarray(i, i + chunkSize)
    binary += String.fromCharCode(...slice)
  }
  return btoa(binary)
}

function decodeUtf8Text(bytes: Uint8Array): string | null {
  for (let i = 0; i < bytes.length; i++) {
    if (bytes[i] === 0) return null
  }
  try {
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    return null
  }
}

/**
 * Inspect prepared files above PROJECT_TEXT_FILE_MAX_BYTES to enforce the
 * server's 2 MiB text-file limit (workspace.MaxTextFileBytes /
 * codecommit.TextFileMaxBytes) before uploading.
 * Binary files (containing NUL bytes or invalid UTF-8) stay allowed up to
 * PROJECT_FILE_MAX_BYTES (25 MiB).
 */
export async function validatePreparedProjectUpload(
  prepared: PreparedProjectUpload,
): Promise<PreparedProjectUpload> {
  if (!prepared.files.some(entry => entry.size > PROJECT_TEXT_FILE_MAX_BYTES)) {
    return prepared
  }
  const kept: PreparedUploadFile[] = []
  const oversized: OversizedUploadFile[] = [...prepared.oversized]
  let changed = false
  let totalBytes = 0

  for (const entry of prepared.files) {
    if (entry.size <= PROJECT_TEXT_FILE_MAX_BYTES) {
      kept.push(entry)
      totalBytes += entry.size
      continue
    }
    const bytes = new Uint8Array(await entry.file.arrayBuffer())
    if (bytes.length > PROJECT_FILE_MAX_BYTES) {
      oversized.push({ path: entry.path, size: bytes.length, limit: PROJECT_FILE_MAX_BYTES, kind: 'binary' })
      changed = true
      continue
    }
    if (bytes.length > PROJECT_TEXT_FILE_MAX_BYTES && decodeUtf8Text(bytes) !== null) {
      oversized.push({ path: entry.path, size: bytes.length, limit: PROJECT_TEXT_FILE_MAX_BYTES, kind: 'text' })
      changed = true
      continue
    }
    kept.push(entry)
    totalBytes += entry.size
  }

  if (!changed) return prepared
  return {
    ...prepared,
    files: kept,
    oversized,
    totalBytes,
    batchCount: chunkProjectUploadFiles(kept).length,
  }
}

/** Format a concise user-facing error message for oversized text and/or binary upload files. */
export function formatOversizedUploadError(oversized: readonly OversizedUploadFile[]): string {
  const sample = oversized
    .slice(0, 2)
    .map(item => `${item.path} (${formatUploadByteSize(item.size)})`)
    .join(', ')
  const suffix = oversized.length > 2 ? ` and ${oversized.length - 2} more` : ''
  const hasText = oversized.some(item => item.kind === 'text')
  const hasBinary = oversized.some(item => item.kind === 'binary')
  if (hasText && hasBinary) {
    return `Some files exceed upload limits (2 MiB for text, 25 MiB for binary): ${sample}${suffix}.`
  }
  if (hasText) {
    return `Text files must be 2 MiB or smaller: ${sample}${suffix}.`
  }
  return `Files must be 25 MiB or smaller: ${sample}${suffix}.`
}

/**
 * Encode one file for projects/files-upload: valid UTF-8 text without NUL bytes
 * is sent as plain text, everything else as base64.
 */
export async function encodeProjectUploadFile(entry: PreparedUploadFile): Promise<EncodedProjectUploadFile> {
  const buffer = await entry.file.arrayBuffer()
  const bytes = new Uint8Array(buffer)
  const text = decodeUtf8Text(bytes)
  if (text !== null) {
    return { name: entry.path, content: text }
  }
  return {
    name: entry.path,
    content: bytesToBase64(bytes),
    encoding: 'base64',
  }
}

interface FileSystemEntryLike {
  isFile: boolean
  isDirectory: boolean
  name: string
  file?: (success: (file: File) => void, error?: (err: unknown) => void) => void
  createReader?: () => {
    readEntries: (success: (entries: FileSystemEntryLike[]) => void, error?: (err: unknown) => void) => void
  }
}

function readEntryFile(entry: FileSystemEntryLike): Promise<File | null> {
  return new Promise((resolve) => {
    if (!entry.file) {
      resolve(null)
      return
    }
    entry.file(
      file => resolve(file),
      () => resolve(null),
    )
  })
}

function readDirectoryBatch(reader: NonNullable<FileSystemEntryLike['createReader']> extends () => infer R ? R : never): Promise<FileSystemEntryLike[]> {
  return new Promise((resolve) => {
    reader.readEntries(
      entries => resolve(entries ?? []),
      () => resolve([]),
    )
  })
}

async function traverseEntry(
  entry: FileSystemEntryLike,
  prefix: string,
  out: Array<{ file: File; relativePath: string }>,
): Promise<void> {
  const rel = prefix ? `${prefix}/${entry.name}` : entry.name
  if (entry.isDirectory) {
    if (isIgnoredUploadDir(entry.name)) return
    if (!entry.createReader) return
    const reader = entry.createReader()
    for (;;) {
      const batch = await readDirectoryBatch(reader)
      if (!batch.length) break
      for (const child of batch) {
        await traverseEntry(child, rel, out)
      }
    }
    return
  }
  if (entry.isFile) {
    if (IGNORED_UPLOAD_FILES.has(entry.name)) return
    const file = await readEntryFile(entry)
    if (file) out.push({ file, relativePath: rel })
  }
}

/**
 * Extract files (recursively traversing dropped folders while skipping ignored
 * directories like .git and node_modules early) from a DragEvent DataTransfer.
 */
export async function extractDroppedProjectFiles(
  dataTransfer: DataTransfer | null | undefined,
): Promise<{ files: Array<{ file: File; relativePath: string }>; hasDirectories: boolean }> {
  if (!dataTransfer) return { files: [], hasDirectories: false }
  const items = Array.from(dataTransfer.items ?? []).filter(item => item.kind === 'file')
  const entriesSupported = items.length > 0 && items.every(item => typeof item.webkitGetAsEntry === 'function')
  if (entriesSupported) {
    const out: Array<{ file: File; relativePath: string }> = []
    let hasDirectories = false
    for (const item of items) {
      const entry = item.webkitGetAsEntry() as FileSystemEntryLike | null
      if (!entry) {
        const file = item.getAsFile()
        if (file) out.push({ file, relativePath: file.name })
        continue
      }
      if (entry.isDirectory) hasDirectories = true
      await traverseEntry(entry, '', out)
    }
    return { files: out, hasDirectories }
  }
  const files = Array.from(dataTransfer.files ?? []).map(file => ({
    file,
    relativePath: (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name,
  }))
  return { files, hasDirectories: false }
}

/** Concise human byte size using binary units ("2.1 MiB"). */
export function formatUploadByteSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return ''
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  return `${value >= 10 ? Math.round(value) : Math.round(value * 10) / 10} ${units[unit]}`
}
