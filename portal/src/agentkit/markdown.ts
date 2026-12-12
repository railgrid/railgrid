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
    // Only rendering may mark a link as a resolved citation, never the model.
    if (node instanceof Element) stripForgedResourceCitationAttributes(node)
    if (node instanceof HTMLAnchorElement && node.hasAttribute('href')) {
      node.setAttribute('target', '_blank')
      node.setAttribute('rel', 'noopener noreferrer')
    }
  })
}

ensureSanitizerHook()

export function sanitizedMarkdown(source: string): string {
  ensureSanitizerHook()
  const raw = markdown.parse(source || '', { async: false })
  return DOMPurify.sanitize(raw, { USE_PROFILES: { html: true } })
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

// renderAssistantReply renders an assistant reply and resolves its resource
// citations against the conversation's evidence: a reference that does not
// resolve is left as its text. Without options there are no citations.
export function renderAssistantReply(source: string, resources?: RenderResourceCitationsOptions): RenderedResourceCitations {
  const html = sanitizedMarkdown(source)
  return resources ? renderResourceCitations(html, resources) : { html, references: [] }
}
