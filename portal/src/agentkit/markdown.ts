// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Markdown for assistant output behind one sanitizer, with resource-citation
// resolution and copy controls on rendered code blocks.

import DOMPurify from 'dompurify'
import { Marked } from 'marked'
import {
  renderResourceCitations,
  stripForgedResourceCitationAttributes,
  type RenderedResourceCitations,
  type RenderResourceCitationsOptions,
} from './resourceCitations'
import { sanitizeGalleryImageURL, stableMarkdownImageID } from '../portalkit/imageGallery'

const markdown = new Marked({ gfm: true, breaks: true })
const registeredPurifiers = new WeakSet<object>()

function ensureSanitizerHook(): void {
  if (typeof DOMPurify?.addHook !== 'function') return
  if (registeredPurifiers.has(DOMPurify as object)) return
  registeredPurifiers.add(DOMPurify as object)
  DOMPurify.addHook('afterSanitizeAttributes', node => {
    // Only rendering may mark a link as a resolved citation or subagent link, never the model.
    if (node instanceof Element) {
      stripForgedResourceCitationAttributes(node)
      node.removeAttribute('data-railgrid-subagent')
      node.classList.remove('k-ai-subagent-link')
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
        if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable')
        await navigator.clipboard.writeText(text)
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
    const rawSrc = img.getAttribute('src') || ''
    const sanitizedSrc = sanitizeGalleryImageURL(rawSrc)
    if (!sanitizedSrc) return

    const scopeKey = markdownImageScopeKey(img)
    const occKey = `${scopeKey}\0${sanitizedSrc}`
    const occurrence = occurrences.get(occKey) ?? 0
    occurrences.set(occKey, occurrence + 1)

    if (img.dataset.galleryWired) return
    if (img.closest('.k-ai-markdown-image-frame')) return

    img.dataset.galleryWired = '1'
    img.dataset.kGalleryImage = 'assistant'
    if (!img.dataset.kGalleryId) {
      img.dataset.kGalleryId = stableMarkdownImageID(scopeKey, sanitizedSrc, occurrence)
    }

    const frame = document.createElement('span')
    frame.className = 'k-ai-markdown-image-frame'
    const label = (img.alt || 'Image').trim()
    frame.title = `${label} · Double-click to view`

    const expand = document.createElement('button')
    expand.type = 'button'
    expand.className = 'k-ai-image-expand'
    expand.setAttribute('aria-label', `Open ${label} in image viewer`)
    expand.title = 'Expand image'
    expand.appendChild(createExpandIconSVG())

    const markError = () => {
      frame.dataset.galleryState = 'error'
      expand.disabled = true
    }
    const markLoaded = () => {
      if (frame.dataset.galleryState === 'error') delete frame.dataset.galleryState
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

function rewriteConversationLinks(source: string, subagentTargets?: ReadonlyMap<string, string>): string {
  if (!source) return ''
  const tokens = markdown.lexer(source)
  if (source.includes(CONVERSATION_LINK_PREFIX)) {
    markdown.walkTokens(tokens, token => {
      if (token.type !== 'link' || typeof token.href !== 'string' || !token.href.startsWith(CONVERSATION_LINK_PREFIX)) return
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
    })
  }
  return markdown.parser(tokens)
}

function decorateSubagentLinks(html: string, subagentTargets?: ReadonlyMap<string, string>): string {
  if (!html || !html.includes(SUBAGENT_LINK_PREFIX) || typeof DOMParser !== 'function') return html
  const allowedTargets = new Set(subagentTargets ? subagentTargets.values() : [])
  const doc = new DOMParser().parseFromString(`<body>${html}</body>`, 'text/html')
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
  return changed ? doc.body.innerHTML : html
}

function wrapScrollableTables(html: string): string {
  if (!html || !html.includes('<table') || typeof DOMParser !== 'function') return html
  const doc = new DOMParser().parseFromString(`<body>${html}</body>`, 'text/html')
  let changed = false
  for (const table of Array.from(doc.body.querySelectorAll('table'))) {
    if (table.parentElement?.classList.contains('k-ai-table-scroll')) continue
    const wrapper = doc.createElement('div')
    wrapper.className = 'k-ai-table-scroll'
    table.replaceWith(wrapper)
    wrapper.appendChild(table)
    changed = true
  }
  return changed ? doc.body.innerHTML : html
}

function renderSanitizedHTML(source: string, subagentTargets?: ReadonlyMap<string, string>): string {
  ensureSanitizerHook()
  const rawHTML = rewriteConversationLinks(source || '', subagentTargets)
  const sanitized = DOMPurify.sanitize(rawHTML, { USE_PROFILES: { html: true } })
  return wrapScrollableTables(decorateSubagentLinks(sanitized, subagentTargets))
}

// renderAssistantReply renders an assistant reply and resolves its resource
// citations against the conversation's evidence: a reference that does not
// resolve is left as its text. Without options there are no citations.
export function renderAssistantReply(
  source: string,
  resources?: RenderResourceCitationsOptions,
  subagentTargets?: ReadonlyMap<string, string>,
): RenderedResourceCitations {
  const html = renderSanitizedHTML(source, subagentTargets)
  return resources ? renderResourceCitations(html, resources) : { html, references: [] }
}
