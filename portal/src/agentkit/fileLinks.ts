// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// File-reference parsing, extraction, icon descriptors, and DOM link creation
// for verified workspace/sandbox file references inside assistant output.

import { Marked } from 'marked'

export interface FileIconDescriptor {
  kind: 'folder' | 'badge' | 'icon'
  glyph?: string
  tone:
    | 'yaml'
    | 'git'
    | 'go'
    | 'js'
    | 'ts'
    | 'vue'
    | 'json'
    | 'html'
    | 'css'
    | 'md'
    | 'docker'
    | 'shell'
    | 'py'
    | 'folder-github'
    | 'folder-src'
    | 'folder-config'
    | 'folder-docs'
    | 'folder-test'
    | 'folder-default'
    | 'default'
}

export function fileIconDescriptor(name: string, dir = false): FileIconDescriptor {
  const low = name.toLowerCase()
  if (dir) {
    if (low === '.github' || low === 'workflows') return { kind: 'folder', tone: 'folder-github' }
    if (low === 'src' || low === 'portal' || low === 'pkg') return { kind: 'folder', tone: 'folder-src' }
    if (low === 'config' || low === '.vite' || low === 'deploy') return { kind: 'folder', tone: 'folder-config' }
    if (low === 'docs') return { kind: 'folder', tone: 'folder-docs' }
    if (low === 'test' || low === 'tests' || low === '__tests__') return { kind: 'folder', tone: 'folder-test' }
    return { kind: 'folder', tone: 'folder-default' }
  }

  if (low === 'go.mod' || low === 'go.sum' || low.endsWith('.go')) {
    return { kind: 'badge', glyph: 'GO', tone: 'go' }
  }
  if (low.endsWith('.yml') || low.endsWith('.yaml')) {
    return { kind: 'badge', glyph: 'Y', tone: 'yaml' }
  }
  if (low.startsWith('.git')) {
    return { kind: 'icon', tone: 'git' }
  }
  if (low === 'dockerfile' || low.startsWith('dockerfile.') || low === '.dockerignore') {
    return { kind: 'icon', tone: 'docker' }
  }
  if (low.endsWith('.ts') || low.endsWith('.tsx') || low.endsWith('.mts')) {
    return { kind: 'badge', glyph: 'TS', tone: 'ts' }
  }
  if (low.endsWith('.js') || low.endsWith('.mjs') || low.endsWith('.cjs') || low.endsWith('.jsx')) {
    return { kind: 'badge', glyph: 'JS', tone: 'js' }
  }
  if (low.endsWith('.vue')) {
    return { kind: 'badge', glyph: 'V', tone: 'vue' }
  }
  if (low.endsWith('.json') || low.endsWith('.jsonc')) {
    return { kind: 'badge', glyph: '{}', tone: 'json' }
  }
  if (low.endsWith('.html') || low.endsWith('.htm')) {
    return { kind: 'badge', glyph: '<>', tone: 'html' }
  }
  if (low.endsWith('.css') || low.endsWith('.scss') || low.endsWith('.less')) {
    return { kind: 'badge', glyph: '#', tone: 'css' }
  }
  if (low.endsWith('.md') || low.endsWith('.mdx')) {
    return { kind: 'badge', glyph: 'M', tone: 'md' }
  }
  if (low.endsWith('.sh') || low.endsWith('.bash') || low.endsWith('.zsh')) {
    return { kind: 'badge', glyph: '$_', tone: 'shell' }
  }
  if (low.endsWith('.py')) {
    return { kind: 'badge', glyph: 'PY', tone: 'py' }
  }
  return { kind: 'icon', tone: 'default' }
}

export interface ResolvedWorkspaceFile {
  path: string
  folderId?: string
  hostPath?: string
}

export interface FileLinkTarget {
  path: string
  folderId?: string
  startLine?: number
  endLine?: number
}

export interface FileLinkIndex {
  resolve(rawPath: string): ResolvedWorkspaceFile | null
}

export interface ParsedFileReference {
  rawPath: string
  startLine?: number
  endLine?: number
  isFileURL: boolean
}

export const FILE_LINK_HASH_PREFIX = '#railgrid-file='
export const FILE_LINK_UNRESOLVED_SENTINEL = '#railgrid-file=unresolved'

const MAX_FILE_REF_LEN = 1024
const NON_FILE_SCHEME_RE = /^(?:https?|mailto|javascript|data|blob|conversation|railgrid-attachment|ftp|ssh|tel|about|chrome):/i
const CONTROL_OR_SPACE_RE = /[\s\x00-\x1f\x7f]/
const HASH_LINE_RE = /#L?(\d+)(?:-L?(\d+))?$/i
const COLON_LINE_RE = /:(\d+)(?:-(\d+)|:(\d+))?$/
const VERSION_LIKE_RE = /^v?\d+(?:\.\d+)+$/i
const EXTENSION_RE = /[^/\\]+\.[A-Za-z0-9]{1,12}$/
const WELL_KNOWN_FILENAMES = new Set([
  'Makefile',
  'Dockerfile',
  'Tiltfile',
  'Procfile',
  'Justfile',
  'Gemfile',
  'Rakefile',
  'Vagrantfile',
  'LICENSE',
  'README',
  'OWNERS',
  'CODEOWNERS',
])

const tokenLexer = new Marked({ gfm: true, breaks: true })

function normalizePositiveInt(raw?: string): number | undefined {
  if (!raw) return undefined
  const n = Number.parseInt(raw, 10)
  return Number.isFinite(n) && n > 0 ? n : undefined
}

function normalizeLineRange(startRaw?: string, endRaw?: string): { startLine?: number; endLine?: number } {
  let startLine = normalizePositiveInt(startRaw)
  let endLine = normalizePositiveInt(endRaw)
  if (!startLine) return {}
  if (endLine !== undefined) {
    if (endLine < startLine) {
      const tmp = startLine
      startLine = endLine
      endLine = tmp
    }
    if (endLine === startLine) endLine = undefined
  }
  return { startLine, ...(endLine !== undefined ? { endLine } : {}) }
}

function stripTrailingSlash(p: string): string {
  if (p.length > 1 && p.endsWith('/')) {
    return p.replace(/\/+$/, '')
  }
  return p
}

export function fileBasename(filePath: string): string {
  const cleaned = filePath.replace(/\\/g, '/')
  const idx = cleaned.lastIndexOf('/')
  return idx === -1 ? cleaned : cleaned.slice(idx + 1)
}

export interface ParseFileReferenceOptions {
  decodePercent?: boolean
}

export function parseFileReference(raw: string, opts?: ParseFileReferenceOptions): ParsedFileReference | null {
  if (typeof raw !== 'string') return null
  let value = raw.trim()
  if (!value || value.length > MAX_FILE_REF_LEN) return null
  if (value.startsWith('#')) return null
  if (NON_FILE_SCHEME_RE.test(value)) return null

  let isFileURL = false
  let hashFragment = ''

  if (/^file:\/\//i.test(value)) {
    isFileURL = true
    const hashIdx = value.indexOf('#')
    if (hashIdx !== -1) {
      hashFragment = value.slice(hashIdx)
      value = value.slice(0, hashIdx)
    }
    let rest = value.slice('file://'.length)
    if (/^localhost\//i.test(rest)) {
      rest = rest.slice('localhost'.length)
    }
    if (!rest.startsWith('/')) return null
    try {
      rest = decodeURIComponent(rest)
    } catch {
      return null
    }
    value = rest
  } else {
    if (CONTROL_OR_SPACE_RE.test(value)) return null
    const hashIdx = value.indexOf('#')
    if (hashIdx !== -1) {
      hashFragment = value.slice(hashIdx)
      value = value.slice(0, hashIdx)
    }
    if (opts?.decodePercent && value.includes('%')) {
      try {
        value = decodeURIComponent(value)
      } catch {
        return null
      }
    }
  }

  if (!value || /[\x00-\x1f\x7f]/.test(value)) return null
  if (value.includes('?') || value.startsWith('//')) return null

  let lineRange: { startLine?: number; endLine?: number } = {}
  if (hashFragment) {
    const hashMatch = HASH_LINE_RE.exec(hashFragment)
    if (hashMatch) {
      lineRange = normalizeLineRange(hashMatch[1], hashMatch[2])
    } else if (!isFileURL) {
      return null
    }
  }

  if (!lineRange.startLine) {
    const colonMatch = COLON_LINE_RE.exec(value)
    if (colonMatch) {
      const prefix = value.slice(0, colonMatch.index)
      if (prefix && !/^[A-Za-z]$/.test(prefix)) {
        lineRange = normalizeLineRange(colonMatch[1], colonMatch[2])
        value = prefix
      }
    }
  }

  if (value.endsWith('/')) return null
  value = stripTrailingSlash(value)
  if (!value || value === '.' || value === '..') return null

  if (!value.startsWith('/')) {
    while (value.startsWith('./')) {
      value = value.slice(2)
    }
    if (!value || value === '.' || value === '..') return null
  }

  if (value.split('/').some(seg => seg === '..')) return null
  if (!isFileURL && !opts?.decodePercent && CONTROL_OR_SPACE_RE.test(value)) return null

  return {
    rawPath: value,
    ...(lineRange.startLine !== undefined ? { startLine: lineRange.startLine } : {}),
    ...(lineRange.endLine !== undefined ? { endLine: lineRange.endLine } : {}),
    isFileURL,
  }
}

export function isPlausibleCodespanFileRef(text: string): boolean {
  const parsed = parseFileReference(text)
  if (!parsed || parsed.isFileURL) return false
  const p = parsed.rawPath
  if (VERSION_LIKE_RE.test(p)) return false
  if (p.includes('/')) {
    const parts = p.split('/').filter(Boolean)
    if (parts.length < 2 && !p.startsWith('/')) return false
    if (p.startsWith('//')) return false
    return parts.every(seg => seg.length > 0)
  }
  const base = fileBasename(p)
  if (WELL_KNOWN_FILENAMES.has(base)) return true
  if (EXTENSION_RE.test(base) && !base.startsWith('.')) return true
  return false
}

function walkCandidateTokens(tokens: readonly unknown[], add: (rawPath: string) => void): void {
  for (const raw of tokens) {
    if (!raw || typeof raw !== 'object') continue
    const token = raw as {
      type?: string
      href?: string
      text?: string
      tokens?: unknown[]
      items?: unknown[]
      header?: Array<{ tokens?: unknown[] }>
      rows?: Array<Array<{ tokens?: unknown[] }>>
    }
    if (token.type === 'code' || token.type === 'html') continue
    if (token.type === 'link') {
      if (typeof token.href === 'string') {
        const parsed = parseFileReference(token.href, { decodePercent: true })
        if (parsed) add(parsed.rawPath)
      }
      // Do not descend into link label children so inner codespans never emit spurious candidates.
      continue
    }
    if (token.type === 'codespan' && typeof token.text === 'string') {
      if (isPlausibleCodespanFileRef(token.text)) {
        const parsed = parseFileReference(token.text)
        if (parsed) add(parsed.rawPath)
      }
      continue
    }
    if (Array.isArray(token.tokens)) walkCandidateTokens(token.tokens, add)
    if (Array.isArray(token.items)) walkCandidateTokens(token.items, add)
    if (Array.isArray(token.header)) {
      for (const cell of token.header) {
        if (Array.isArray(cell?.tokens)) walkCandidateTokens(cell.tokens, add)
      }
    }
    if (Array.isArray(token.rows)) {
      for (const row of token.rows) {
        if (!Array.isArray(row)) continue
        for (const cell of row) {
          if (Array.isArray(cell?.tokens)) walkCandidateTokens(cell.tokens, add)
        }
      }
    }
  }
}

export function extractFileReferenceCandidates(markdownSource: string): string[] {
  if (!markdownSource) return []
  const seen = new Set<string>()
  const out: string[] = []
  const add = (rawPath: string) => {
    if (!rawPath || seen.has(rawPath)) return
    seen.add(rawPath)
    out.push(rawPath)
  }
  const tokens = tokenLexer.lexer(markdownSource)
  walkCandidateTokens(tokens, add)
  return out
}

export function stripFileLinks(source: string): string {
  if (!source || !/file:\/\//i.test(source)) return source
  return source.replace(/\[([^\]\n]{1,256})\]\(file:\/\/[^)\s]+\)/gi, '$1')
}

export function stripForgedFileLinkAttributes(node: Element): void {
  const hadFile = node.hasAttribute('data-railgrid-file')
  node.removeAttribute('data-railgrid-file')
  node.removeAttribute('data-railgrid-file-folder')
  node.removeAttribute('data-railgrid-file-line')
  node.removeAttribute('data-railgrid-file-end-line')
  node.classList.remove('k-ai-file-link')
  if (hadFile) node.removeAttribute('data-k-tip')
}

export function formatFileLineSuffix(startLine?: number, endLine?: number): string {
  if (!startLine || startLine <= 0) return ''
  return endLine && endLine > startLine ? `:${startLine}-${endLine}` : `:${startLine}`
}

export function resolvedFileIdentity(file: ResolvedWorkspaceFile): string {
  return `${file.folderId ?? ''}\0${file.path}`
}

export function buildDisambiguatedDisplayNames(files: readonly ResolvedWorkspaceFile[]): Map<string, string> {
  const unique = new Map<string, ResolvedWorkspaceFile>()
  for (const file of files) {
    unique.set(resolvedFileIdentity(file), file)
  }
  const byBase = new Map<string, ResolvedWorkspaceFile[]>()
  for (const file of unique.values()) {
    const base = fileBasename(file.path)
    const list = byBase.get(base)
    if (list) list.push(file)
    else byBase.set(base, [file])
  }
  const out = new Map<string, string>()
  for (const [base, list] of byBase.entries()) {
    if (list.length === 1) {
      out.set(resolvedFileIdentity(list[0]), base)
      continue
    }
    const maxSegs = Math.max(...list.map(f => f.path.split('/').filter(Boolean).length))
    for (let take = 2; take <= maxSegs; take++) {
      const candidateByID = new Map<string, string>()
      const counts = new Map<string, number>()
      for (const file of list) {
        const segs = file.path.split('/').filter(Boolean)
        const suffix = segs.slice(-take).join('/')
        const id = resolvedFileIdentity(file)
        candidateByID.set(id, suffix)
        counts.set(suffix, (counts.get(suffix) ?? 0) + 1)
      }
      const allUnique = [...counts.values()].every(c => c === 1)
      if (allUnique || take === maxSegs) {
        for (const file of list) {
          const id = resolvedFileIdentity(file)
          const cand = candidateByID.get(id) ?? file.path
          out.set(id, counts.get(cand)! > 1 && file.folderId ? `${file.folderId}/${cand}` : cand)
        }
        break
      }
    }
  }
  return out
}

export function isPathLikeLabel(label: string, resolved: ResolvedWorkspaceFile): boolean {
  const trimmed = label.trim()
  if (!trimmed) return true
  const parsed = parseFileReference(trimmed)
  const core = parsed ? parsed.rawPath : trimmed
  const base = fileBasename(resolved.path)
  if (core === base || core === resolved.path) return true
  if (resolved.hostPath && core === resolved.hostPath) return true
  if (resolved.folderId && core === `${resolved.folderId}/${resolved.path}`) return true
  if (core.endsWith(`/${resolved.path}`) || core.endsWith(`/${base}`)) return true
  return false
}

function createFileIconNode(doc: Document, name: string): HTMLSpanElement {
  const desc = fileIconDescriptor(name, false)
  const icon = doc.createElement('span')
  icon.className = `k-ai-file-link__icon is-${desc.tone}`
  icon.setAttribute('aria-hidden', 'true')
  if (desc.kind === 'badge' && desc.glyph) {
    const glyph = doc.createElement('span')
    glyph.className = 'k-ai-file-link__glyph'
    glyph.textContent = desc.glyph
    icon.appendChild(glyph)
    return icon
  }
  const ns = 'http://www.w3.org/2000/svg'
  const svg = doc.createElementNS(ns, 'svg')
  svg.setAttribute('width', '12')
  svg.setAttribute('height', '12')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '2')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  if (desc.tone === 'git') {
    const els: Array<[string, Record<string, string>]> = [
      ['line', { x1: '6', y1: '3', x2: '6', y2: '15' }],
      ['circle', { cx: '18', cy: '6', r: '3' }],
      ['circle', { cx: '6', cy: '18', r: '3' }],
      ['path', { d: 'M18 9a9 9 0 0 1-9 9' }],
    ]
    for (const [tag, attrs] of els) {
      const el = doc.createElementNS(ns, tag)
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
      svg.appendChild(el)
    }
  } else if (desc.tone === 'docker') {
    const els: Array<[string, Record<string, string>]> = [
      ['path', { d: 'M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z' }],
      ['path', { d: 'm3.3 7 8.7 5 8.7-5' }],
      ['path', { d: 'M12 22V12' }],
    ]
    for (const [tag, attrs] of els) {
      const el = doc.createElementNS(ns, tag)
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
      svg.appendChild(el)
    }
  } else {
    const els: Array<[string, Record<string, string>]> = [
      ['path', { d: 'M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z' }],
      ['path', { d: 'M14 2v4a2 2 0 0 0 2 2h4' }],
    ]
    for (const [tag, attrs] of els) {
      const el = doc.createElementNS(ns, tag)
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
      svg.appendChild(el)
    }
  }
  icon.appendChild(svg)
  return icon
}

export function createFileLinkElement(
  doc: Document,
  resolved: ResolvedWorkspaceFile,
  opts: {
    labelText?: string
    displayName: string
    startLine?: number
    endLine?: number
  },
): HTMLAnchorElement {
  const link = doc.createElement('a')
  link.className = 'k-ai-file-link'
  link.href = '#'
  link.setAttribute('data-railgrid-file', resolved.path)
  if (resolved.folderId) link.setAttribute('data-railgrid-file-folder', resolved.folderId)
  if (opts.startLine !== undefined) link.setAttribute('data-railgrid-file-line', String(opts.startLine))
  if (opts.endLine !== undefined && opts.endLine !== opts.startLine) {
    link.setAttribute('data-railgrid-file-end-line', String(opts.endLine))
  }

  const loc = formatFileLineSuffix(opts.startLine, opts.endLine)
  const fullPath = resolved.hostPath || (resolved.folderId ? `${resolved.folderId}/${resolved.path}` : resolved.path)
  const tooltip = `${fullPath}${loc}`
  link.setAttribute('data-k-tip', tooltip)
  link.setAttribute('aria-label', `Open ${resolved.path}${loc} in code view`)

  const base = fileBasename(resolved.path)
  const trimmedLabel = opts.labelText?.trim() ?? ''
  const useCustomLabel = Boolean(trimmedLabel && !isPathLikeLabel(trimmedLabel, resolved))
  const text = useCustomLabel ? trimmedLabel : opts.displayName

  link.appendChild(createFileIconNode(doc, base))
  const labelSpan = doc.createElement('span')
  labelSpan.className = 'k-ai-file-link__label'
  labelSpan.textContent = text
  link.appendChild(labelSpan)

  if (loc && !useCustomLabel && !text.endsWith(loc)) {
    const locSpan = doc.createElement('span')
    locSpan.className = 'k-ai-file-link__loc'
    locSpan.textContent = loc
    link.appendChild(locSpan)
  }

  return link
}
