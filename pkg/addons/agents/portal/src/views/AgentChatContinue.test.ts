import ts from 'typescript'
import { computed, ref, shallowRef } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import { activeTurn, applyItems, applyTurn, emptyChatState, latestTurn, project, type ChatState } from '../chat/reducer'
import { canContinue, stoppedAtToolLimit } from '../chat/view'

function mountContinueLogic(initialState: ChatState) {
  const slice = chatSource.match(/const latestHitToolLimit = computed[\s\S]*?(?=\n\/\/ ---- approvals and questions)/)?.[0] ?? ''
  expect(slice).toContain('latestHitToolLimit')
  expect(slice).toContain('continueOffered')
  expect(slice).toContain('async function continueTurn')

  const compiled = ts.transpileModule(slice, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const props = { name: 'workspace-assistant' }
  const chat = shallowRef<ChatState | null>(initialState)
  const chatVersion = ref(0)
  const sessionID = ref(initialState.sessionID)
  const selectingSessionID = ref('')
  const continuing = ref(false)
  const atBottom = ref(false)
  const scrollToBottom = vi.fn()
  const emit = vi.fn()
  const toast = vi.fn()

  const projected = computed(() => {
    chatVersion.value
    return chat.value ? project(chat.value) : []
  })
  const turn = computed(() => {
    chatVersion.value
    return chat.value ? activeTurn(chat.value) : undefined
  })
  const latest = computed(() => {
    chatVersion.value
    return chat.value ? latestTurn(chat.value) : undefined
  })

  const continueTurnApi = vi.fn(async (_agent: string, input: { sessionID: string; turnID: string; clientRequestID: string }) => ({
    id: 'turn-2',
    sessionID: input.sessionID,
    actor: 'alice',
    status: 'running' as const,
    parentTurnID: input.turnID,
    createdAt: '2026-12-12T17:00:10Z',
  }))
  const authority = { api: { continueTurn: continueTurnApi } }

  const res = new Function(
    'computed', 'props', 'chat', 'chatVersion', 'sessionID', 'selectingSessionID', 'continuing', 'atBottom',
    'projected', 'turn', 'latest', 'stoppedAtToolLimit', 'canContinue', 'applyTurn', 'newRequestID',
    'captureAuthority', 'authorityIsCurrent', 'scrollToBottom', 'isNotReadyAnswer', 'notReadyText', 'emit', 'toast',
    `${compiled}
    return { latestHitToolLimit, continueOffered, continueTurn }`,
  )(
    computed, props, chat, chatVersion, sessionID, selectingSessionID, continuing, atBottom,
    projected, turn, latest, stoppedAtToolLimit, canContinue, applyTurn, () => 'req-continue-1',
    () => authority, () => true, scrollToBottom, () => false, () => '', emit, toast,
  )

  return { ...res, chat, continuing, atBottom, scrollToBottom, continueTurnApi, toast }
}

describe('AgentChat Continue from tool limit wiring', () => {
  it('wires the continue dock template and button copy to Continue from tool limit', () => {
    expect(chatSource).toContain('v-if="continueOffered"')
    expect(chatSource).toContain('@click="continueTurn"')
    expect(chatSource).toContain("'Continue from tool limit'")
  })

  it('offers Continue from tool limit for a tool_limit turn and invokes api.continueTurn', async () => {
    const state = emptyChatState('sess-1')
    applyTurn(state, {
      id: 'turn-1',
      sessionID: 'sess-1',
      actor: 'alice',
      status: 'completed',
      createdAt: '2026-12-12T17:00:00Z',
    })
    applyItems(state, [
      {
        id: 'u-1',
        seq: 1,
        sessionID: 'sess-1',
        turnID: 'turn-1',
        type: 'user_message',
        role: 'user',
        status: 'completed',
        content: 'Build an add-on',
        createdAt: '2026-12-12T17:00:00Z',
        updatedAt: '2026-12-12T17:00:00Z',
      },
      {
        id: 'm-1',
        seq: 2,
        sessionID: 'sess-1',
        turnID: 'turn-1',
        type: 'agent_message',
        role: 'assistant',
        phase: 'final',
        status: 'completed',
        content: '[stopped: reached the tool-call limit for one turn]',
        data: { stopReason: 'tool_limit' },
        createdAt: '2026-12-12T17:00:05Z',
        updatedAt: '2026-12-12T17:00:05Z',
      },
    ])

    const mounted = mountContinueLogic(state)
    expect(mounted.latestHitToolLimit.value).toBe(true)
    expect(mounted.continueOffered.value).toBe(true)

    await mounted.continueTurn()

    expect(mounted.continueTurnApi).toHaveBeenCalledWith('workspace-assistant', {
      sessionID: 'sess-1',
      turnID: 'turn-1',
      clientRequestID: 'req-continue-1',
    })
    expect(mounted.continuing.value).toBe(false)
    expect(mounted.atBottom.value).toBe(true)
    expect(mounted.scrollToBottom).toHaveBeenCalledTimes(1)
    expect(mounted.toast).not.toHaveBeenCalled()
    expect(mounted.continueOffered.value).toBe(false)
  })
})
