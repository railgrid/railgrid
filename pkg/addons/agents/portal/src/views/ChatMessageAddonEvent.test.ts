import { describe, expect, it } from 'vitest'
import chatMessageSrc from './ChatMessage.vue?raw'
import { applySnapshot, emptyChatState, project } from '../chat/reducer'

describe('ChatMessage AddonEvent line', () => {
  it('projects item.data.addonEvent in reducer and renders a compact collapsible event line without a human bubble', () => {
    const state = emptyChatState('s-main')
    applySnapshot(state, {
      eventSeq: 1,
      turns: [{ id: 't-1', sessionID: 's-main', actor: 'alice', trigger: 'AddonEvent', status: 'completed', createdAt: '2026-12-26T20:00:00Z' }],
      requests: [],
      items: [{
        sessionID: 's-main',
        seq: 1,
        id: 'evt-1',
        turnID: 't-1',
        type: 'user_message',
        status: 'completed',
        content: 'Worker finished: Reverse implemented and tests pass.',
        data: { addonEvent: { source: 'Orchestrator', summary: 'Implementer finished', tone: 'success' } },
        createdAt: '2026-12-26T20:00:00Z',
        updatedAt: '2026-12-26T20:00:00Z',
      }],
    })
    const msg = project(state).find(m => m.id === 'evt-1')
    expect(msg?.addonEvent).toEqual({ source: 'Orchestrator', summary: 'Implementer finished', tone: 'success' })

    expect(chatMessageSrc).toContain('data-testid="addon-event-line"')
    expect(chatMessageSrc).toContain('v-if="message.role === \'user\' && message.addonEvent"')
    expect(chatMessageSrc).toContain('<AIConversationTurn\n      v-else')
    expect(chatMessageSrc).toContain('v-if="addonEventExpanded && message.content"')
  })
})
