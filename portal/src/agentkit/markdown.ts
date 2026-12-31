// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Markdown for assistant output behind one sanitizer, with resource-citation
// resolution and copy controls on rendered code blocks.

import DOMPurify from 'dompurify'
import { Marked } from 'marked'
import { copyTextToClipboard } from '../portalkit/clipboard'
import {
  renderResourceCitations,
  stripForgedResourceCitationAttributes,
  type RenderedResourceCitations,
  type RenderResourceCitationsOptions,
} from './resourceCitations'
import {
  FILE_LINK_HASH_PREFIX,
  FILE_LINK_UNRESOLVED_SENTINEL,
  buildDisambiguatedDisplayNames,
  createFileLinkElement,
  isPlausibleCodespanFileRef,
  parseFileReference,
  resolvedFileIdentity,
  stripFileLinks,
  stripForgedFileLinkAttributes,
  type FileLinkIndex,
  type FileLinkTarget,
  type ResolvedWorkspaceFile,
} from './fileLinks'
import { sanitizeGalleryImageURL, stableMarkdownImageID } from '../portalkit/imageGallery'

export { stripFileLinks, type FileLinkIndex, type FileLinkTarget, type ResolvedWorkspaceFile }

const markdown = new Marked({ gfm: true, breaks: true })
const documentMarkdown = new Marked({ gfm: true, breaks: false })
const registeredPurifiers = new WeakSet<object>()

const FORGED_ENTITY_CLASSES = [
  'k-ai-entity',
  'k-ai-entity--file',
  'k-ai-entity--file-link',
  'k-ai-entity--pr',
  'k-ai-entity--issue',
  'k-ai-entity__icon',
  'k-ai-entity__lead',
  'k-ai-entity__dir',
  'k-ai-entity__name',
  'k-ai-entity__line',
  'k-ai-callout',
  'k-ai-callout--note',
  'k-ai-callout--tip',
  'k-ai-callout--important',
  'k-ai-callout--warning',
  'k-ai-callout--caution',
  'k-ai-callout__title',
  'k-ai-callout__icon',
  'k-ai-callout__label',
  'k-ai-callout__body',
  'k-ai-diff',
  'k-ai-diff-line',
  'k-ai-diff-line--add',
  'k-ai-diff-line--del',
  'k-ai-diff-line--hunk',
  'k-ai-diff-line--meta',
  'k-ai-diff-line--ctx',
  'k-ai-diff-sign',
  'k-ai-math',
  'k-ai-math--inline',
  'k-ai-math--block',
  'k-ai-math__fallback',
  'k-ai-mermaid',
  'k-ai-mermaid__header',
  'k-ai-mermaid__label',
  'k-ai-mermaid__status',
  'k-ai-mermaid__actions',
  'k-ai-mermaid__stage',
  'k-ai-mermaid__source',
  'k-ai-task-list',
  'k-ai-task-item',
  'k-ai-task-checkbox',
  'k-ai-code-header',
  'k-ai-code-lang',
  'k-ai-code-stats',
  'k-ai-code-stats__add',
  'k-ai-code-stats__del',
  'k-ai-table-scroll',
] as const

const FORGED_RICH_ATTRIBUTES = [
  'data-callout',
  'data-math-tex',
  'data-math-display',
  'data-math-rendered',
  'data-math-rendered-tex',
  'data-mermaid-state',
  'data-mermaid-label',
  'data-mermaid-view',
  'data-mermaid-rendered-theme',
  'data-mermaid-rendered-source',
  'data-mermaid-controls-wired',
  'data-code-lang',
  'data-diff-add',
  'data-diff-del',
] as const

const MATH_PLACEHOLDER_ATTR = 'data-railgrid-math'

interface MathTokenEntry {
  tex: string
  display: boolean
}

let activeMathCollector: { nonce: string; nextKey: number; entries: Map<string, MathTokenEntry> } | null = null
let activeMathRenderEntries: ReadonlyMap<string, MathTokenEntry> | null = null

function escapeMathHTML(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function recordMathEntry(tex: string, display: boolean): string {
  if (!activeMathCollector) return ''
  const key = `${activeMathCollector.nonce}-${activeMathCollector.nextKey++}`
  activeMathCollector.entries.set(key, { tex, display })
  return key
}

function findUnescapedDollar(src: string): number {
  let idx = src.indexOf('$')
  while (idx >= 0) {
    let slashes = 0
    for (let j = idx - 1; j >= 0 && src[j] === '\\'; j--) slashes++
    if (slashes % 2 === 0) return idx
    idx = src.indexOf('$', idx + 1)
  }
  return -1
}

function configureMathExtensions(instance: Marked): void {
  if (typeof instance.use !== 'function') return
  instance.use({
    extensions: [
      {
        name: 'mathBlock',
        level: 'block',
        start(src: string) {
          const match = /(?:^|\n)[ \t]*\$\$/.exec(src)
          return match ? match.index + match[0].indexOf('$$') : undefined
        },
        tokenizer(src: string) {
          if (!activeMathCollector || !src.startsWith('$$')) return undefined
          const multi = /^\$\$[ \t]*\r?\n([\s\S]+?)\r?\n[ \t]*\$\$(?:[ \t]*(?:\r?\n|$))/.exec(src)
          const single = !multi ? /^\$\$[ \t]*([^\r\n$]+?)[ \t]*\$\$(?:[ \t]*(?:\r?\n|$))/.exec(src) : null
          const match = multi ?? single
          if (!match) return undefined
          const tex = match[1].trim()
          if (!tex) return undefined
          return {
            type: 'mathBlock',
            raw: match[0],
            tex,
            key: recordMathEntry(tex, true),
          }
        },
        renderer(token) {
          const key = typeof token.key === 'string' ? token.key : ''
          const tex = escapeMathHTML(typeof token.tex === 'string' ? token.tex : '')
          if (!key) return `<p>${tex}</p>\n`
          return `<p><span ${MATH_PLACEHOLDER_ATTR}="${key}">${tex}</span></p>\n`
        },
      },
      {
        name: 'mathInline',
        level: 'inline',
        start(src: string) {
          const idx = findUnescapedDollar(src)
          return idx >= 0 ? idx : undefined
        },
        tokenizer(src: string, tokens) {
          if (!activeMathCollector || !src.startsWith('$')) return undefined
          if (src.startsWith('$$')) {
            let i = 2
            while (i < src.length - 1) {
              if (src[i] === '\\') {
                i += 2
                continue
              }
              if (src[i] === '\n' && src[i + 1] === '\n') return undefined
              if (src[i] === '$' && src[i + 1] === '$') {
                const tex = src.slice(2, i).trim()
                if (!tex) return undefined
                return {
                  type: 'mathInline',
                  raw: src.slice(0, i + 2),
                  tex,
                  display: true,
                  key: recordMathEntry(tex, true),
                }
              }
              i++
            }
            return undefined
          }
          // Currency- and shell-variable-safe single-$ inline math:
          // Opening '$' must not follow an identifier character or '$'.
          const prevToken = tokens.length > 0 ? tokens[tokens.length - 1] : undefined
          const prevRaw = prevToken && typeof prevToken.raw === 'string' ? prevToken.raw : ''
          const prevChar = prevRaw ? prevRaw[prevRaw.length - 1] : ''
          if (prevChar && /[A-Za-z0-9_$]/.test(prevChar)) return undefined
          // Opening '$' must not be followed by whitespace or '$'.
          if (src.length < 3 || /[ \t\r\n$]/.test(src[1])) return undefined
          let i = 1
          while (i < src.length) {
            const ch = src[i]
            if (ch === '\\' && i + 1 < src.length) {
              i += 2
              continue
            }
            if (ch === '`') return undefined
            if (ch === '\n' && src[i + 1] === '\n') return undefined
            if (ch === '$') {
              // Closing '$' must not be preceded by whitespace or followed by identifier chars, '$', or '{'.
              if (i === 1 || /[ \t\r\n]/.test(src[i - 1])) return undefined
              const next = src[i + 1]
              if (next && /[A-Za-z0-9_${]/.test(next)) return undefined
              const tex = src.slice(1, i)
              if (!tex.trim()) return undefined
              return {
                type: 'mathInline',
                raw: src.slice(0, i + 1),
                tex,
                display: false,
                key: recordMathEntry(tex, false),
              }
            }
            i++
          }
          return undefined
        },
        renderer(token) {
          const key = typeof token.key === 'string' ? token.key : ''
          const tex = escapeMathHTML(typeof token.tex === 'string' ? token.tex : '')
          if (!key) return tex
          return `<span ${MATH_PLACEHOLDER_ATTR}="${key}">${tex}</span>`
        },
      },
    ],
  })
}

configureMathExtensions(markdown)
configureMathExtensions(documentMarkdown)

function ensureSanitizerHook(): void {
  if (typeof DOMPurify?.addHook !== 'function') return
  if (registeredPurifiers.has(DOMPurify as object)) return
  registeredPurifiers.add(DOMPurify as object)
  DOMPurify.addHook('afterSanitizeAttributes', node => {
    // Only rendering may mark a link as a resolved citation, subagent link, file link, inline entity, rich markdown block, or attachment image, never the model.
    if (node instanceof Element) {
      stripForgedResourceCitationAttributes(node)
      stripForgedFileLinkAttributes(node)
      node.removeAttribute('data-railgrid-subagent')
      node.removeAttribute('data-railgrid-attachment')
      node.removeAttribute('data-railgrid-attachment-state')
      node.removeAttribute('data-railgrid-local-image')
      node.removeAttribute('data-file-kind')
      for (const attr of FORGED_RICH_ATTRIBUTES) node.removeAttribute(attr)
      if (node.hasAttribute(MATH_PLACEHOLDER_ATTR)) {
        const mathKey = node.getAttribute(MATH_PLACEHOLDER_ATTR) || ''
        if (node.tagName !== 'SPAN' || !activeMathRenderEntries?.has(mathKey)) {
          node.removeAttribute(MATH_PLACEHOLDER_ATTR)
        }
      }
      node.classList.remove('k-ai-subagent-link')
      node.classList.remove(...FORGED_ENTITY_CLASSES)
    }
    if (node instanceof HTMLAnchorElement && node.hasAttribute('href')) {
      const href = (node.getAttribute('href') || '').trim()
      if (href && !href.startsWith('#')) {
        node.setAttribute('target', '_blank')
        node.setAttribute('rel', 'noopener noreferrer')
      }
    }
  })
}

ensureSanitizerHook()

export function sanitizedMarkdown(source: string): string {
  return renderSanitizedHTML(source)
}

export function sanitizedDocumentMarkdown(source: string): string {
  const input = source || ''
  if (!input) return ''
  ensureSanitizerHook()
  const mathEntries = new Map<string, MathTokenEntry>()
  const renderNonce = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
  const mayHaveMath = input.includes('$')
  const prevCollector = activeMathCollector
  activeMathCollector = mayHaveMath ? { nonce: renderNonce, nextKey: 0, entries: mathEntries } : null
  let rawHTML = ''
  try {
    const parsed = documentMarkdown.parse(input)
    rawHTML = typeof parsed === 'string' ? parsed : ''
  } finally {
    activeMathCollector = prevCollector
  }
  const prevMathRenderEntries = activeMathRenderEntries
  activeMathRenderEntries = typeof DOMParser === 'function' && mathEntries.size > 0 ? mathEntries : null
  let sanitized: string
  try {
    sanitized = DOMPurify.sanitize(rawHTML, { USE_PROFILES: { html: true } })
  } finally {
    activeMathRenderEntries = prevMathRenderEntries
  }
  const hasMath = mathEntries.size > 0 || sanitized.includes(MATH_PLACEHOLDER_ATTR)
  const hasCallouts = sanitized.includes('<blockquote') && sanitized.includes('[!')
  const hasMermaid = sanitized.includes('language-mermaid')
  const hasPreCode = sanitized.includes('<pre') && sanitized.includes('<code')
  const hasTaskLists = sanitized.includes('<li') && sanitized.includes('checkbox')
  const hasTables = sanitized.includes('<table')
  if ((hasMath || hasCallouts || hasMermaid || hasPreCode || hasTaskLists || hasTables) && typeof DOMParser === 'function') {
    const doc = new DOMParser().parseFromString(`<body>${sanitized}</body>`, 'text/html')
    let changed = false
    if (hasMath) changed = decorateMathInDoc(doc, mathEntries) || changed
    if (hasCallouts) changed = decorateCalloutAlertsInDoc(doc) || changed
    if (hasMermaid) changed = decorateMermaidBlocksInDoc(doc) || changed
    if (hasPreCode) changed = decorateDiffCodeBlocksInDoc(doc) || changed
    if (hasTaskLists) changed = decorateTaskListsInDoc(doc) || changed
    if (hasTables) changed = wrapScrollableTablesInDoc(doc) || changed
    if (changed) return doc.body.innerHTML
  }
  return sanitized
}

// Copy controls are intentionally attached after sanitization rather than
// included in the model-controlled HTML. The data flag keeps repeated Vue
// updates idempotent while a response streams.
export function attachCodeCopy(root: ParentNode, selector = '.agents-body pre, .k-ai-markdown pre'): void {
  const pres = root instanceof Element && (root.matches('.agents-body') || root.matches('.k-ai-markdown'))
    ? root.querySelectorAll<HTMLPreElement>('pre')
    : root.querySelectorAll<HTMLPreElement>(selector)
  pres.forEach(pre => {
    if (pre.dataset.copyWired) return
    if (pre.classList.contains('k-ai-mermaid__source')) return
    pre.dataset.copyWired = '1'

    const button = document.createElement('button')
    button.type = 'button'
    button.className = 'agents-code-copy'
    button.textContent = 'Copy'
    button.setAttribute('aria-label', 'Copy code block')
    const text = pre.querySelector('code')?.textContent ?? pre.textContent ?? ''
    // Keep the action outside the scrolling <pre> so it remains reachable
    // while long code lines move horizontally underneath it.
    const frame = document.createElement('div')
    frame.className = 'agents-code-frame'
    pre.replaceWith(frame)
    const codeLang = pre.dataset.codeLang?.trim()
    let header: HTMLDivElement | null = null
    if (codeLang) {
      frame.classList.add('agents-code-frame--labeled')
      header = document.createElement('div')
      header.className = 'k-ai-code-header'
      const langSpan = document.createElement('span')
      langSpan.className = 'k-ai-code-lang'
      langSpan.textContent = codeLang
      header.appendChild(langSpan)
      if (pre.classList.contains('k-ai-diff')) {
        const adds = Number.parseInt(pre.dataset.diffAdd || '0', 10) || 0
        const dels = Number.parseInt(pre.dataset.diffDel || '0', 10) || 0
        if (adds > 0 || dels > 0) {
          const stats = document.createElement('span')
          stats.className = 'k-ai-code-stats'
          if (adds > 0) {
            const addEl = document.createElement('span')
            addEl.className = 'k-ai-code-stats__add'
            addEl.textContent = `+${adds}`
            stats.appendChild(addEl)
          }
          if (dels > 0) {
            const delEl = document.createElement('span')
            delEl.className = 'k-ai-code-stats__del'
            delEl.textContent = `-${dels}`
            stats.appendChild(delEl)
          }
          header.appendChild(stats)
        }
      }
      frame.appendChild(header)
    }
    frame.appendChild(pre)
    const feedback = document.createElement('span')
    feedback.className = 'agents-code-copy-feedback'
    feedback.setAttribute('role', 'status')
    feedback.setAttribute('aria-live', 'polite')
    let timer: ReturnType<typeof setTimeout> | undefined
    let attempt = 0
    button.addEventListener('click', async () => {
      const current = ++attempt
      clearTimeout(timer)
      button.textContent = 'Copy'
      feedback.textContent = ''
      try {
        const ok = await copyTextToClipboard(text)
        if (!ok) throw new Error('Clipboard unavailable')
        if (current !== attempt) return
        button.textContent = 'Copied'
        feedback.textContent = 'Copied'
        timer = setTimeout(() => { button.textContent = 'Copy'; feedback.textContent = '' }, 2000)
      } catch {
        if (current !== attempt) return
        feedback.textContent = 'Could not copy. Select the code to copy it.'
      }
    })
    pre.appendChild(feedback)
    if (header) header.appendChild(button)
    else frame.appendChild(button)
  })
}

// renderAssistantMarkdown renders an assistant reply.
export function renderAssistantMarkdown(source: string): string {
  return sanitizedMarkdown(source)
}

function createExpandIconSVG(): SVGSVGElement {
  const ns = 'http://www.w3.org/2000/svg'
  const svg = document.createElementNS(ns, 'svg')
  svg.setAttribute('width', '13')
  svg.setAttribute('height', '13')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '2')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')
  const paths: Array<[string, Record<string, string>]> = [
    ['polyline', { points: '15 3 21 3 21 9' }],
    ['polyline', { points: '9 21 3 21 3 15' }],
    ['line', { x1: '21', y1: '3', x2: '14', y2: '10' }],
    ['line', { x1: '3', y1: '21', x2: '10', y2: '14' }],
  ]
  for (const [tag, attrs] of paths) {
    const el = document.createElementNS(ns, tag)
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
    svg.appendChild(el)
  }
  return svg
}

export const MARKDOWN_GALLERY_IMAGE_SELECTOR = '.agents-body:not(.agents-trace-commentary):not(.agents-trace-reasoning) img, .k-ai-markdown img'

function markdownImageScopeKey(img: HTMLImageElement): string {
  const msgEl = img.closest<HTMLElement>('[data-message-id]')
  if (msgEl?.dataset.messageId) return msgEl.dataset.messageId
  const turnEl = img.closest<HTMLElement>('.k-ai-conversation-turn[id]')
  return turnEl?.id || ''
}

// Enhance rendered assistant markdown images with gallery hooks and a subtle
// hover expand trigger. Excludes trace commentary, reasoning blocks, linked images,
// and unsafe URLs so zero nested interactive controls are created.
export function attachMarkdownImages(
  root: ParentNode,
  selector = MARKDOWN_GALLERY_IMAGE_SELECTOR,
): void {
  const imgs = root.querySelectorAll<HTMLImageElement>(selector)
  const occurrences = new Map<string, number>()
  imgs.forEach((img) => {
    if (img.closest('.agents-trace-commentary, .agents-trace-reasoning')) return
    if (img.closest('a[href]')) return
    if (img.dataset.railgridAttachment && img.dataset.railgridAttachmentState !== 'ready') return
    const rawSrc = img.getAttribute('src') || ''
    const sanitizedSrc = sanitizeGalleryImageURL(rawSrc)
    if (!sanitizedSrc) return

    const idSource = img.dataset.railgridAttachment
      ? `${ATTACHMENT_IMAGE_PREFIX}${img.dataset.railgridAttachment}`
      : sanitizedSrc
    const scopeKey = markdownImageScopeKey(img)
    const occKey = `${scopeKey}\0${idSource}`
    const occurrence = occurrences.get(occKey) ?? 0
    occurrences.set(occKey, occurrence + 1)

    if (img.dataset.galleryWired) return
    if (img.closest('.k-ai-markdown-image-frame')) return

    img.dataset.galleryWired = '1'
    img.dataset.kGalleryImage = 'assistant'
    if (!img.dataset.kGalleryId) {
      img.dataset.kGalleryId = stableMarkdownImageID(scopeKey, idSource, occurrence)
    }

    const frame = document.createElement('span')
    frame.className = 'k-ai-markdown-image-frame'
    const label = (img.alt || 'Image').trim()
    frame.title = `${label} · Click to view`

    const expand = document.createElement('button')
    expand.type = 'button'
    expand.className = 'k-ai-image-expand'
    expand.setAttribute('aria-label', `Open ${label} in image viewer`)
    expand.title = 'Expand image'
    expand.appendChild(createExpandIconSVG())

    const markError = () => {
      frame.dataset.galleryState = 'error'
      frame.title = `${label} (image unavailable)`
      expand.disabled = true
    }
    const markLoaded = () => {
      if (frame.dataset.galleryState === 'error') delete frame.dataset.galleryState
      frame.title = `${label} · Click to view`
      expand.disabled = false
    }
    img.addEventListener('error', markError)
    img.addEventListener('load', markLoaded)
    if (img.complete && img.naturalWidth === 0) {
      markError()
    }

    img.replaceWith(frame)
    frame.appendChild(img)
    frame.appendChild(expand)
  })
}

const SUBAGENT_LINK_PREFIX = '#subagent='
const CONVERSATION_LINK_PREFIX = 'conversation://'
export const ATTACHMENT_IMAGE_PREFIX = 'railgrid-attachment://'
const ATTACHMENT_IMAGE_HASH_PREFIX = '#railgrid-attachment='
const LOCAL_IMAGE_HASH_SENTINEL = '#railgrid-local-image'
const ASSISTANT_ATTACHMENT_ID_RE = /^out-[A-Za-z0-9][A-Za-z0-9._-]{0,123}$/
const HOST_LOCAL_PATH_RE = /^(?:file:\/\/|[A-Za-z]:[\\/]|\/(?:home|Users|tmp|var\/folders|private\/var|root|mnt|Volumes)\/)/i

export function isValidAssistantAttachmentID(id: string): boolean {
  return ASSISTANT_ATTACHMENT_ID_RE.test(id)
}

export function isHostLocalImagePath(href: string): boolean {
  return HOST_LOCAL_PATH_RE.test(href.trim())
}

interface ResolvedFileTokenEntry {
  resolved: ResolvedWorkspaceFile
  startLine?: number
  endLine?: number
}

function rewriteConversationLinks(
  source: string,
  subagentTargets?: ReadonlyMap<string, string>,
  fileLinks?: FileLinkIndex,
): { html: string; fileEntries: Map<string, ResolvedFileTokenEntry>; mathEntries: Map<string, MathTokenEntry> } {
  const fileEntries = new Map<string, ResolvedFileTokenEntry>()
  const mathEntries = new Map<string, MathTokenEntry>()
  if (!source) return { html: '', fileEntries, mathEntries }
  const renderNonce = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
  const mayHaveMath = source.includes('$')
  const prevCollector = activeMathCollector
  activeMathCollector = mayHaveMath ? { nonce: renderNonce, nextKey: 0, entries: mathEntries } : null
  try {
    const tokens = markdown.lexer(source)
    const mayHaveSubagents = source.includes(CONVERSATION_LINK_PREFIX)
    const mayHaveFileLinks = Boolean(fileLinks) || source.includes('file://') || source.includes(FILE_LINK_HASH_PREFIX)
    const mayHaveImages = source.includes('![') || source.includes(ATTACHMENT_IMAGE_PREFIX)
    if (mayHaveSubagents || mayHaveFileLinks || mayHaveImages) {
      let nextFileKey = 0
      markdown.walkTokens(tokens, token => {
        if (token.type === 'image' && typeof token.href === 'string') {
          const href = token.href.trim()
          if (href.startsWith(ATTACHMENT_IMAGE_PREFIX)) {
            const rawID = href.slice(ATTACHMENT_IMAGE_PREFIX.length)
            let id = rawID
            try {
              id = decodeURIComponent(rawID)
            } catch {
              id = ''
            }
            token.href = isValidAssistantAttachmentID(id)
              ? `${ATTACHMENT_IMAGE_HASH_PREFIX}${encodeURIComponent(id)}`
              : ''
            return
          }
          if (isHostLocalImagePath(href)) {
            token.href = LOCAL_IMAGE_HASH_SENTINEL
          }
          return
        }
        if (token.type !== 'link' || typeof token.href !== 'string') return
        if (token.href.startsWith(FILE_LINK_HASH_PREFIX)) {
          token.href = FILE_LINK_UNRESOLVED_SENTINEL
          return
        }
        if (mayHaveSubagents && token.href.startsWith(CONVERSATION_LINK_PREFIX)) {
          const rawRef = token.href.slice(CONVERSATION_LINK_PREFIX.length)
          let target = subagentTargets?.get(rawRef)
          if (!target && rawRef) {
            try {
              target = subagentTargets?.get(decodeURIComponent(rawRef))
            } catch {
              target = undefined
            }
          }
          token.href = target ? `${SUBAGENT_LINK_PREFIX}${encodeURIComponent(target)}` : SUBAGENT_LINK_PREFIX
          return
        }
        if (mayHaveFileLinks) {
          const parsed = parseFileReference(token.href, { decodePercent: true })
          if (parsed) {
            const resolved = fileLinks?.resolve(parsed.rawPath) ?? null
            if (resolved) {
              const key = `${renderNonce}-${nextFileKey++}`
              fileEntries.set(key, {
                resolved,
                ...(parsed.startLine !== undefined ? { startLine: parsed.startLine } : {}),
                ...(parsed.endLine !== undefined ? { endLine: parsed.endLine } : {}),
              })
              token.href = `${FILE_LINK_HASH_PREFIX}${key}`
              return
            }
            if (parsed.isFileURL) {
              token.href = FILE_LINK_UNRESOLVED_SENTINEL
              return
            }
          }
        }
      })
    }
    return { html: markdown.parser(tokens), fileEntries, mathEntries }
  } finally {
    activeMathCollector = prevCollector
  }
}

export type InlineFileKind = 'vue' | 'ts' | 'js' | 'css' | 'go' | 'py' | 'data' | 'doc' | 'code'

export interface ParsedFileEntity {
  dir: string
  name: string
  line: string
  kind: InlineFileKind
}

const SPECIAL_FILE_KIND: Readonly<Record<string, InlineFileKind>> = {
  'go.mod': 'go',
  'go.sum': 'go',
  'go.work': 'go',
  Dockerfile: 'code',
  Makefile: 'code',
  Jenkinsfile: 'code',
  Procfile: 'code',
  Justfile: 'code',
  Brewfile: 'code',
}

const DOCKERFILE_VARIANT_RE = /^Dockerfile\.[A-Za-z0-9_-]+$/

const FILE_EXT_KIND: Readonly<Record<string, InlineFileKind>> = {
  vue: 'vue',
  ts: 'ts',
  tsx: 'ts',
  mts: 'ts',
  cts: 'ts',
  js: 'js',
  jsx: 'js',
  mjs: 'js',
  cjs: 'js',
  css: 'css',
  scss: 'css',
  sass: 'css',
  less: 'css',
  go: 'go',
  py: 'py',
  pyi: 'py',
  json: 'data',
  jsonc: 'data',
  yaml: 'data',
  yml: 'data',
  toml: 'data',
  sql: 'data',
  xml: 'data',
  svg: 'data',
  graphql: 'data',
  gql: 'data',
  proto: 'data',
  prisma: 'data',
  md: 'doc',
  mdx: 'doc',
  html: 'doc',
  htm: 'doc',
  rs: 'code',
  rb: 'code',
  java: 'code',
  kt: 'code',
  kts: 'code',
  swift: 'code',
  cpp: 'code',
  hpp: 'code',
  cc: 'code',
  hh: 'code',
  sh: 'code',
  bash: 'code',
  zsh: 'code',
  tf: 'code',
  tfvars: 'code',
  hcl: 'code',
  dockerfile: 'code',
}

const FILE_LINE_SUFFIX_RE = /(?::\d+(?::\d+|[-–]\d+)?|#L\d+(?:-L?\d+)?)$/
const FILE_DIR_SEGMENT_RE = /^[A-Za-z0-9_.@~-]+$/
const FILE_NAME_EXT_RE = /^[A-Za-z0-9_][A-Za-z0-9._-]*\.([A-Za-z0-9]+)$/
const BARE_CAPITALIZED_JS_NAME_RE = /^[A-Z][A-Za-z0-9]*\.js$/
const BARE_JS_PRODUCT_NAMES = new Set([
  'node.js',
  'vue.js',
  'next.js',
  'nuxt.js',
  'react.js',
  'preact.js',
  'solid.js',
  'svelte.js',
  'angular.js',
  'ember.js',
  'alpine.js',
  'express.js',
  'nest.js',
  'remix.js',
  'astro.js',
  'three.js',
  'chart.js',
  'd3.js',
  'p5.js',
  'pdf.js',
  'day.js',
  'moment.js',
  'highlight.js',
  'prism.js',
  'mermaid.js',
  'reveal.js',
  'leaflet.js',
  'video.js',
  'xterm.js',
  'popper.js',
  'electron.js',
])
const DISALLOWED_FILE_CHARS_RE = /[\s<>()[\]{}*?"'`=;,]|(:\/\/)/
const GITHUB_ENTITY_URL_RE = /^https:\/\/github\.com\/[^/\s]+\/[^/\s]+\/(pull|issues)\/\d+(?:[/?#].*)?$/

export function parseInlineFileEntity(raw: string): ParsedFileEntity | null {
  if (!raw || raw !== raw.trim() || raw.length < 3 || raw.length > 200) return null
  if (DISALLOWED_FILE_CHARS_RE.test(raw)) return null

  const lineMatch = FILE_LINE_SUFFIX_RE.exec(raw)
  const line = lineMatch ? lineMatch[0] : ''
  const pathPart = line ? raw.slice(0, raw.length - line.length) : raw
  if (!pathPart || pathPart.includes(':') || pathPart.includes('#')) return null
  if (pathPart.startsWith('/:') || pathPart.includes('//')) return null

  const slashIdx = pathPart.lastIndexOf('/')
  const dir = slashIdx >= 0 ? pathPart.slice(0, slashIdx + 1) : ''
  const name = slashIdx >= 0 ? pathPart.slice(slashIdx + 1) : pathPart
  if (!name) return null

  if (dir) {
    const dirSegments = dir.slice(0, -1).split('/')
    for (const seg of dirSegments) {
      if (seg === '') continue
      if (seg === '..' || !FILE_DIR_SEGMENT_RE.test(seg)) return null
    }
  }

  const specialKind = SPECIAL_FILE_KIND[name]
  if (specialKind) {
    return { dir, name, line, kind: specialKind }
  }
  if (DOCKERFILE_VARIANT_RE.test(name)) {
    return { dir, name, line, kind: 'code' }
  }

  const extMatch = FILE_NAME_EXT_RE.exec(name)
  if (!extMatch) return null
  const ext = extMatch[1].toLowerCase()
  if ((ext === 'c' || ext === 'h') && dir !== '') {
    return { dir, name, line, kind: 'code' }
  }
  if (dir === '' && line === '' && ext === 'js') {
    if (BARE_CAPITALIZED_JS_NAME_RE.test(name) || BARE_JS_PRODUCT_NAMES.has(name.toLowerCase())) {
      return null
    }
  }
  const kind = FILE_EXT_KIND[ext]
  if (!kind) return null
  return { dir, name, line, kind }
}

export function classifyGitHubEntityURL(href: string): 'pr' | 'issue' | null {
  const match = GITHUB_ENTITY_URL_RE.exec(href)
  if (!match) return null
  return match[1] === 'pull' ? 'pr' : 'issue'
}

function appendSVGEl(
  doc: Document,
  parent: SVGElement,
  tag: string,
  attrs: Record<string, string>,
): void {
  const el = doc.createElementNS('http://www.w3.org/2000/svg', tag)
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v)
  parent.appendChild(el)
}

function createEntityIconSVG(doc: Document, kind: InlineFileKind | 'pr' | 'issue'): SVGSVGElement {
  const svg = doc.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('width', '13')
  svg.setAttribute('height', '13')
  svg.setAttribute('viewBox', '0 0 16 16')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('aria-hidden', 'true')

  switch (kind) {
    case 'vue':
      appendSVGEl(doc, svg, 'path', { d: 'M1.5 3h3L8 9.2 11.5 3h3L8 14 1.5 3z', fill: 'currentColor' })
      appendSVGEl(doc, svg, 'path', { d: 'M4.5 3h2.1L8 5.6 9.4 3h2.1L8 9.2 4.5 3z', fill: '#14152a', opacity: '0.42' })
      break
    case 'ts':
      appendSVGEl(doc, svg, 'rect', { x: '1', y: '1', width: '14', height: '14', rx: '2.5', fill: 'currentColor', 'fill-opacity': '0.16', stroke: 'currentColor', 'stroke-opacity': '0.55', 'stroke-width': '1' })
      appendSVGEl(doc, svg, 'path', { d: 'M3.4 5.8h4.2M5.5 5.8v5.1', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linecap': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M12.3 6.5c-.3-.5-.9-.8-1.55-.8-.95 0-1.55.5-1.55 1.25 0 .7.45 1.05 1.55 1.3 1.05.25 1.65.58 1.65 1.38 0 .82-.72 1.32-1.72 1.32-.75 0-1.35-.28-1.7-.82', stroke: 'currentColor', 'stroke-width': '1.3', 'stroke-linecap': 'round' })
      break
    case 'js':
      appendSVGEl(doc, svg, 'rect', { x: '1', y: '1', width: '14', height: '14', rx: '2.5', fill: 'currentColor', 'fill-opacity': '0.16', stroke: 'currentColor', 'stroke-opacity': '0.55', 'stroke-width': '1' })
      appendSVGEl(doc, svg, 'path', { d: 'M6.4 5.8v3.7c0 .9-.5 1.4-1.35 1.4-.55 0-1-.22-1.25-.62', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linecap': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M12.3 6.5c-.3-.5-.9-.8-1.55-.8-.95 0-1.55.5-1.55 1.25 0 .7.45 1.05 1.55 1.3 1.05.25 1.65.58 1.65 1.38 0 .82-.72 1.32-1.72 1.32-.75 0-1.35-.28-1.7-.82', stroke: 'currentColor', 'stroke-width': '1.3', 'stroke-linecap': 'round' })
      break
    case 'css':
      appendSVGEl(doc, svg, 'path', { d: 'M6 3C4.8 3 4.3 3.7 4.3 4.8v1.7c0 .8-.4 1.3-1.2 1.5.8.2 1.2.7 1.2 1.5v1.7c0 1.1.5 1.8 1.7 1.8M10 3c1.2 0 1.7.7 1.7 1.8v1.7c0 .8.4 1.3 1.2 1.5-.8.2-1.2.7-1.2 1.5v1.7c0 1.1-.5 1.8-1.7 1.8', stroke: 'currentColor', 'stroke-width': '1.45', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' })
      break
    case 'data':
      appendSVGEl(doc, svg, 'path', { d: 'M3.5 4.2C3.5 3.1 5.5 2.2 8 2.2s4.5.9 4.5 2v7.6c0 1.1-2 2-4.5 2s-4.5-.9-4.5-2V4.2z', stroke: 'currentColor', 'stroke-width': '1.3' })
      appendSVGEl(doc, svg, 'path', { d: 'M3.5 4.2c0 1.1 2 2 4.5 2s4.5-.9 4.5-2M3.5 8c0 1.1 2 2 4.5 2s4.5-.9 4.5-2', stroke: 'currentColor', 'stroke-width': '1.3' })
      break
    case 'doc':
      appendSVGEl(doc, svg, 'path', { d: 'M4 2.2h5.2L12.5 5.5v8.3a1 1 0 01-1 1H4a1 1 0 01-1-1V3.2a1 1 0 011-1z', stroke: 'currentColor', 'stroke-width': '1.3', 'stroke-linejoin': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M5.5 8h4.5M5.5 10.8h4.5', stroke: 'currentColor', 'stroke-width': '1.3', 'stroke-linecap': 'round' })
      break
    case 'pr':
      appendSVGEl(doc, svg, 'circle', { cx: '4.5', cy: '3.8', r: '1.8', stroke: 'currentColor', 'stroke-width': '1.4' })
      appendSVGEl(doc, svg, 'circle', { cx: '4.5', cy: '12.2', r: '1.8', stroke: 'currentColor', 'stroke-width': '1.4' })
      appendSVGEl(doc, svg, 'circle', { cx: '11.8', cy: '12.2', r: '1.8', stroke: 'currentColor', 'stroke-width': '1.4' })
      appendSVGEl(doc, svg, 'path', { d: 'M4.5 5.6v4.8M8.2 3.8h1.8c1 0 1.8.8 1.8 1.8v4.8', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M9.4 2.4L7.9 3.8l1.5 1.4', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' })
      break
    case 'issue':
      appendSVGEl(doc, svg, 'circle', { cx: '8', cy: '8', r: '5.5', stroke: 'currentColor', 'stroke-width': '1.4' })
      appendSVGEl(doc, svg, 'circle', { cx: '8', cy: '8', r: '1.5', fill: 'currentColor' })
      break
    case 'go':
    case 'py':
    case 'code':
    default:
      appendSVGEl(doc, svg, 'path', { d: 'M5.5 4.5L2.2 8l3.3 3.5M10.5 4.5L13.8 8l-3.3 3.5M9 3.2L7 12.8', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' })
      break
  }

  return svg
}

function createEntityIconSpan(doc: Document, kind: InlineFileKind | 'pr' | 'issue'): HTMLSpanElement {
  const icon = doc.createElement('span')
  icon.className = 'k-ai-entity__icon'
  icon.setAttribute('aria-hidden', 'true')
  icon.appendChild(createEntityIconSVG(doc, kind))
  return icon
}

function fillStructuredFileParts(
  doc: Document,
  target: Element,
  parsed: ParsedFileEntity,
  leadingWs = '',
  trailingWs = '',
): void {
  if (leadingWs) target.appendChild(doc.createTextNode(leadingWs))
  if (parsed.dir) {
    const dirSpan = doc.createElement('span')
    dirSpan.className = 'k-ai-entity__dir'
    dirSpan.textContent = parsed.dir
    target.appendChild(dirSpan)
  }
  const nameSpan = doc.createElement('span')
  nameSpan.className = 'k-ai-entity__name'
  nameSpan.textContent = parsed.name
  target.appendChild(nameSpan)
  if (parsed.line) {
    const lineSpan = doc.createElement('span')
    lineSpan.className = 'k-ai-entity__line'
    lineSpan.textContent = parsed.line
    target.appendChild(lineSpan)
  }
  if (trailingWs) target.appendChild(doc.createTextNode(trailingWs))
}

function prependGluedEntityIcon(doc: Document, anchor: HTMLAnchorElement, kind: 'pr' | 'issue'): void {
  const icon = createEntityIconSpan(doc, kind)
  const lead = doc.createElement('span')
  lead.className = 'k-ai-entity__lead'
  lead.appendChild(icon)

  const first = anchor.firstChild
  if (first && first.nodeType === 3) {
    const text = first.nodeValue ?? ''
    const match = /^(\s*\S+)([\s\S]*)$/.exec(text)
    if (match) {
      lead.appendChild(doc.createTextNode(match[1]))
      if (match[2]) {
        first.nodeValue = match[2]
        anchor.insertBefore(lead, first)
      } else {
        anchor.replaceChild(lead, first)
      }
      return
    }
  } else if (first && first.nodeType === 1 && !/\s/.test(first.textContent ?? '')) {
    anchor.insertBefore(lead, first)
    lead.appendChild(first)
    return
  }

  anchor.insertBefore(lead, anchor.firstChild)
}

function isPlainOrSingleCodeAnchor(anchor: HTMLAnchorElement): boolean {
  if (anchor.children.length === 0) return true
  if (anchor.children.length !== 1 || anchor.firstElementChild?.tagName !== 'CODE') return false
  const codeEl = anchor.firstElementChild
  return Array.from(anchor.childNodes).every(node => node === codeEl || (node.nodeType === 3 && !(node.textContent ?? '').trim()))
}

function decorateSubagentLinksInDoc(doc: Document, subagentTargets?: ReadonlyMap<string, string>): boolean {
  const allowedTargets = new Set(subagentTargets ? subagentTargets.values() : [])
  let changed = false
  for (const anchor of Array.from(doc.body.querySelectorAll<HTMLAnchorElement>('a[href]'))) {
    const href = anchor.getAttribute('href') || ''
    if (!href.startsWith(SUBAGENT_LINK_PREFIX)) continue
    let decoded = ''
    try {
      decoded = decodeURIComponent(href.slice(SUBAGENT_LINK_PREFIX.length))
    } catch {
      decoded = ''
    }
    if (!decoded || !allowedTargets.has(decoded)) {
      anchor.replaceWith(doc.createTextNode(anchor.textContent ?? ''))
      changed = true
      continue
    }
    anchor.setAttribute('data-railgrid-subagent', decoded)
    anchor.classList.add('k-ai-subagent-link')
    anchor.removeAttribute('target')
    anchor.removeAttribute('rel')
    changed = true
  }
  return changed
}

function decorateFileLinksInDoc(
  doc: Document,
  fileEntries: ReadonlyMap<string, ResolvedFileTokenEntry>,
  fileLinks?: FileLinkIndex,
): boolean {
  const hasFileAnchors = doc.body.innerHTML.includes(FILE_LINK_HASH_PREFIX)
  const hasCodespans = Boolean(fileLinks)
  if (!hasFileAnchors && !hasCodespans) return false

  type PendingReplacement = {
    node: Element
    resolved: ResolvedWorkspaceFile
    labelText: string
    startLine?: number
    endLine?: number
  }
  const unresolvedAnchors: HTMLAnchorElement[] = []
  const replacements: PendingReplacement[] = []

  if (hasFileAnchors) {
    for (const anchor of Array.from(doc.body.querySelectorAll<HTMLAnchorElement>('a[href]'))) {
      const href = anchor.getAttribute('href') || ''
      if (!href.startsWith(FILE_LINK_HASH_PREFIX)) continue
      if (href === FILE_LINK_UNRESOLVED_SENTINEL) {
        unresolvedAnchors.push(anchor)
        continue
      }
      const key = href.slice(FILE_LINK_HASH_PREFIX.length)
      const entry = fileEntries.get(key)
      if (!entry) {
        unresolvedAnchors.push(anchor)
        continue
      }
      replacements.push({
        node: anchor,
        resolved: entry.resolved,
        labelText: anchor.textContent ?? '',
        startLine: entry.startLine,
        endLine: entry.endLine,
      })
    }
  }

  if (hasCodespans && fileLinks) {
    for (const code of Array.from(doc.body.querySelectorAll('code'))) {
      if (code.closest('pre, a, .k-ai-math, .k-ai-mermaid')) continue
      if (code.children.length > 0) continue
      const text = code.textContent ?? ''
      if (!isPlausibleCodespanFileRef(text)) continue
      const parsed = parseFileReference(text)
      if (!parsed) continue
      const resolved = fileLinks.resolve(parsed.rawPath)
      if (!resolved) continue
      replacements.push({
        node: code,
        resolved,
        labelText: text,
        startLine: parsed.startLine,
        endLine: parsed.endLine,
      })
    }
  }

  if (!unresolvedAnchors.length && !replacements.length) return false

  const displayNames = buildDisambiguatedDisplayNames(replacements.map(r => r.resolved))
  for (const anchor of unresolvedAnchors) {
    anchor.replaceWith(...Array.from(anchor.childNodes))
  }
  for (const item of replacements) {
    const displayName = displayNames.get(resolvedFileIdentity(item.resolved)) ?? item.resolved.path
    item.node.replaceWith(createFileLinkElement(doc, item.resolved, {
      labelText: item.labelText,
      displayName,
      startLine: item.startLine,
      endLine: item.endLine,
    }))
  }
  return true
}

function decorateInlineEntitiesInDoc(doc: Document): boolean {
  let changed = false

  for (const code of Array.from(doc.body.querySelectorAll('code'))) {
    if (code.closest('pre, a, .k-ai-math, .k-ai-mermaid') || code.children.length > 0) continue
    const parsed = parseInlineFileEntity(code.textContent ?? '')
    if (!parsed) continue
    code.classList.add('k-ai-entity', 'k-ai-entity--file')
    code.setAttribute('data-file-kind', parsed.kind)
    code.textContent = ''
    code.appendChild(createEntityIconSpan(doc, parsed.kind))
    fillStructuredFileParts(doc, code, parsed)
    changed = true
  }

  for (const anchor of Array.from(doc.body.querySelectorAll<HTMLAnchorElement>('a[href]'))) {
    const href = anchor.getAttribute('href') || ''
    if (href.startsWith('#')) continue
    if (anchor.hasAttribute('data-railgrid-subagent') || anchor.hasAttribute('data-railgrid-citation') || anchor.hasAttribute('data-railgrid-file')) continue
    if (anchor.querySelector('img, svg')) continue

    const ghKind = classifyGitHubEntityURL(href)
    if (ghKind && (anchor.textContent ?? '').trim()) {
      anchor.classList.add('k-ai-entity', `k-ai-entity--${ghKind}`)
      prependGluedEntityIcon(doc, anchor, ghKind)
      changed = true
      continue
    }

    if (isPlainOrSingleCodeAnchor(anchor)) {
      const codeChild = anchor.children.length === 1 && anchor.firstElementChild?.tagName === 'CODE'
        ? anchor.firstElementChild
        : null
      const sourceText = codeChild ? (codeChild.textContent ?? '') : (anchor.textContent ?? '')
      const wsMatch = /^(\s*)([\s\S]*?)(\s*)$/.exec(sourceText)
      const leadingWs = wsMatch ? wsMatch[1] : ''
      const trimmedText = wsMatch ? wsMatch[2] : sourceText.trim()
      const trailingWs = wsMatch ? wsMatch[3] : ''
      const parsed = parseInlineFileEntity(trimmedText)
      if (!parsed) continue
      anchor.classList.add('k-ai-entity', 'k-ai-entity--file-link')
      anchor.setAttribute('data-file-kind', parsed.kind)
      if (codeChild) {
        codeChild.textContent = ''
        fillStructuredFileParts(doc, codeChild, parsed, leadingWs, trailingWs)
        anchor.insertBefore(createEntityIconSpan(doc, parsed.kind), codeChild)
      } else {
        anchor.textContent = ''
        if (leadingWs) anchor.appendChild(doc.createTextNode(leadingWs))
        anchor.appendChild(createEntityIconSpan(doc, parsed.kind))
        fillStructuredFileParts(doc, anchor, parsed, '', trailingWs)
      }
      changed = true
    }
  }

  return changed
}

type CalloutKind = 'note' | 'tip' | 'important' | 'warning' | 'caution'

const CALLOUT_LABELS: Readonly<Record<CalloutKind, string>> = {
  note: 'Note',
  tip: 'Tip',
  important: 'Important',
  warning: 'Warning',
  caution: 'Caution',
}

function createCalloutIconSVG(doc: Document, kind: CalloutKind): SVGSVGElement {
  const svg = doc.createElementNS('http://www.w3.org/2000/svg', 'svg')
  svg.setAttribute('width', '14')
  svg.setAttribute('height', '14')
  svg.setAttribute('viewBox', '0 0 16 16')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('aria-hidden', 'true')
  switch (kind) {
    case 'note':
      appendSVGEl(doc, svg, 'circle', { cx: '8', cy: '8', r: '6', stroke: 'currentColor', 'stroke-width': '1.4' })
      appendSVGEl(doc, svg, 'path', { d: 'M8 7.2v3.6M8 4.9h.01', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round' })
      break
    case 'tip':
      appendSVGEl(doc, svg, 'path', { d: 'M8 1.8a4.2 4.2 0 00-2.6 7.5c.45.36.7.87.7 1.45v.25h3.8v-.25c0-.58.25-1.09.7-1.45A4.2 4.2 0 008 1.8z', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linejoin': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M6.3 13.4h3.4', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linecap': 'round' })
      break
    case 'important':
      appendSVGEl(doc, svg, 'path', { d: 'M2.6 3.6A1.6 1.6 0 014.2 2h7.6a1.6 1.6 0 011.6 1.6v6.2a1.6 1.6 0 01-1.6 1.6H7.2l-3.1 2.4v-2.4H4.2a1.6 1.6 0 01-1.6-1.6V3.6z', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linejoin': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M8 4.6v3.1M8 9.6h.01', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round' })
      break
    case 'warning':
      appendSVGEl(doc, svg, 'path', { d: 'M7.15 2.4a1 1 0 011.7 0l5.3 9.4A1 1 0 0113.3 13.3H2.7a1 1 0 01-.85-1.5l5.3-9.4z', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linejoin': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M8 6.1v3.1M8 11.1h.01', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round' })
      break
    case 'caution':
      appendSVGEl(doc, svg, 'path', { d: 'M5.6 1.8h4.8l3.8 3.8v4.8l-3.8 3.8H5.6l-3.8-3.8V5.6l3.8-3.8z', stroke: 'currentColor', 'stroke-width': '1.35', 'stroke-linejoin': 'round' })
      appendSVGEl(doc, svg, 'path', { d: 'M8 5v3.4M8 10.6h.01', stroke: 'currentColor', 'stroke-width': '1.4', 'stroke-linecap': 'round' })
      break
  }
  return svg
}

function decorateMathInDoc(
  doc: Document,
  mathEntries: ReadonlyMap<string, MathTokenEntry>,
): boolean {
  let changed = false
  for (const placeholder of Array.from(doc.body.querySelectorAll(`[${MATH_PLACEHOLDER_ATTR}]`))) {
    const key = placeholder.getAttribute(MATH_PLACEHOLDER_ATTR) || ''
    const entry = placeholder.tagName === 'SPAN' ? mathEntries.get(key) : undefined
    if (!entry) {
      placeholder.removeAttribute(MATH_PLACEHOLDER_ATTR)
      changed = true
      continue
    }
    const inAnchor = Boolean(placeholder.closest('a'))
    const isBlock = entry.display && !inAnchor
    const wrapper = doc.createElement(isBlock ? 'div' : 'span')
    wrapper.className = isBlock ? 'k-ai-math k-ai-math--block' : 'k-ai-math k-ai-math--inline'
    wrapper.setAttribute('data-math-tex', entry.tex)
    wrapper.setAttribute('data-math-display', isBlock ? '1' : '0')
    const fallback = doc.createElement('code')
    fallback.className = 'k-ai-math__fallback'
    fallback.textContent = entry.tex
    wrapper.appendChild(fallback)
    const parent = placeholder.parentElement
    if (
      isBlock
      && parent
      && (parent.tagName === 'P' || parent.tagName === 'DIV')
      && Array.from(parent.childNodes).every(n => n === placeholder || (n.nodeType === 3 && !(n.nodeValue ?? '').trim()))
    ) {
      parent.replaceWith(wrapper)
    } else {
      placeholder.replaceWith(wrapper)
    }
    changed = true
  }
  return changed
}

const CALLOUT_MARKER_RE = /^[ \t]*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*$/i
const CALLOUT_INLINE_NEWLINE_RE = /^[ \t]*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*\r?\n/i

function decorateCalloutAlertsInDoc(doc: Document): boolean {
  let changed = false
  for (const bq of Array.from(doc.body.querySelectorAll('blockquote'))) {
    const firstEl = bq.firstElementChild
    if (!firstEl || firstEl.tagName !== 'P') continue
    const firstChild = firstEl.firstChild
    if (!firstChild || firstChild.nodeType !== 3) continue
    const rawText = firstChild.nodeValue ?? ''
    const nextNode = firstEl.childNodes[1] ?? null

    let kind: CalloutKind | null = null
    const exactMatch = CALLOUT_MARKER_RE.exec(rawText)
    if (exactMatch && (!nextNode || (nextNode.nodeType === 1 && (nextNode as Element).tagName === 'BR'))) {
      kind = exactMatch[1].toLowerCase() as CalloutKind
      firstEl.removeChild(firstChild)
      if (nextNode && nextNode.nodeType === 1 && (nextNode as Element).tagName === 'BR') {
        firstEl.removeChild(nextNode)
        const afterBr = firstEl.firstChild
        if (afterBr && afterBr.nodeType === 3) {
          afterBr.nodeValue = (afterBr.nodeValue ?? '').replace(/^[ \t]+/, '')
        }
      }
    } else {
      const nlMatch = CALLOUT_INLINE_NEWLINE_RE.exec(rawText)
      if (nlMatch) {
        kind = nlMatch[1].toLowerCase() as CalloutKind
        firstChild.nodeValue = rawText.slice(nlMatch[0].length)
      }
    }
    if (!kind) continue

    const isFirstEmpty = Array.from(firstEl.childNodes).every(
      n => n.nodeType === 3 && !(n.nodeValue ?? '').trim(),
    )
    if (isFirstEmpty) bq.removeChild(firstEl)

    const callout = doc.createElement('div')
    callout.className = `k-ai-callout k-ai-callout--${kind}`
    callout.setAttribute('data-callout', kind)
    callout.setAttribute('role', 'note')

    const title = doc.createElement('div')
    title.className = 'k-ai-callout__title'
    const icon = doc.createElement('span')
    icon.className = 'k-ai-callout__icon'
    icon.setAttribute('aria-hidden', 'true')
    icon.appendChild(createCalloutIconSVG(doc, kind))
    const label = doc.createElement('span')
    label.className = 'k-ai-callout__label'
    label.textContent = CALLOUT_LABELS[kind]
    title.appendChild(icon)
    title.appendChild(label)
    callout.appendChild(title)

    const body = doc.createElement('div')
    body.className = 'k-ai-callout__body'
    while (bq.firstChild) body.appendChild(bq.firstChild)
    callout.appendChild(body)

    bq.replaceWith(callout)
    changed = true
  }
  return changed
}

export function detectMermaidDiagramLabel(source: string): string {
  const lines = source.split(/\r?\n/)
  for (const raw of lines) {
    const line = raw.trim()
    if (!line || line.startsWith('%%')) continue
    if (/^(?:flowchart|graph)\b/i.test(line)) return 'Flowchart'
    if (/^sequenceDiagram\b/i.test(line)) return 'Sequence'
    if (/^stateDiagram(?:-v2)?\b/i.test(line)) return 'State'
    if (/^erDiagram\b/i.test(line)) return 'ER Diagram'
    if (/^classDiagram\b/i.test(line)) return 'Class'
    if (/^xychart(?:-beta)?\b/i.test(line)) return 'XY Chart'
    if (/^gantt\b/i.test(line)) return 'Gantt'
    if (/^pie\b/i.test(line)) return 'Pie Chart'
    if (/^gitGraph\b/i.test(line)) return 'Git Graph'
    if (/^mindmap\b/i.test(line)) return 'Mindmap'
    if (/^timeline\b/i.test(line)) return 'Timeline'
    break
  }
  return 'Mermaid'
}

function decorateMermaidBlocksInDoc(doc: Document): boolean {
  let changed = false
  for (const pre of Array.from(doc.body.querySelectorAll('pre'))) {
    if (pre.classList.contains('k-ai-mermaid__source')) continue
    const code = pre.firstElementChild
    if (!code || code.tagName !== 'CODE' || !code.classList.contains('language-mermaid')) continue
    const source = code.textContent ?? ''
    const labelText = detectMermaidDiagramLabel(source)

    const card = doc.createElement('div')
    card.className = 'k-ai-mermaid'
    card.setAttribute('data-mermaid-state', 'pending')
    card.setAttribute('data-mermaid-label', labelText)

    const header = doc.createElement('div')
    header.className = 'k-ai-mermaid__header'
    const label = doc.createElement('span')
    label.className = 'k-ai-mermaid__label'
    label.textContent = labelText
    const status = doc.createElement('span')
    status.className = 'k-ai-mermaid__status'
    const actions = doc.createElement('div')
    actions.className = 'k-ai-mermaid__actions'
    header.appendChild(label)
    header.appendChild(status)
    header.appendChild(actions)

    const stage = doc.createElement('div')
    stage.className = 'k-ai-mermaid__stage'
    stage.setAttribute('hidden', '')

    pre.replaceWith(card)
    pre.classList.add('k-ai-mermaid__source')
    card.appendChild(header)
    card.appendChild(stage)
    card.appendChild(pre)
    changed = true
  }
  return changed
}

export type DiffLineKind = 'add' | 'del' | 'hunk' | 'meta' | 'ctx'

export function classifyDiffLine(line: string, inHunk = false): DiffLineKind {
  if (line.startsWith('diff --git ')) return 'meta'
  if (!inHunk && /^(?:index |--- |\+\+\+ |new file mode |deleted file mode |rename from |rename to |similarity index )/.test(line)) {
    return 'meta'
  }
  if (line.startsWith('@@')) return 'hunk'
  if (line.startsWith('+')) return 'add'
  if (line.startsWith('-')) return 'del'
  return 'ctx'
}

const CODE_LANG_CLASS_RE = /^language-([a-z0-9_+#.-]+)$/i

function decorateDiffCodeBlocksInDoc(doc: Document): boolean {
  let changed = false
  for (const pre of Array.from(doc.body.querySelectorAll('pre'))) {
    if (pre.classList.contains('k-ai-mermaid__source')) continue
    const code = pre.firstElementChild
    if (!code || code.tagName !== 'CODE') continue

    const classAttr = code.getAttribute('class') || ''
    let lang = ''
    for (const token of classAttr.split(/\s+/)) {
      const m = CODE_LANG_CLASS_RE.exec(token)
      if (m) {
        lang = m[1].toLowerCase()
        break
      }
    }
    if (!lang) continue
    pre.setAttribute('data-code-lang', lang)
    changed = true

    if (lang !== 'diff' && lang !== 'patch') continue
    pre.classList.add('k-ai-diff')
    const raw = code.textContent ?? ''
    const lines = raw.split('\n')
    const hasTrailingNewline = lines.length > 1 && lines[lines.length - 1] === ''
    const renderCount = hasTrailingNewline ? lines.length - 1 : lines.length
    let adds = 0
    let dels = 0
    let inHunk = false
    code.textContent = ''
    for (let i = 0; i < renderCount; i++) {
      const line = lines[i]
      if (line.startsWith('diff --git ')) inHunk = false
      const kind = classifyDiffLine(line, inHunk)
      if (kind === 'hunk') inHunk = true
      if (kind === 'add') adds++
      else if (kind === 'del') dels++
      const span = doc.createElement('span')
      span.className = `k-ai-diff-line k-ai-diff-line--${kind}`
      if ((kind === 'add' || kind === 'del') && line.length > 0) {
        const sign = doc.createElement('span')
        sign.className = 'k-ai-diff-sign'
        sign.textContent = line[0]
        span.appendChild(sign)
        if (line.length > 1) span.appendChild(doc.createTextNode(line.slice(1)))
      } else {
        span.textContent = line
      }
      code.appendChild(span)
      if (i < renderCount - 1 || hasTrailingNewline) {
        code.appendChild(doc.createTextNode('\n'))
      }
    }
    pre.setAttribute('data-diff-add', String(adds))
    pre.setAttribute('data-diff-del', String(dels))
  }
  return changed
}

function isCheckboxInput(el: Element | null): el is Element {
  return Boolean(el && el.tagName === 'INPUT' && (el.getAttribute('type') || '').toLowerCase() === 'checkbox')
}

function decorateTaskListsInDoc(doc: Document): boolean {
  let changed = false
  const candidateLists = new Set<Element>()
  for (const li of Array.from(doc.body.querySelectorAll('li'))) {
    let checkbox = isCheckboxInput(li.firstElementChild) ? li.firstElementChild : null
    if (!checkbox && li.firstElementChild?.tagName === 'P' && isCheckboxInput(li.firstElementChild.firstElementChild)) {
      checkbox = li.firstElementChild.firstElementChild
    }
    if (!checkbox) continue
    checkbox.setAttribute('disabled', '')
    checkbox.setAttribute('tabindex', '-1')
    checkbox.classList.add('k-ai-task-checkbox')
    li.classList.add('k-ai-task-item')
    if (checkbox.hasAttribute('checked')) li.classList.add('is-checked')
    const parent = li.parentElement
    if (parent && parent.tagName === 'UL') candidateLists.add(parent)
    changed = true
  }
  for (const ul of candidateLists) {
    const items = Array.from(ul.children).filter(c => c.tagName === 'LI')
    if (items.length > 0 && items.every(item => item.classList.contains('k-ai-task-item'))) {
      ul.classList.add('k-ai-task-list')
    }
  }
  return changed
}

function wrapScrollableTablesInDoc(doc: Document): boolean {
  let changed = false
  for (const table of Array.from(doc.body.querySelectorAll('table'))) {
    for (const cell of Array.from(table.querySelectorAll('th, td'))) {
      if (!cell.hasAttribute('align')) continue
      const normalized = (cell.getAttribute('align') || '').trim().toLowerCase()
      if (normalized === 'left' || normalized === 'center' || normalized === 'right') {
        if (cell.getAttribute('align') !== normalized) {
          cell.setAttribute('align', normalized)
          changed = true
        }
      } else {
        cell.removeAttribute('align')
        changed = true
      }
    }
    if (table.parentElement?.classList.contains('k-ai-table-scroll')) continue
    const wrapper = doc.createElement('div')
    wrapper.className = 'k-ai-table-scroll'
    table.replaceWith(wrapper)
    wrapper.appendChild(table)
    changed = true
  }
  return changed
}

function decorateAttachmentImagesInDoc(doc: Document): boolean {
  let changed = false
  for (const img of Array.from(doc.body.querySelectorAll<HTMLImageElement>('img[src]'))) {
    const src = img.getAttribute('src') || ''
    if (src.startsWith(ATTACHMENT_IMAGE_HASH_PREFIX)) {
      img.removeAttribute('src')
      let id = ''
      try {
        id = decodeURIComponent(src.slice(ATTACHMENT_IMAGE_HASH_PREFIX.length))
      } catch {
        id = ''
      }
      if (!isValidAssistantAttachmentID(id)) {
        img.replaceWith(doc.createTextNode(img.getAttribute('alt') || ''))
      } else {
        img.setAttribute('data-railgrid-attachment', id)
        img.setAttribute('data-railgrid-attachment-state', 'pending')
      }
      changed = true
      continue
    }
    if (src === LOCAL_IMAGE_HASH_SENTINEL || isHostLocalImagePath(src)) {
      const placeholder = doc.createElement('span')
      placeholder.className = 'k-ai-markdown-image-placeholder is-local'
      placeholder.setAttribute('data-railgrid-local-image', 'true')
      const label = (img.getAttribute('alt') || 'Image').trim()
      const labelEl = doc.createElement('span')
      labelEl.className = 'k-ai-markdown-image-placeholder__label'
      labelEl.textContent = label
      const noteEl = doc.createElement('span')
      noteEl.className = 'k-ai-markdown-image-placeholder__note'
      noteEl.textContent = 'Saved locally on edge'
      placeholder.appendChild(labelEl)
      placeholder.appendChild(noteEl)
      img.replaceWith(placeholder)
      changed = true
    }
  }
  return changed
}

const MAX_SANITIZED_HTML_CACHE = 500
const sanitizedHTMLCache = new Map<string, string>()

function subagentTargetsKey(subagentTargets?: ReadonlyMap<string, string>): string {
  if (!subagentTargets || subagentTargets.size === 0) return ''
  return Array.from(subagentTargets.entries())
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
    .map(([k, v]) => `${k}=${v}`)
    .join('\0')
}

export function clearSanitizedMarkdownCacheForTest(): void {
  sanitizedHTMLCache.clear()
}

function renderSanitizedHTML(
  source: string,
  subagentTargets?: ReadonlyMap<string, string>,
  fileLinks?: FileLinkIndex,
): string {
  const input = source || ''
  if (!input) return ''
  const useCache = !fileLinks && typeof DOMParser === 'function'
  const hasSubagentSyntax = input.includes(CONVERSATION_LINK_PREFIX) || input.includes(SUBAGENT_LINK_PREFIX)
  const key = useCache
    ? (hasSubagentSyntax ? `${input}\0${subagentTargetsKey(subagentTargets)}` : input)
    : ''
  if (useCache) {
    const cached = sanitizedHTMLCache.get(key)
    if (cached !== undefined) {
      sanitizedHTMLCache.delete(key)
      sanitizedHTMLCache.set(key, cached)
      return cached
    }
  }
  ensureSanitizerHook()
  const { html: rawHTML, fileEntries, mathEntries } = rewriteConversationLinks(input, subagentTargets, fileLinks)
  const prevMathRenderEntries = activeMathRenderEntries
  activeMathRenderEntries = typeof DOMParser === 'function' && mathEntries.size > 0 ? mathEntries : null
  let sanitized: string
  try {
    sanitized = DOMPurify.sanitize(rawHTML, { USE_PROFILES: { html: true } })
  } finally {
    activeMathRenderEntries = prevMathRenderEntries
  }
  const hasMath = mathEntries.size > 0 || sanitized.includes(MATH_PLACEHOLDER_ATTR)
  const hasAttachmentImages = sanitized.includes(ATTACHMENT_IMAGE_HASH_PREFIX)
    || sanitized.includes(LOCAL_IMAGE_HASH_SENTINEL)
    || sanitized.includes('<img')
  const hasSubagents = sanitized.includes(SUBAGENT_LINK_PREFIX)
  const hasFileLinks = sanitized.includes(FILE_LINK_HASH_PREFIX) || (Boolean(fileLinks) && sanitized.includes('<code'))
  const hasEntities = sanitized.includes('<code') || sanitized.includes('<a ')
  const hasCallouts = sanitized.includes('<blockquote') && sanitized.includes('[!')
  const hasMermaid = sanitized.includes('language-mermaid')
  const hasPreCode = sanitized.includes('<pre') && sanitized.includes('<code')
  const hasTaskLists = sanitized.includes('<li') && sanitized.includes('checkbox')
  const hasTables = sanitized.includes('<table')
  let rendered = sanitized
  if (
    (hasMath || hasAttachmentImages || hasSubagents || hasFileLinks || hasEntities || hasCallouts || hasMermaid || hasPreCode || hasTaskLists || hasTables)
    && typeof DOMParser === 'function'
  ) {
    const doc = new DOMParser().parseFromString(`<body>${sanitized}</body>`, 'text/html')
    let changed = false
    if (hasMath) changed = decorateMathInDoc(doc, mathEntries) || changed
    if (hasAttachmentImages) changed = decorateAttachmentImagesInDoc(doc) || changed
    if (hasSubagents) changed = decorateSubagentLinksInDoc(doc, subagentTargets) || changed
    if (hasFileLinks) changed = decorateFileLinksInDoc(doc, fileEntries, fileLinks) || changed
    if (hasEntities) changed = decorateInlineEntitiesInDoc(doc) || changed
    if (hasCallouts) changed = decorateCalloutAlertsInDoc(doc) || changed
    if (hasMermaid) changed = decorateMermaidBlocksInDoc(doc) || changed
    if (hasPreCode) changed = decorateDiffCodeBlocksInDoc(doc) || changed
    if (hasTaskLists) changed = decorateTaskListsInDoc(doc) || changed
    if (hasTables) changed = wrapScrollableTablesInDoc(doc) || changed
    if (changed) rendered = doc.body.innerHTML
  }
  if (useCache) {
    sanitizedHTMLCache.set(key, rendered)
    if (sanitizedHTMLCache.size > MAX_SANITIZED_HTML_CACHE) {
      const oldest = sanitizedHTMLCache.keys().next().value
      if (oldest !== undefined) sanitizedHTMLCache.delete(oldest)
    }
  }
  return rendered
}

// renderAssistantReply renders an assistant reply and resolves its resource
// citations against the conversation's evidence: a reference that does not
// resolve is left as its text. Without options there are no citations.
export function renderAssistantReply(
  source: string,
  resources?: RenderResourceCitationsOptions,
  subagentTargets?: ReadonlyMap<string, string>,
  fileLinks?: FileLinkIndex,
): RenderedResourceCitations {
  const html = renderSanitizedHTML(source, subagentTargets, fileLinks)
  return resources ? renderResourceCitations(html, resources) : { html, references: [] }
}
