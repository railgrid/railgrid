import { describe, expect, it } from 'vitest'
import agentChatSource from './AgentChat.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import vueChatSource from '../vue/chat.ts?raw'

describe('ChatMessage whole-thread image gallery wiring', () => {
  it('re-exports attachMarkdownImages from shared agentkit markdown module', () => {
    expect(vueChatSource).toContain('attachMarkdownImages')
  })

  it('wires attachMarkdownImages alongside attachCodeCopy in ChatMessage', () => {
    expect(chatMessageSource).toContain("import { attachCodeCopy, attachMarkdownImages, renderAssistantReply } from '../vue/chat'")
    expect(chatMessageSource).toContain('attachMarkdownImages(root.value)')
  })

  it('renders messages inside shared AITranscript for whole-thread gallery delegation', () => {
    expect(agentChatSource).toContain('<AITranscript>')
    expect(agentChatSource).toContain('<ChatMessageView')
  })
})
