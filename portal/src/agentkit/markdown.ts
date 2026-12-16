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
