import { describe, expect, it } from 'vitest'
import agentChatSource from './AgentChat.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import runDetailSource from './RunDetail.vue?raw'
import vueChatSource from '../vue/chat.ts?raw'
import attachmentReceiptsSource from '@portal/agentkit/AIAttachmentReceipts.vue?raw'

describe('ChatMessage whole-thread image gallery wiring', () => {
  it('re-exports attachMarkdownImages from shared agentkit markdown module', () => {
    expect(vueChatSource).toContain('attachMarkdownImages')
  })

  it('wires attachMarkdownImages alongside attachCodeCopy in ChatMessage', () => {
    expect(chatMessageSource).toContain("import { attachCodeCopy, attachMarkdownImages, renderAssistantReply, stripFileLinks, type FileLinkIndex, type FileLinkTarget } from '../vue/chat'")
    expect(chatMessageSource).toContain('attachMarkdownImages(root.value)')
  })

  it('renders messages inside shared AITranscript for whole-thread gallery delegation', () => {
    expect(agentChatSource).toContain('<AITranscript>')
    expect(agentChatSource).toContain('<ChatMessageView')
  })

  it('renders persisted tool screenshots inline with assistant gallery attribution', () => {
    expect(chatMessageSource).toContain('const toolImages = computed<AgentKitAttachmentReceipt[]>')
    expect(chatMessageSource).toContain('gallery-source="assistant"')
    expect(chatMessageSource).toContain('variant="inline"')
    expect(attachmentReceiptsSource).toContain("gallerySource?: 'user' | 'assistant'")
    expect(attachmentReceiptsSource).toContain("variant?: 'compact' | 'inline'")
    expect(attachmentReceiptsSource).toContain(':data-k-gallery-image="gallerySource"')
  })

  it('wires attachment image hydration in ChatMessage, AgentChat, and RunDetail', () => {
    expect(vueChatSource).toContain('createAttachmentImageHydrator')
    expect(chatMessageSource).toContain('createAttachmentImageHydrator')
    expect(chatMessageSource).toContain('attachmentHydrator.sync(root.value, effectiveAttachmentLoader.value)')
    expect(chatMessageSource).toContain('attachmentHydrator.dispose()')
    expect(agentChatSource).toContain('const loadChatAttachmentByID = computed(')
    expect(agentChatSource).toContain(':load-attachment-by-id="loadChatAttachmentByID"')
    expect(runDetailSource).toContain('const runAttachmentAgent = computed(')
    expect(runDetailSource).toContain('const runAttachmentSessionID = computed(')
  })
})
