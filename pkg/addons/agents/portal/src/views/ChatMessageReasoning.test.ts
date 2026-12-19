import { describe, expect, it } from 'vitest'
import chatMessageSource from './ChatMessage.vue?raw'

describe('ChatMessage reasoning trace rendering', () => {
  it('wires reasoning trace blocks through sanitizedMarkdown with commentary prose styling inside AITurnProgress', () => {
    expect(chatMessageSource).toContain("import { sanitizedMarkdown } from '@portal/agentkit/markdown'")
    expect(chatMessageSource).toContain("{ kind: 'reasoning'; id: string; content: string; pending?: boolean }")
    expect(chatMessageSource).toContain("if (block.kind === 'reasoning')")
    expect(chatMessageSource).toContain('sanitizedMarkdown(block.content)')
    expect(chatMessageSource).toContain('class="agents-body agents-trace-commentary agents-trace-reasoning k-ai-prose"')
    expect(chatMessageSource).toContain('data-testid="trace-reasoning"')
    expect(chatMessageSource).toContain('v-html="reasoningRendered.get(block.id) ?? \'\'"')
  })
})
