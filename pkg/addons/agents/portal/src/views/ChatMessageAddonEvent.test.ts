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
    expect(chatMessageSrc).toContain('v-if="message.content.trim()"')
    expect(chatMessageSrc).toContain('v-if="addonEventExpanded && message.content.trim()"')
  })

  it('projects contentless and whitespace-only AddonEvent items without dropping them', () => {
    const state = emptyChatState('s-main')
    applySnapshot(state, {
      eventSeq: 2,
      turns: [
        { id: 't-1', sessionID: 's-main', actor: 'alice', trigger: 'AddonEvent', status: 'completed', createdAt: '2026-12-26T20:00:00Z' },
        { id: 't-2', sessionID: 's-main', actor: 'alice', trigger: 'AddonEvent', status: 'completed', createdAt: '2026-12-26T20:00:01Z' },
      ],
      requests: [],
      items: [
        {
          sessionID: 's-main',
          seq: 1,
          id: 'evt-empty',
          turnID: 't-1',
          type: 'user_message',
          status: 'completed',
          content: '',
          data: { addonEvent: { source: 'Coordinator', summary: 'Task queued', tone: 'info' } },
          createdAt: '2026-12-26T20:00:00Z',
          updatedAt: '2026-12-26T20:00:00Z',
        },
        {
          sessionID: 's-main',
          seq: 2,
          id: 'evt-ws',
          turnID: 't-2',
          type: 'user_message',
          status: 'completed',
          content: '   \n\t  ',
          data: { addonEvent: { source: 'Coordinator', summary: 'Whitespace only', tone: 'warning' } },
          createdAt: '2026-12-26T20:00:01Z',
          updatedAt: '2026-12-26T20:00:01Z',
        },
      ],
    })
    const msgs = project(state)
    expect(msgs.find(m => m.id === 'evt-empty')?.addonEvent?.summary).toBe('Task queued')
    expect(msgs.find(m => m.id === 'evt-ws')?.addonEvent?.summary).toBe('Whitespace only')
    expect(msgs.find(m => m.id === 'evt-ws')?.content.trim()).toBe('')
  })
})
