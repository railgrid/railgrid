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
] as const

function ensureSanitizerHook(): void {
  if (typeof DOMPurify?.addHook !== 'function') return
  if (registeredPurifiers.has(DOMPurify as object)) return
  registeredPurifiers.add(DOMPurify as object)
  DOMPurify.addHook('afterSanitizeAttributes', node => {
    // Only rendering may mark a link as a resolved citation, subagent link, file link, inline entity, or attachment image, never the model.
    if (node instanceof Element) {
      stripForgedResourceCitationAttributes(node)
      stripForgedFileLinkAttributes(node)
      node.removeAttribute('data-railgrid-subagent')
      node.removeAttribute('data-railgrid-attachment')
      node.removeAttribute('data-railgrid-attachment-state')
      node.removeAttribute('data-railgrid-local-image')
      node.removeAttribute('data-file-kind')
      node.classList.remove('k-ai-subagent-link')
      node.classList.remove(...FORGED_ENTITY_CLASSES)
    }
    if (node instanceof HTMLAnchorElement && node.hasAttribute('href')) {
      node.setAttribute('target', '_blank')
      node.setAttribute('rel', 'noopener noreferrer')
    }
  })
}

ensureSanitizerHook()

export function sanitizedMarkdown(source: string): string {
  return renderSanitizedHTML(source)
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
    frame.appendChild(button)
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
): { html: string; fileEntries: Map<string, ResolvedFileTokenEntry> } {
  const fileEntries = new Map<string, ResolvedFileTokenEntry>()
  if (!source) return { html: '', fileEntries }
  const tokens = markdown.lexer(source)
  const mayHaveSubagents = source.includes(CONVERSATION_LINK_PREFIX)
  const mayHaveFileLinks = Boolean(fileLinks) || source.includes('file://') || source.includes(FILE_LINK_HASH_PREFIX)
  const mayHaveImages = source.includes('![') || source.includes(ATTACHMENT_IMAGE_PREFIX)
  if (mayHaveSubagents || mayHaveFileLinks || mayHaveImages) {
    const renderNonce = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`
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
  return { html: markdown.parser(tokens), fileEntries }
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
      if (code.closest('pre, a')) continue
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
    if (code.closest('pre, a') || code.children.length > 0) continue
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

function wrapScrollableTablesInDoc(doc: Document): boolean {
  let changed = false
  for (const table of Array.from(doc.body.querySelectorAll('table'))) {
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
  const { html: rawHTML, fileEntries } = rewriteConversationLinks(input, subagentTargets, fileLinks)
  const sanitized = DOMPurify.sanitize(rawHTML, { USE_PROFILES: { html: true } })
  const hasAttachmentImages = sanitized.includes(ATTACHMENT_IMAGE_HASH_PREFIX)
    || sanitized.includes(LOCAL_IMAGE_HASH_SENTINEL)
    || sanitized.includes('<img')
  const hasSubagents = sanitized.includes(SUBAGENT_LINK_PREFIX)
  const hasFileLinks = sanitized.includes(FILE_LINK_HASH_PREFIX) || (Boolean(fileLinks) && sanitized.includes('<code'))
  const hasEntities = sanitized.includes('<code') || sanitized.includes('<a ')
  const hasTables = sanitized.includes('<table')
  let rendered = sanitized
  if ((hasAttachmentImages || hasSubagents || hasFileLinks || hasEntities || hasTables) && typeof DOMParser === 'function') {
    const doc = new DOMParser().parseFromString(`<body>${sanitized}</body>`, 'text/html')
    let changed = false
    if (hasAttachmentImages) changed = decorateAttachmentImagesInDoc(doc) || changed
    if (hasSubagents) changed = decorateSubagentLinksInDoc(doc, subagentTargets) || changed
    if (hasFileLinks) changed = decorateFileLinksInDoc(doc, fileEntries, fileLinks) || changed
    if (hasEntities) changed = decorateInlineEntitiesInDoc(doc) || changed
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
