// Markdown for the assistant's text, as v1 rendered it: markdown-it with raw
// HTML off (so model output cannot inject markup) and links opening a new
// tab.

import MarkdownIt from 'markdown-it'

const assistantMarkdown = new MarkdownIt({ html: false, breaks: true, linkify: true, typographer: false })
const defaultLinkOpen = assistantMarkdown.renderer.rules.link_open
assistantMarkdown.renderer.rules.link_open = (tokens, index, options, env, self) => {
  const token = tokens[index]
  token.attrSet('target', '_blank')
  token.attrSet('rel', 'noopener noreferrer')
  return defaultLinkOpen ? defaultLinkOpen(tokens, index, options, env, self) : self.renderToken(tokens, index, options)
}

// Markdown needs a space after a heading marker; model output sometimes
// omits it (v1's normalizeAssistantMarkdown).
function normalize(value: string): string {
  return value.replace(/^(#{2,6})([A-Za-z][^\n]*)$/gm, '$1 $2')
}

export function renderAssistantMarkdown(content: string): string {
  return assistantMarkdown.render(normalize(content || ''))
}

function escapeHTML(value: string): string {
  return value.replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c] as string))
}

// renderUserText is a person's message: their text, escaped, line breaks
// kept.
export function renderUserText(content: string): string {
  return escapeHTML(content).replace(/\n/g, '<br />')
}
