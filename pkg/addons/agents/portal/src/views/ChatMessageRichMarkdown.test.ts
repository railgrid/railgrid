import { describe, expect, it } from 'vitest'
import agentMarkdownSource from '@portal/agentkit/AgentMarkdown.vue?raw'
import markdownSource from '@portal/agentkit/markdown.ts?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import runDetailSource from './RunDetail.vue?raw'
import vueChatSource from '../vue/chat.ts?raw'

describe('Rich markdown hydrator wiring', () => {
  it('re-exports attachRichMarkdown and createRichMarkdownHydrator from @portal/agentkit/richMarkdown', () => {
    expect(vueChatSource).toContain('attachRichMarkdown')
    expect(vueChatSource).toContain('createRichMarkdownHydrator')
  })

  it('wires createRichMarkdownHydrator and dispose into ChatMessage, RunDetail, and AgentMarkdown', () => {
    expect(chatMessageSource).toContain('createRichMarkdownHydrator')
    expect(chatMessageSource).toContain('richMarkdownHydrator.sync(root.value)')
    expect(chatMessageSource).toContain('richMarkdownHydrator.dispose()')

    expect(runDetailSource).toContain('createRichMarkdownHydrator')
    expect(runDetailSource).toContain('richMarkdownHydrator.sync(root.value)')
    expect(runDetailSource).toContain('richMarkdownHydrator.dispose()')

    expect(agentMarkdownSource).toContain('createRichMarkdownHydrator')
    expect(agentMarkdownSource).toContain('richMarkdownHydrator.sync(wrapRef.value)')
    expect(agentMarkdownSource).toContain('richMarkdownHydrator.dispose()')
  })

  it('preserves HTML table alignment and disabled task checkboxes through DOMPurify HTML profile', () => {
    expect(markdownSource).toContain('DOMPurify.sanitize(rawHTML, { USE_PROFILES: { html: true } })')
    expect(markdownSource).toContain("if (!href.startsWith('#railgrid-'))")
  })
})
