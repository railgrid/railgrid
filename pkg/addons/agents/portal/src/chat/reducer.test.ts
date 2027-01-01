import { describe, expect, it } from 'vitest'
import { isAITurnProgressActive } from '@portal/agentkit/conversation'
import type { Item, Request, SessionEvent, Turn } from '../types'
import { activeTurn, applyEvent, applyHistoryPage, applyItems, applyRequests, applySnapshot, attachmentsOf, availableCommandsOf, configOptionsOf, contentPartsOf, contextUsageOf, emptyChatState, latestTurn, oldestItemSeq, pendingRequests, project, skillsOf, uiArtifactsOf, type ChatState } from './reducer'

const S = 's1'
let seq = 0
const at = (n: number) => `2026-12-05T10:00:${String(n).padStart(2, '0')}Z`

function ev(type: string, data: unknown, extra: Partial<SessionEvent> = {}): SessionEvent {
  seq++
  return { sessionID: S, seq, type, data, createdAt: at(seq % 60), ...extra }
}

function turn(id: string, status: Turn['status'], extra: Partial<Turn> = {}): Turn {
  return { id, sessionID: S, actor: 'alice', status, createdAt: at(1), ...extra }
}

let itemSeq = 0
function item(id: string, turnID: string, type: string, status: string, extra: Partial<Item> = {}): Item {
  return { sessionID: S, seq: extra.seq ?? ++itemSeq, id, turnID, type, status, createdAt: at(2), updatedAt: at(2), ...extra }
}

function run(events: SessionEvent[], state: ChatState = emptyChatState(S)): ChatState {
  for (const e of events) applyEvent(state, e)
  return state
}

// The journal of one plain turn as the engine writes it: turn.started, the
// person's message, the streamed answer, usage, turn.completed.
function plainTurn(): SessionEvent[] {
  const m = item('m-t1-a', 't1', 'agent_message', 'in_progress', { role: 'assistant' })
  return [
    ev('turn.started', { turn: turn('t1', 'queued') }, { turnID: 't1' }),
    ev('item.completed', { item: item('in-t1', 't1', 'user_message', 'completed', { content: 'hello' }) }, { turnID: 't1', itemID: 'in-t1' }),
    ev('item.started', { item: m }, { turnID: 't1', itemID: m.id }),
    ev('item.delta', { delta: 'Hi ' }, { turnID: 't1', itemID: m.id }),
    ev('item.delta', { delta: 'there' }, { turnID: 't1', itemID: m.id }),
  ]
}

describe('reducer', () => {
  it('carries the attachment ids of a person\'s message to the rendered message', () => {
    seq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'queued') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-t1', 't1', 'user_message', 'completed', { content: 'see these', data: { attachments: ['att-a', 'att-b'], other: 1 } }) }, { turnID: 't1' }),
      ev('turn.started', { turn: turn('t2', 'queued', { createdAt: at(5) }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('in-t2', 't2', 'user_message', 'completed', { content: 'no files' }) }, { turnID: 't2' }),
    ])
    const users = project(state).filter(m => m.role === 'user')
    expect(users.map(m => [m.content, m.attachments])).toEqual([['see these', ['att-a', 'att-b']], ['no files', undefined]])
  })

  it('reads only string ids from data.attachments', () => {
    expect(attachmentsOf(item('x', 't', 'user_message', 'completed', { data: { attachments: ['a', 3, '', null, 'b'] } }))).toEqual(['a', 'b'])
    expect(attachmentsOf(item('x', 't', 'user_message', 'completed', { data: { attachments: 'a' } }))).toBeUndefined()
    expect(attachmentsOf(item('x', 't', 'user_message', 'completed', { data: null }))).toBeUndefined()
  })

  it('streams an answer and settles it', () => {
    seq = 0
    const state = run(plainTurn())
    let messages = project(state)
    expect(messages.map(m => [m.role, m.content])).toEqual([['user', 'hello'], ['assistant', 'Hi there']])
    expect(messages[1].streaming).toBe(true)
    expect(messages[1].progress?.status).toBe('pending')
    expect(activeTurn(state)?.id).toBe('t1')

    run([
      ev('item.completed', { item: item('m-t1-a', 't1', 'agent_message', 'completed', { seq: 2, content: 'Hi there!', phase: 'final' }) }, { turnID: 't1', itemID: 'm-t1-a' }),
      ev('usage', { usage: { inputTokens: 10, outputTokens: 3, usdMicros: 42 } }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 1200, usage: { inputTokens: 10, outputTokens: 3, usdMicros: 42 } }) }, { turnID: 't1' }),
    ], state)
    messages = project(state)
    expect(messages[1]).toMatchObject({ content: 'Hi there!', streaming: false, usage: { inputTokens: 10, outputTokens: 3, usdMicros: 42 } })
    expect(messages[1].progress).toMatchObject({ status: 'completed', durationMS: 1200 })
    expect(activeTurn(state)).toBeUndefined()
    expect(latestTurn(state)?.id).toBe('t1')
  })

  it('ignores events it already applied, so a resumed stream may overlap', () => {
    seq = 0
    const events = plainTurn()
    const state = run(events)
    const last = state.lastSeq
    run(events, state)
    expect(state.lastSeq).toBe(last)
    expect(project(state)[1].content).toBe('Hi there')
  })

  it('drops a delta that arrives after its item settled', () => {
    seq = 0
    const state = run(plainTurn())
    applyEvent(state, ev('item.completed', { item: item('m-t1-a', 't1', 'agent_message', 'completed', { seq: 2, content: 'Hi there' }) }, { itemID: 'm-t1-a' }))
    applyEvent(state, ev('item.delta', { delta: ' again' }, { itemID: 'm-t1-a' }))
    expect(project(state)[1].content).toBe('Hi there')
  })

  it('does not reopen a settled item on a replayed item.started', () => {
    seq = 0
    const state = emptyChatState(S)
    applyItems(state, [item('x', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'get' } })])
    applyEvent(state, ev('item.started', { item: item('x', 't1', 'tool_call', 'in_progress', { data: { callID: 'c1', name: 'get' } }) }))
    expect(project(state)[0].tools[0]).toMatchObject({ pending: false, result: 'ok' })
  })

  it('turns text before a tool call into commentary and keeps tools in the trace', () => {
    seq = 0
    itemSeq = 0
    const state = emptyChatState(S)
    applyEvent(state, ev('turn.started', { turn: turn('t1', 'running') }))
    applyItems(state, [
      item('in', 't1', 'user_message', 'completed', { content: 'list edges' }),
      item('m1', 't1', 'agent_message', 'completed', { content: 'Let me look.' }),
      item('tool', 't1', 'tool_call', 'completed', { content: '["a","b"]', data: { callID: 'c1', name: 'edges__list', arguments: '{"all":true}' } }),
      item('bad', 't1', 'tool_call', 'failed', { content: 'boom', data: { callID: 'c2', name: 'edges__get', error: true } }),
      item('m2', 't1', 'agent_message', 'in_progress', { content: 'There are two' }),
    ])
    const [, answer] = project(state)
    expect(answer.content).toBe('There are two')
    expect(answer.progress?.trace.map(b => b.kind)).toEqual(['commentary', 'tool', 'tool'])
    expect(answer.tools).toEqual([
      { id: 'c1', name: 'edges__list', args: '{"all":true}', result: '["a","b"]', error: undefined, pending: false },
      { id: 'c2', name: 'edges__get', args: '', result: 'boom', error: 'boom', pending: false },
    ])
  })

  it('keeps commentary-phase messages out of the answer', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applyItems(state, [
      item('m1', 't1', 'agent_message', 'completed', { content: 'thinking aloud', phase: 'commentary' }),
      item('m2', 't1', 'agent_message', 'completed', { content: 'done', phase: 'final' }),
    ])
    const [answer] = project(state)
    expect(answer.content).toBe('done')
    expect(answer.progress?.trace).toEqual([{ id: 'm1', kind: 'commentary', content: 'thinking aloud', createdAt: at(2) }])
  })

  it('shows a pending approval and then the decision', () => {
    seq = 0
    itemSeq = 0
    const req: Request = {
      id: 'q-t1-c1', sessionID: S, turnID: 't1', kind: 'approval', callID: 'c1', prompt: 'Allow github__merge?',
      payload: { tool: 'github__merge', callID: 'c1', args: { pr: 7 } }, state: 'pending', createdAt: at(3),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'merge it' }) }),
      ev('item.started', { item: item('q-q-t1-c1', 't1', 'approval', 'in_progress', { content: req.prompt, data: req }) }),
      ev('approval.requested', { request: req }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request: req }),
    ])
    let [, answer] = project(state)
    expect(answer.approval).toEqual({ turnID: 't1', runID: undefined, inboxID: 'q-t1-c1', kind: 'approval', tool: 'github__merge', args: '{"pr":7}' })
    expect(answer.progress?.status).toBe('waiting')
    expect(pendingRequests(state).map(r => r.id)).toEqual(['q-t1-c1'])

    const resolved: Request = { ...req, state: 'resolved', response: { approved: true }, resolvedBy: 'alice', resolvedAt: at(5) }
    run([
      ev('item.completed', { item: item('q-q-t1-c1', 't1', 'approval', 'completed', { seq: 3, content: req.prompt, data: resolved }) }),
      ev('approval.resolved', { request: resolved }),
      ev('turn.started', { turn: turn('t1', 'running') }),
    ], state)
    ;[, answer] = project(state)
    expect(answer.approval).toBeUndefined()
    expect(answer.progress?.trace).toContainEqual({ id: 'q-q-t1-c1', kind: 'permission', decision: 'approved', tool: 'github__merge', args: '{"pr":7}' })
    expect(pendingRequests(state)).toEqual([])
  })

  it('does not offer a request whose turn ended', () => {
    seq = 0
    itemSeq = 0
    const req: Request = { id: 'r1', sessionID: S, turnID: 't1', kind: 'approval', state: 'pending', payload: { tool: 'x' }, createdAt: at(1) }
    const state = run([
      ev('item.started', { item: item('q-r1', 't1', 'approval', 'in_progress', { data: req }) }),
      ev('turn.failed', { turn: turn('t1', 'failed', { error: { message: 'the turn failed: model down' } }) }),
    ])
    const [answer] = project(state)
    expect(answer.approval).toBeUndefined()
    expect(answer.error).toBe('the turn failed: model down')
    expect(answer.progress?.status).toBe('failed')
    expect(pendingRequests(state)).toEqual([])
  })

  it('splits the answer around a question the person answered', () => {
    seq = 0
    itemSeq = 0
    const req: Request = { id: 'q-t1-c9', sessionID: S, turnID: 't1', kind: 'input', prompt: 'Which branch?', state: 'pending', createdAt: at(3) }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'deploy' }) }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'I need to know one thing.' }) }),
      ev('item.started', { item: item('q-q-t1-c9', 't1', 'input', 'in_progress', { content: 'Which branch?', data: req }) }),
      ev('input.requested', { request: req }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request: req }),
    ])
    let messages = project(state)
    expect(messages[1].approval).toMatchObject({ kind: 'question', question: 'Which branch?', inboxID: 'q-t1-c9' })

    const answered: Request = { ...req, state: 'resolved', response: { answer: 'main' }, resolvedBy: 'alice', resolvedAt: at(9) }
    run([
      ev('item.completed', { item: item('q-q-t1-c9', 't1', 'input', 'completed', { seq: 4, content: 'Which branch?', data: answered }) }),
      ev('input.resolved', { request: answered }),
      ev('turn.started', { turn: turn('t1', 'running') }),
      ev('item.completed', { item: item('m2', 't1', 'agent_message', 'completed', { content: 'Deploying main.' }) }),
      ev('turn.completed', { turn: turn('t1', 'completed') }),
    ], state)
    messages = project(state)
    expect(messages.map(m => [m.role, m.content, m.questionPrompt ?? ''])).toEqual([
      ['user', 'deploy', ''],
      ['assistant', 'I need to know one thing.', ''],
      ['user', 'main', 'Which branch?'],
      ['assistant', 'Deploying main.', ''],
    ])
    expect(messages[1].progress?.status).toBe('completed')
    expect(messages[3].progress?.status).toBe('completed')
    expect(new Set(messages.map(m => m.id)).size).toBe(4)
  })

  it('normalizes structured multi-choice questions on both pending and resolved input items', () => {
    seq = 0
    itemSeq = 0
    const payload = {
      question: 'Which unit?\nTheme?',
      questions: [
        {
          id: 'unit',
          question: 'Which unit?',
          options: [
            { label: 'Fahrenheit', description: 'US standard' },
            { label: 'Celsius', description: 'Celsius' },
          ],
        },
        {
          prompt: 'Which theme?',
          options: [{ label: 'Light' }, { label: 'Dark' }],
        },
      ],
    }
    const req: Request = { id: 'q-t1-c10', sessionID: S, turnID: 't1', kind: 'input', prompt: payload.question, payload, state: 'pending', createdAt: at(3) }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'build weather app' }) }),
      ev('item.started', { item: item('q-q-t1-c10', 't1', 'input', 'in_progress', { content: payload.question, data: req }) }),
      ev('input.requested', { request: req }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request: req }),
    ])
    let messages = project(state)
    expect(messages[1].approval?.questions).toEqual([
      {
        id: 'unit',
        prompt: 'Which unit?',
        options: [
          { label: 'Fahrenheit', description: 'US standard' },
          { label: 'Celsius' },
        ],
      },
      {
        id: '1',
        prompt: 'Which theme?',
        options: [{ label: 'Light' }, { label: 'Dark' }],
      },
    ])

    const answered: Request = { ...req, state: 'resolved', response: { answer: '{"unit":"Celsius","1":null}' }, resolvedBy: 'alice', resolvedAt: at(9) }
    run([
      ev('item.completed', { item: item('q-q-t1-c10', 't1', 'input', 'completed', { seq: 4, content: payload.question, data: answered }) }),
      ev('input.resolved', { request: answered }),
    ], state)
    messages = project(state)
    const replyMsg = messages.find(m => m.questionPrompt !== undefined)
    expect(replyMsg?.questions).toEqual(messages[1].approval?.questions ?? [
      {
        id: 'unit',
        prompt: 'Which unit?',
        options: [
          { label: 'Fahrenheit', description: 'US standard' },
          { label: 'Celsius' },
        ],
      },
      {
        id: '1',
        prompt: 'Which theme?',
        options: [{ label: 'Light' }, { label: 'Dark' }],
      },
    ])
    expect(replyMsg?.content).toBe('{"unit":"Celsius","1":null}')
  })

  it('places steering messages chronologically before subsequent turn work', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'summarize' }) }),
      ev('turn.steered', { item: item('st', 't1', 'user_message', 'completed', { content: 'shorter please', data: { steer: true } }) }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'summarize', false],
      ['user', 'shorter please', true],
      ['assistant', '', false],
    ])
    expect(messages[2]).toMatchObject({ streaming: true, progress: { status: 'running' } })
  })

  it('splits a turn around a mid-turn steer so the steer renders before post-steer work and conclusion', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'investigate' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Checking logs first.', phase: 'commentary' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('r1', 't1', 'reasoning', 'completed', { content: 'Need recent errors.' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'read_logs' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'focus on auth only', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc2', 't1', 'tool_call', 'completed', { content: 'auth err', data: { callID: 'c2', name: 'read_auth' } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m2', 't1', 'agent_message', 'completed', { content: 'Found an auth bug.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 3200, usage: { inputTokens: 100, outputTokens: 25, usdMicros: 500 } }) }, { turnID: 't1' }),
    ])
    const messages = project(state, { runIDs: new Map([['t1', 'run-7']]) })
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'investigate', false],
      ['assistant', '', false],
      ['user', 'focus on auth only', true],
      ['assistant', 'Found an auth bug.', false],
    ])
    expect(messages[1].progress?.trace.map(b => b.kind)).toEqual(['commentary', 'reasoning', 'tool'])
    expect(messages[1].progress?.status).toBe('completed')
    expect(messages[1].progress?.durationMS).toBeUndefined()
    expect(messages[1].usage).toBeUndefined()
    expect(messages[2]).toMatchObject({ runID: 'run-7', actorID: 'alice', turnID: 't1', steer: true })
    expect(messages[3].progress?.trace.map(b => b.kind)).toEqual(['tool'])
    expect(messages[3].progress?.durationMS).toBe(3200)
    expect(messages[3].usage).toEqual({ inputTokens: 100, outputTokens: 25, usdMicros: 500 })
    expect(messages[3].streaming).toBe(false)
    expect(new Set(messages.map(m => m.id)).size).toBe(4)
  })

  it('omits empty pre-steer assistant segments before any assistant output both while running and after completion', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'summarize' }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'shorter', data: { steer: true } }) }, { turnID: 't1' }),
    ])
    const runningMessages = project(state)
    expect(runningMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'summarize', false],
      ['user', 'shorter', true],
      ['assistant', '', false],
    ])
    expect(runningMessages[2]).toMatchObject({ streaming: true, progress: { status: 'running' } })

    run([
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Short answer.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 900 }) }, { turnID: 't1' }),
    ], state)
    expect(project(state).map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'summarize', false],
      ['user', 'shorter', true],
      ['assistant', 'Short answer.', false],
    ])
    expect(project(state)[2].progress?.durationMS).toBe(900)
  })

  it('handles consecutive and separated multiple steers without empty assistant messages', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'start' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'step1' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'steer A', data: { steer: true } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st2', 't1', 'user_message', 'completed', { content: 'steer B', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc2', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c2', name: 'step2' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st3', 't1', 'user_message', 'completed', { content: 'steer C', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'All done.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'start', false],
      ['assistant', '', false],
      ['user', 'steer A', true],
      ['user', 'steer B', true],
      ['assistant', '', false],
      ['user', 'steer C', true],
      ['assistant', 'All done.', false],
    ])
    expect(messages[1].tools.map(t => t.id)).toEqual(['c1'])
    expect(messages[4].tools.map(t => t.id)).toEqual(['c2'])
    expect(new Set(messages.map(m => m.id)).size).toBe(7)
  })

  it('keeps pre-steer segment active without duplicating trailing Working headers and omits empty in_progress pre-steer messages', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'work' }) }, { turnID: 't1' }),
      ev('item.started', { item: item('tc1', 't1', 'tool_call', 'in_progress', { seq: 2, data: { callID: 'c1', name: 'run_cmd' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { seq: 3, content: 'pivot', data: { steer: true } }) }, { turnID: 't1' }),
    ])
    let messages = project(state)
    // Only the active pre-steer segment renders while trailing segment is empty.
    expect(messages.map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
    ])
    expect(messages[1].streaming).toBe(true)
    expect(messages[1].progress?.status).toBe('running')

    // Once the pre-steer tool settles while the turn is still running, the trailing Working segment appears.
    applyEvent(state, ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { seq: 2, content: 'done', data: { callID: 'c1', name: 'run_cmd' } }) }, { turnID: 't1' }))
    messages = project(state)
    expect(messages.map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
      ['assistant', false],
    ])
    expect(messages[1].streaming).toBe(false)
    expect(messages[1].progress?.status).toBe('completed')
    expect(messages[3]).toMatchObject({ streaming: true, progress: { status: 'running' } })

    // Verify waiting/stopping accuracy for pre-steer segments: running subagent stays 'running' while turn waits,
    // pending tool inherits 'waiting', and cancelRequested yields 'stopping'.
    seq = 0
    itemSeq = 0
    const waitingToolState = run([
      ev('turn.started', { turn: turn('t-wt', 'waiting') }, { turnID: 't-wt' }),
      ev('item.completed', { item: item('in-wt', 't-wt', 'user_message', 'completed', { seq: 1, content: 'run' }) }, { turnID: 't-wt' }),
      ev('item.started', { item: item('tc-wt', 't-wt', 'tool_call', 'in_progress', { seq: 2, data: { callID: 'c-wt', name: 'approve_me' } }) }, { turnID: 't-wt' }),
      ev('turn.steered', { item: item('st-wt', 't-wt', 'user_message', 'completed', { seq: 3, content: 'careful', data: { steer: true } }) }, { turnID: 't-wt' }),
    ])
    expect(project(waitingToolState)[1]).toMatchObject({ streaming: true, progress: { status: 'waiting' } })

    applyEvent(waitingToolState, ev('turn.running', { turn: turn('t-wt', 'running', { cancelRequested: true }) }, { turnID: 't-wt' }))
    expect(project(waitingToolState)[1]).toMatchObject({ streaming: true, progress: { status: 'stopping' } })

    // Empty in_progress pre-steer agent_message does not emit a blank pre-steer block.
    seq = 0
    itemSeq = 0
    const blankStreamState = run([
      ev('turn.started', { turn: turn('t-blank', 'running') }, { turnID: 't-blank' }),
      ev('item.completed', { item: item('in-b', 't-blank', 'user_message', 'completed', { seq: 1, content: 'hello' }) }, { turnID: 't-blank' }),
      ev('item.started', { item: item('m-empty', 't-blank', 'agent_message', 'in_progress', { seq: 2, content: '' }) }, { turnID: 't-blank' }),
      ev('turn.steered', { item: item('st-b', 't-blank', 'user_message', 'completed', { seq: 3, content: 'wait', data: { steer: true } }) }, { turnID: 't-blank' }),
    ])
    const blankMessages = project(blankStreamState)
    expect(blankMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'hello', false],
      ['user', 'wait', true],
      ['assistant', '', false],
    ])
    expect(blankMessages[2]).toMatchObject({ streaming: true, progress: { status: 'running' } })

    // Reasoning and subagent in-flight checks stay active (even if turn waits), show both segments once post-steer work arrives, and settle on completion.
    seq = 0
    itemSeq = 0
    const reasonState = run([
      ev('turn.started', { turn: turn('t-r', 'running') }, { turnID: 't-r' }),
      ev('item.completed', { item: item('in-r', 't-r', 'user_message', 'completed', { content: 'think' }) }, { turnID: 't-r' }),
      ev('item.started', { item: item('r1', 't-r', 'reasoning', 'in_progress', { seq: 2, content: 'Considering…' }) }, { turnID: 't-r' }),
      ev('turn.steered', { item: item('st-r', 't-r', 'user_message', 'completed', { seq: 3, content: 'keep it brief', data: { steer: true } }) }, { turnID: 't-r' }),
    ])
    expect(project(reasonState)[1]).toMatchObject({ streaming: true, progress: { status: 'running' } })
    applyEvent(reasonState, ev('item.completed', { item: item('r1', 't-r', 'reasoning', 'completed', { seq: 2, content: 'Done thinking.' }) }, { turnID: 't-r' }))
    expect(project(reasonState)[1]).toMatchObject({ streaming: false, progress: { status: 'completed' } })

    seq = 0
    itemSeq = 0
    const subState = run([
      ev('turn.started', { turn: turn('t2', 'running') }, { turnID: 't2' }),
      ev('item.completed', { item: item('in2', 't2', 'user_message', 'completed', { seq: 1, content: 'go' }) }, { turnID: 't2' }),
      ev('item.started', { item: item('sa1', 't2', 'subagent', 'in_progress', { seq: 2, data: { id: 'sub1', role: 'Helper', status: 'running' } }) }, { turnID: 't2' }),
      ev('turn.steered', { item: item('st2', 't2', 'user_message', 'completed', { seq: 3, content: 'also check X', data: { steer: true } }) }, { turnID: 't2' }),
    ])
    expect(project(subState).map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
    ])
    expect(project(subState)[1]).toMatchObject({ streaming: true, progress: { status: 'running' } })
    applyEvent(subState, ev('turn.waiting', { turn: turn('t2', 'waiting') }, { turnID: 't2' }))
    expect(project(subState)[1]).toMatchObject({ streaming: true, progress: { status: 'running' } })
    applyEvent(subState, ev('item.completed', { item: item('tc-post', 't2', 'tool_call', 'completed', { seq: 4, content: 'ok', data: { callID: 'c-post', name: 'check_x' } }) }, { turnID: 't2' }))
    const subWithPost = project(subState)
    expect(subWithPost.map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
      ['assistant', false],
    ])
    expect(subWithPost[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(subWithPost[1].progress?.startedAt).toBeUndefined()
    expect(subWithPost[1].progress?.runningSince).toBeUndefined()
    expect(subWithPost[1].progress?.durationMS).toBeUndefined()
    expect(subWithPost[1].progress?.focus).toBeUndefined()
    expect(subWithPost[1].progress?.trace[0]).toMatchObject({ kind: 'subagent', subagent: { id: 'sub1', status: 'running' } })
    expect(subWithPost[3]).toMatchObject({ streaming: true, progress: { status: 'waiting' } })
    expect(subWithPost.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    applyEvent(subState, ev('turn.completed', { turn: turn('t2', 'completed') }, { turnID: 't2' }))
    expect(project(subState)[1]).toMatchObject({ streaming: false, progress: { status: 'completed' } })
    expect(project(subState)[1].progress?.turnActive).toBeUndefined()
  })

  it('keeps at most one active progress header across steers with pending reasoning or parallel tools', () => {
    seq = 0
    itemSeq = 0
    const reasoningState = run([
      ev('turn.started', { turn: turn('t-dup-r', 'running', { startedAt: at(1), runningSince: at(1) }) }, { turnID: 't-dup-r' }),
      ev('item.completed', { item: item('in-dup-r', 't-dup-r', 'user_message', 'completed', { seq: 1, content: 'analyze discrepancies' }) }, { turnID: 't-dup-r' }),
      ev('item.completed', { item: item('tc-dup-1', 't-dup-r', 'tool_call', 'completed', { seq: 2, content: 'ok', data: { callID: 'c1', name: 'Read ChatMessage' } }) }, { turnID: 't-dup-r' }),
      ev('item.started', { item: item('r-dup-1', 't-dup-r', 'reasoning', 'in_progress', { seq: 0, content: 'Comparing API and harness', data: { afterSeq: 2 } }) }, { turnID: 't-dup-r' }),
      ev('turn.steered', { item: item('st-dup-1', 't-dup-r', 'user_message', 'completed', { seq: 3, content: 'happens for harness too', data: { steer: true } }) }, { turnID: 't-dup-r' }),
      ev('item.started', { item: item('tc-dup-2', 't-dup-r', 'tool_call', 'in_progress', { seq: 4, data: { callID: 'c2', name: 'check_parity' } }) }, { turnID: 't-dup-r' }),
      { sessionID: S, seq: ++seq, turnID: 't-dup-r', type: 'x.agents.focus', data: { focus: 'Checking provider usage and parity' }, createdAt: at(6) },
    ])
    const reasoningMsgs = project(reasoningState)
    expect(reasoningMsgs.map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
      ['assistant', false],
    ])
    expect(reasoningMsgs.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(reasoningMsgs[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(reasoningMsgs[1].progress?.startedAt).toBeUndefined()
    expect(reasoningMsgs[1].progress?.runningSince).toBeUndefined()
    expect(reasoningMsgs[1].progress?.durationMS).toBeUndefined()
    expect(reasoningMsgs[1].progress?.focus).toBeUndefined()
    expect(reasoningMsgs[3]).toMatchObject({
      streaming: true,
      progress: {
        status: 'running',
        startedAt: at(1),
        runningSince: at(1),
        focus: 'Checking provider usage and parity',
      },
    })

    // Parallel pending pre-steer tool also settles at segment level while keeping turnActive: true.
    seq = 0
    itemSeq = 0
    const parallelToolState = run([
      ev('turn.started', { turn: turn('t-dup-t', 'running', { startedAt: at(1), runningSince: at(1) }) }, { turnID: 't-dup-t' }),
      ev('item.completed', { item: item('in-dup-t', 't-dup-t', 'user_message', 'completed', { seq: 1, content: 'run both' }) }, { turnID: 't-dup-t' }),
      ev('item.started', { item: item('tc-par-1', 't-dup-t', 'tool_call', 'in_progress', { seq: 2, data: { callID: 'p1', name: 'slow_scan' } }) }, { turnID: 't-dup-t' }),
      ev('turn.steered', { item: item('st-par-1', 't-dup-t', 'user_message', 'completed', { seq: 3, content: 'also inspect tests', data: { steer: true } }) }, { turnID: 't-dup-t' }),
      ev('item.started', { item: item('tc-par-2', 't-dup-t', 'tool_call', 'in_progress', { seq: 4, data: { callID: 'p2', name: 'inspect_tests' } }) }, { turnID: 't-dup-t' }),
      { sessionID: S, seq: ++seq, turnID: 't-dup-t', type: 'x.agents.focus', data: { focus: 'Inspecting test suite' }, createdAt: at(6) },
    ])
    const parallelMsgs = project(parallelToolState)
    expect(parallelMsgs.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(parallelMsgs[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(parallelMsgs[1].progress?.startedAt).toBeUndefined()
    expect(parallelMsgs[1].progress?.runningSince).toBeUndefined()
    expect(parallelMsgs[1].progress?.durationMS).toBeUndefined()
    expect(parallelMsgs[1].progress?.focus).toBeUndefined()
    expect(parallelMsgs[1].tools[0].pending).toBe(true)
    expect(parallelMsgs[3]).toMatchObject({
      streaming: true,
      progress: {
        status: 'running',
        startedAt: at(1),
        runningSince: at(1),
        focus: 'Inspecting test suite',
      },
    })
  })

  it('suppresses empty trailing segment for post-steer update_focus meta tools and propagates focus, runningSince, and workedMS', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t-meta', 'running', { startedAt: at(1), runningSince: at(1), workedMS: 1000 }) }, { turnID: 't-meta' }),
      ev('item.completed', { item: item('in-meta', 't-meta', 'user_message', 'completed', { seq: 1, content: 'go' }) }, { turnID: 't-meta' }),
      ev('item.started', { item: item('tc-meta-1', 't-meta', 'tool_call', 'in_progress', { seq: 2, data: { callID: 'cm1', name: 'slow_cmd' } }) }, { turnID: 't-meta' }),
      ev('turn.steered', { item: item('st-meta', 't-meta', 'user_message', 'completed', { seq: 3, content: 'focus on tests', data: { steer: true } }) }, { turnID: 't-meta' }),
      ev('item.completed', { item: item('tc-meta-focus', 't-meta', 'tool_call', 'completed', { seq: 4, data: { callID: 'cmf', name: 'update_focus', arguments: JSON.stringify({ focus: 'Running targeted tests' }) } }) }, { turnID: 't-meta' }),
      ev('turn.running', { turn: turn('t-meta', 'running', { startedAt: at(1), runningSince: at(5), workedMS: 4500 }) }, { turnID: 't-meta' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, !!m.steer])).toEqual([
      ['user', false],
      ['assistant', false],
      ['user', true],
    ])
    expect(messages.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(messages[1]).toMatchObject({
      streaming: true,
      progress: {
        status: 'running',
        startedAt: at(1),
        runningSince: at(5),
        durationMS: 4500,
        focus: 'Running targeted tests',
      },
    })
  })

  it('keeps at most one active assistant segment across multiple steers with concurrent in-flight items', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t-multi', 'running', { startedAt: at(1), runningSince: at(1) }) }, { turnID: 't-multi' }),
      ev('item.completed', { item: item('in-m', 't-multi', 'user_message', 'completed', { seq: 1, content: 'start' }) }, { turnID: 't-multi' }),
      ev('item.started', { item: item('tc-m1', 't-multi', 'tool_call', 'in_progress', { seq: 2, data: { callID: 'm1', name: 'cmd_1' } }) }, { turnID: 't-multi' }),
      ev('turn.steered', { item: item('st-m1', 't-multi', 'user_message', 'completed', { seq: 3, content: 'steer 1', data: { steer: true } }) }, { turnID: 't-multi' }),
    ])
    let messages = project(state)
    expect(messages.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(messages[1].progress?.status).toBe('running')

    run([
      ev('item.started', { item: item('tc-m2', 't-multi', 'tool_call', 'in_progress', { seq: 4, data: { callID: 'm2', name: 'cmd_2' } }) }, { turnID: 't-multi' }),
      ev('turn.steered', { item: item('st-m2', 't-multi', 'user_message', 'completed', { seq: 5, content: 'steer 2', data: { steer: true } }) }, { turnID: 't-multi' }),
    ], state)
    messages = project(state)
    expect(messages.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(messages[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(messages[3]).toMatchObject({ streaming: true, progress: { status: 'running' } })

    applyEvent(state, ev('item.started', { item: item('tc-m3', 't-multi', 'tool_call', 'in_progress', { seq: 6, data: { callID: 'm3', name: 'cmd_3' } }) }, { turnID: 't-multi' }))
    messages = project(state)
    expect(messages.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(messages[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(messages[3]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(messages[5]).toMatchObject({ streaming: true, progress: { status: 'running' } })
  })

  it('settles pre-question segment when a resolved inline question is followed by post-question work', () => {
    seq = 0
    itemSeq = 0
    const req: Request = { id: 'q-mid', sessionID: S, turnID: 't-qm', kind: 'input', prompt: 'Which target?', state: 'pending', createdAt: at(3) }
    const answered: Request = { ...req, state: 'resolved', response: { answer: 'prod' }, resolvedBy: 'alice', resolvedAt: at(4) }
    const state = run([
      ev('turn.started', { turn: turn('t-qm', 'running', { startedAt: at(1), runningSince: at(1) }) }, { turnID: 't-qm' }),
      ev('item.completed', { item: item('in-qm', 't-qm', 'user_message', 'completed', { seq: 1, content: 'deploy' }) }, { turnID: 't-qm' }),
      ev('item.started', { item: item('sa-qm', 't-qm', 'subagent', 'in_progress', { seq: 2, data: { id: 'sub-qm', role: 'Preflight', status: 'running' } }) }, { turnID: 't-qm' }),
      ev('item.completed', { item: item('in-q-mid', 't-qm', 'input', 'completed', { seq: 3, content: 'Which target?', data: answered }) }, { turnID: 't-qm' }),
      ev('item.started', { item: item('tc-qm-post', 't-qm', 'tool_call', 'in_progress', { seq: 4, data: { callID: 'cpq', name: 'rollout' } }) }, { turnID: 't-qm' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.questionPrompt ?? ''])).toEqual([
      ['user', ''],
      ['assistant', ''],
      ['user', 'Which target?'],
      ['assistant', ''],
    ])
    expect(messages.filter(m => m.role === 'assistant' && isAITurnProgressActive(m.progress?.status))).toHaveLength(1)
    expect(messages[1]).toMatchObject({ streaming: false, progress: { status: 'completed', turnActive: true } })
    expect(messages[1].progress?.startedAt).toBeUndefined()
    expect(messages[1].progress?.focus).toBeUndefined()
    expect(messages[3]).toMatchObject({ streaming: true, progress: { status: 'running', startedAt: at(1), runningSince: at(1) } })
  })

  it('places trailing late steers before a lower-seq concluding agent_message (both explicit final phase and omitted phase)', () => {
    seq = 0
    itemSeq = 0
    const finalPhaseState = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { seq: 1, content: 'hello' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { seq: 2, content: 'ok', data: { callID: 'c1', name: 'search' } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { seq: 3, content: 'Draft note.', phase: 'commentary' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m2', 't1', 'agent_message', 'completed', { seq: 4, content: 'Final answer.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { seq: 5, content: 'late steer 1', data: { steer: true } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st2', 't1', 'user_message', 'completed', { seq: 6, content: 'late steer 2', data: { steer: true } }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 1500, usage: { inputTokens: 10, outputTokens: 5, usdMicros: 100 } }) }, { turnID: 't1' }),
    ])
    const finalMessages = project(finalPhaseState)
    expect(finalMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'hello', false],
      ['assistant', '', false],
      ['user', 'late steer 1', true],
      ['user', 'late steer 2', true],
      ['assistant', 'Final answer.', false],
    ])
    expect(finalMessages[1].progress?.trace.map(b => b.kind)).toEqual(['tool', 'commentary'])
    expect(finalMessages[4]).toMatchObject({
      streaming: false,
      progress: { durationMS: 1500, status: 'completed' },
      usage: { inputTokens: 10, outputTokens: 5, usdMicros: 100 },
    })

    // Omitted phase on completed turn (e.g. model runtime without phase field).
    seq = 0
    itemSeq = 0
    const omittedPhaseState = run([
      ev('turn.started', { turn: turn('t2', 'running') }, { turnID: 't2' }),
      ev('item.completed', { item: item('in2', 't2', 'user_message', 'completed', { seq: 1, content: 'ask' }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('m-pre', 't2', 'agent_message', 'completed', { seq: 2, content: 'First thought.' }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('m-end', 't2', 'agent_message', 'completed', { seq: 3, content: 'Concluding answer.' }) }, { turnID: 't2' }),
      ev('turn.steered', { item: item('st-late', 't2', 'user_message', 'completed', { seq: 4, content: 'also note this', data: { steer: true } }) }, { turnID: 't2' }),
      ev('turn.completed', { turn: turn('t2', 'completed', { workedMS: 800 }) }, { turnID: 't2' }),
    ])
    const omittedMessages = project(omittedPhaseState)
    expect(omittedMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'ask', false],
      ['assistant', '', false],
      ['user', 'also note this', true],
      ['assistant', 'Concluding answer.', false],
    ])
    expect(omittedMessages[1].progress?.trace).toEqual([{ id: 'm-pre', kind: 'commentary', content: 'First thought.', createdAt: at(2) }])
    expect(omittedMessages[3].progress?.durationMS).toBe(800)
  })

  it('ignores non-visible items after a late steer so the concluding answer still renders after the steer', () => {
    seq = 0
    itemSeq = 0
    const canceledReq: Request = {
      id: 'ap-cancel', sessionID: S, turnID: 't1', kind: 'approval', callID: 'c-cancel',
      payload: { tool: 'bash', args: { cmd: 'ls' } }, state: 'canceled', createdAt: at(10),
    }
    const pendingReq: Request = {
      id: 'ap-stale', sessionID: S, turnID: 't1', kind: 'approval', callID: 'c-stale',
      payload: { tool: 'bash', args: { cmd: 'pwd' } }, state: 'pending', createdAt: at(11),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { seq: 1, content: 'check' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('sa-root', 't1', 'subagent', 'completed', { seq: 2, data: { id: 'root', role: 'Root', status: 'completed' } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m-final', 't1', 'agent_message', 'completed', { seq: 3, content: 'Conclusion.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { seq: 4, content: 'late note', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('r-blank', 't1', 'reasoning', 'completed', { seq: 5, content: '   \n\t  ' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m-empty', 't1', 'agent_message', 'completed', { seq: 6, content: '' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('n-empty', 't1', 'notice', 'completed', { seq: 7, content: '' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('sa-child', 't1', 'subagent', 'completed', { seq: 8, data: { id: 'child', parentSubagentID: 'root', role: 'Child', status: 'completed' } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('ap-c', 't1', 'approval', 'completed', { seq: 9, data: canceledReq }) }, { turnID: 't1' }),
      ev('item.started', { item: item('ap-p', 't1', 'approval', 'in_progress', { seq: 10, data: pendingReq }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 2100, usage: { inputTokens: 30, outputTokens: 12, usdMicros: 75 } }) }, { turnID: 't1' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'check', false],
      ['assistant', '', false],
      ['user', 'late note', true],
      ['assistant', 'Conclusion.', false],
    ])
    expect(messages[1].progress?.trace.map(b => b.kind)).toEqual(['subagent'])
    expect(messages[3]).toMatchObject({
      streaming: false,
      progress: { durationMS: 2100, status: 'completed' },
      usage: { inputTokens: 30, outputTokens: 12, usdMicros: 75 },
    })
  })

  it('omits empty trailing assistant row on tool-only completed turn with trailing steer and preserves duration, usage, plan, and mode', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { seq: 1, content: 'run check' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { seq: 2, content: 'ok', data: { callID: 'c1', name: 'check' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { seq: 3, content: 'late steer', data: { steer: true } }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 1400, usage: { inputTokens: 50, outputTokens: 10, usdMicros: 200 } }) }, { turnID: 't1' }),
    ])
    state.plans.set('t1', { steps: [{ content: 'Run check', status: 'completed' }] })
    state.modes.set('t1', 'plan')
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'run check', false],
      ['assistant', '', false],
      ['user', 'late steer', true],
    ])
    expect(messages[1]).toMatchObject({
      progress: {
        status: 'completed',
        durationMS: 1400,
        plan: { steps: [{ content: 'Run check', status: 'completed' }] },
        mode: 'plan',
      },
      usage: { inputTokens: 50, outputTokens: 10, usdMicros: 200 },
    })
  })

  it('carries a pending approval across a steer onto the active trailing segment', () => {
    seq = 0
    itemSeq = 0
    const req: Request = {
      id: 'req-1', sessionID: S, turnID: 't1', kind: 'approval', callID: 'c1',
      payload: { tool: 'bash', args: { cmd: 'rm tmp' } }, state: 'pending', createdAt: at(3),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'clean up' }) }, { turnID: 't1' }),
      ev('item.started', { item: item('ap1', 't1', 'approval', 'in_progress', { data: req }) }, { turnID: 't1' }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request: req }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'only old logs', data: { steer: true } }) }, { turnID: 't1' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'clean up', false],
      ['user', 'only old logs', true],
      ['assistant', '', false],
    ])
    expect(messages[2].approval).toMatchObject({ inboxID: 'req-1', kind: 'approval', tool: 'bash' })
  })

  it('renders interrupted and failed outcomes after a steer', () => {
    seq = 0
    itemSeq = 0
    const failedState = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'deploy' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'build' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'skip canary', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc2', 't1', 'tool_call', 'failed', { content: 'boom', data: { callID: 'c2', name: 'push', error: true } }) }, { turnID: 't1' }),
      ev('turn.failed', { turn: turn('t1', 'failed', { error: { message: 'push failed' } }) }, { turnID: 't1' }),
    ])
    const failedMessages = project(failedState)
    expect(failedMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'deploy', false],
      ['assistant', '', false],
      ['user', 'skip canary', true],
      ['assistant', '', false],
    ])
    expect(failedMessages[1].progress?.status).toBe('completed')
    expect(failedMessages[3].progress?.status).toBe('failed')
    expect(failedMessages[3].error).toBe('push failed')

    // Failed with no post-steer items still renders the failure after the steer.
    seq = 0
    itemSeq = 0
    const failedNoPostState = run([
      ev('turn.started', { turn: turn('t2', 'running') }, { turnID: 't2' }),
      ev('item.completed', { item: item('in2', 't2', 'user_message', 'completed', { content: 'deploy' }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('tc3', 't2', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c3', name: 'build' } }) }, { turnID: 't2' }),
      ev('turn.steered', { item: item('st2', 't2', 'user_message', 'completed', { content: 'abort now', data: { steer: true } }) }, { turnID: 't2' }),
      ev('turn.failed', { turn: turn('t2', 'failed', { error: { message: 'network error' } }) }, { turnID: 't2' }),
    ])
    const failedNoPostMessages = project(failedNoPostState)
    expect(failedNoPostMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'deploy', false],
      ['assistant', '', false],
      ['user', 'abort now', true],
      ['assistant', '', false],
    ])
    expect(failedNoPostMessages[1].progress?.status).toBe('completed')
    expect(failedNoPostMessages[3].progress?.status).toBe('failed')
    expect(failedNoPostMessages[3].error).toBe('network error')

    // Interrupted with no post-steer items still renders the stopped outcome after the steer.
    seq = 0
    itemSeq = 0
    const interruptedState = run([
      ev('turn.started', { turn: turn('t3', 'running') }, { turnID: 't3' }),
      ev('item.completed', { item: item('in3', 't3', 'user_message', 'completed', { content: 'scan' }) }, { turnID: 't3' }),
      ev('item.completed', { item: item('tc4', 't3', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c4', name: 'scan' } }) }, { turnID: 't3' }),
      ev('turn.steered', { item: item('st3', 't3', 'user_message', 'completed', { content: 'stop soon', data: { steer: true } }) }, { turnID: 't3' }),
      ev('turn.interrupted', { turn: turn('t3', 'interrupted') }, { turnID: 't3' }),
    ])
    const interruptedMessages = project(interruptedState)
    expect(interruptedMessages.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'scan', false],
      ['assistant', '', false],
      ['user', 'stop soon', true],
      ['assistant', '', false],
    ])
    expect(interruptedMessages[1].progress?.status).toBe('completed')
    expect(interruptedMessages[3].progress?.status).toBe('interrupted')
  })

  it('interleaves steers and resolved question replies chronologically in the same turn', () => {
    seq = 0
    itemSeq = 0
    const req: Request = { id: 'q1', sessionID: S, turnID: 't1', kind: 'input', prompt: 'Which env?', state: 'pending', createdAt: at(4) }
    const answered: Request = { ...req, state: 'resolved', response: { answer: 'staging' }, resolvedBy: 'alice', resolvedAt: at(6) }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'deploy' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'inspect' } }) }, { turnID: 't1' }),
      ev('turn.steered', { item: item('st1', 't1', 'user_message', 'completed', { content: 'dry run first', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Need target env.' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-q1', 't1', 'input', 'completed', { content: 'Which env?', data: answered }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m2', 't1', 'agent_message', 'completed', { content: 'Dry run done on staging.', phase: 'final' }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ])
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, !!m.steer, m.questionPrompt ?? ''])).toEqual([
      ['user', 'deploy', false, ''],
      ['assistant', '', false, ''],
      ['user', 'dry run first', true, ''],
      ['assistant', 'Need target env.', false, ''],
      ['user', 'staging', false, 'Which env?'],
      ['assistant', 'Dry run done on staging.', false, ''],
    ])
  })

  it('drops empty trailing assistant row on a completed turn ending with an answered question and moves duration, usage, plan, and mode onto the pre-question message', () => {
    seq = 0
    itemSeq = 0
    const req: Request = { id: 'q-end', sessionID: S, turnID: 't1', kind: 'input', prompt: 'Proceed?', state: 'pending', createdAt: at(3) }
    const answered: Request = { ...req, state: 'resolved', response: { answer: 'no' }, resolvedBy: 'alice', resolvedAt: at(4) }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in', 't1', 'user_message', 'completed', { content: 'delete old data' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Should I delete the archive?' }) }, { turnID: 't1' }),
      ev('input.resolved', { request: answered }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-q-end', 't1', 'input', 'completed', { content: 'Proceed?', data: answered }) }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 1800, usage: { inputTokens: 60, outputTokens: 15, usdMicros: 300 } }) }, { turnID: 't1' }),
    ])
    state.plans.set('t1', { steps: [{ content: 'Ask confirmation', status: 'completed' }] })
    state.modes.set('t1', 'plan')
    const messages = project(state)
    expect(messages.map(m => [m.role, m.content, m.questionPrompt ?? ''])).toEqual([
      ['user', 'delete old data', ''],
      ['assistant', 'Should I delete the archive?', ''],
      ['user', 'no', 'Proceed?'],
    ])
    expect(messages[1]).toMatchObject({
      streaming: false,
      progress: {
        status: 'completed',
        durationMS: 1800,
        plan: { steps: [{ content: 'Ask confirmation', status: 'completed' }] },
        mode: 'plan',
      },
      usage: { inputTokens: 60, outputTokens: 15, usdMicros: 300 },
    })
  })

  it('orders turns by their first item and shows an interrupted one', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running', { createdAt: at(1) }) }),
      ev('item.completed', { item: item('a', 't1', 'user_message', 'completed', { content: 'one' }) }),
      ev('turn.interrupted', { turn: turn('t1', 'interrupted', { createdAt: at(1) }) }),
      ev('turn.started', { turn: turn('t2', 'running', { createdAt: at(4), parentTurnID: 't1' }) }),
      ev('item.completed', { item: item('b', 't2', 'user_message', 'completed', { content: 'two' }) }),
    ])
    const messages = project(state)
    expect(messages.map(m => m.content)).toEqual(['one', '', 'two', ''])
    expect(messages[1].progress?.status).toBe('interrupted')
    expect(messages[3].progress?.status).toBe('running')
    expect(latestTurn(state)?.id).toBe('t2')
  })

  it('shows stopping while a cancel is requested', () => {
    seq = 0
    const state = run([ev('turn.started', { turn: turn('t1', 'running', { cancelRequested: true }) })])
    expect(project(state)[0].progress?.status).toBe('stopping')
  })

  it('ignores events of another session and unknown types', () => {
    seq = 0
    const state = emptyChatState(S)
    applyEvent(state, ev('turn.started', { turn: turn('t9', 'running') }, { sessionID: 'other' }))
    applyEvent(state, ev('x.agents.something', { anything: true }))
    expect(state.turns.size).toBe(0)
    expect(state.lastSeq).toBe(2)
  })

  it('records the session title from session.updated', () => {
    seq = 0
    const state = run([ev('session.updated', { session: { id: S, title: 'Deploys', createdBy: 'a', visibility: 'shared', eventSeq: 1, itemSeq: 0, createdAt: at(1), updatedAt: at(1) } })])
    expect(state.session?.title).toBe('Deploys')
  })

  it('reads a harness permission prompt and a multi-question payload', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applyEvent(state, { sessionID: S, seq: 1, type: 'turn.waiting', data: { turn: turn('t1', 'waiting') }, createdAt: at(1) })
    const gate: Request = { id: 'g', sessionID: S, turnID: 't1', kind: 'approval', state: 'pending', payload: { tool: 'Bash', input: 'ls -la' }, createdAt: at(1) }
    applyItems(state, [item('q-g', 't1', 'approval', 'in_progress', { data: gate })])
    expect(project(state)[0].approval).toMatchObject({ tool: 'Bash', args: 'ls -la' })

    const question: Request = {
      id: 'q', sessionID: S, turnID: 't1', kind: 'input', state: 'pending', prompt: 'Pick',
      payload: { question: 'Pick', questions: [{ id: 'a', prompt: 'Branch?', options: [{ label: 'main' }] }, { id: 'b', prompt: 'Tag?' }, { bad: true }] },
      createdAt: at(2),
    }
    applyItems(state, [item('q-q', 't1', 'input', 'in_progress', { data: question })])
    expect(project(state)[0].approval).toMatchObject({ kind: 'question', questions: [{ id: 'a', prompt: 'Branch?', options: [{ label: 'main' }] }, { id: 'b', prompt: 'Tag?' }] })
  })

  it('links turns to the runs that started them', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applyItems(state, [item('in', 't1', 'user_message', 'completed', { content: 'scheduled task' })])
    const messages = project(state, { runIDs: new Map([['t1', 'run-42']]) })
    expect(messages.every(m => m.runID === 'run-42')).toBe(true)
  })

  it('hydrates completed turns, usage, duration, and eventSeq from snapshot', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      session: {
        id: S, createdBy: 'alice', visibility: 'private', eventSeq: 120, itemSeq: 2, createdAt: at(1), updatedAt: at(5),
      },
      items: [
        item('in-1', 't1', 'user_message', 'completed', { content: 'check' }),
        item('out-1', 't1', 'agent_message', 'completed', { content: 'all good', phase: 'final' }),
      ],
      turns: [
        turn('t1', 'completed', { workedMS: 2450, usage: { inputTokens: 800, outputTokens: 90, usdMicros: 0 } }),
      ],
      requests: [],
      eventSeq: 120,
    })
    expect(state.lastSeq).toBe(120)
    expect(activeTurn(state)).toBeUndefined()
    const msgs = project(state)
    expect(msgs[1]).toMatchObject({
      content: 'all good',
      streaming: false,
      usage: { inputTokens: 800, outputTokens: 90 },
      progress: { status: 'completed', durationMS: 2450 },
    })
    // Replaying or receiving stale non-terminal turn update after snapshot never flips activeTurn back on.
    applyEvent(state, { sessionID: S, seq: 121, type: 'turn.started', turnID: 't1', data: { turn: turn('t1', 'running') }, createdAt: at(6) })
    expect(activeTurn(state)).toBeUndefined()
  })

  it('prepends older history pages via applyHistoryPage without modifying lastSeq', () => {
    itemSeq = 10
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('in-2', 't2', 'user_message', 'completed', { seq: 11, content: 'Newer' }),
        item('out-2', 't2', 'agent_message', 'completed', { seq: 12, content: 'Newer reply', phase: 'final' }),
      ],
      turns: [turn('t2', 'completed')],
      requests: [],
      eventSeq: 40,
    })
    expect(oldestItemSeq(state)).toBe(11)

    applyHistoryPage(state, {
      items: [
        item('in-1', 't1', 'user_message', 'completed', { seq: 9, content: 'Older' }),
        item('out-1', 't1', 'agent_message', 'completed', { seq: 10, content: 'Older reply', phase: 'final' }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 88,
    })
    expect(oldestItemSeq(state)).toBe(9)
    expect(state.lastSeq).toBe(40)
    expect(project(state).map(m => m.content)).toEqual(['Older', 'Older reply', 'Newer', 'Newer reply'])
  })

  it('extracts deduplicated data.skills (max 8) onto projected user messages', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('in-1', 't1', 'user_message', 'completed', {
          content: '',
          data: { skills: [' workspace:deploy ', 'workspace:deploy', '', 'system:build-app', 's3', 's4', 's5', 's6', 's7', 's8', 's9'] },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 1,
    })
    expect(skillsOf(state.items.get('in-1')!)).toEqual(['workspace:deploy', 'system:build-app', 's3', 's4', 's5', 's6', 's7', 's8'])
    const msgs = project(state)
    expect(msgs[0].role).toBe('user')
    expect(msgs[0].skills).toEqual(['workspace:deploy', 'system:build-app', 's3', 's4', 's5', 's6', 's7', 's8'])
  })

  it('extracts inline data.contentParts onto projected user messages', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('in-1', 't1', 'user_message', 'completed', {
          content: 'how does grill-me work?',
          data: {
            skills: ['system:grill-me'],
            contentParts: [
              { type: 'text', text: 'how does ' },
              { type: 'skill', skillID: ' system:grill-me ' },
              { type: 'text', text: ' work?' },
              { type: 'attachment', attachment: { id: 'ignored' } },
            ],
          },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 1,
    })
    expect(contentPartsOf(state.items.get('in-1')!)).toEqual([
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: 'system:grill-me' },
      { type: 'text', text: ' work?' },
    ])
    const msgs = project(state)
    expect(msgs[0].contentParts).toEqual([
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: 'system:grill-me' },
      { type: 'text', text: ' work?' },
    ])
  })

  it('extracts inline quote contentParts onto projected user messages', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('in-quote-1', 't1', 'user_message', 'completed', {
          content: 'Why "Gemini 4 Carbon"?',
          data: {
            contentParts: [
              { type: 'text', text: 'Why ' },
              { type: 'quote', text: '  Gemini 4 Carbon  ' },
              { type: 'text', text: '?' },
            ],
          },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 1,
    })
    expect(contentPartsOf(state.items.get('in-quote-1')!)).toEqual([
      { type: 'text', text: 'Why ' },
      { type: 'quote', text: 'Gemini 4 Carbon' },
      { type: 'text', text: '?' },
    ])
    const msgs = project(state)
    expect(msgs[0].contentParts).toEqual([
      { type: 'text', text: 'Why ' },
      { type: 'quote', text: 'Gemini 4 Carbon' },
      { type: 'text', text: '?' },
    ])

    // Labeled quote parts preserve label, source, and leading tabs on TSV corner cells.
    applySnapshot(state, {
      items: [
        item('in-quote-2', 't1', 'user_message', 'completed', {
          content: 'Check totals',
          data: {
            contentParts: [
              {
                type: 'quote',
                text: '\n\tQ1\tQ2\nRev\t10\t20\n',
                label: '  Revenue!A1:C2  ',
                source: '  FY27 Model · 2×3 cells  ',
              },
            ],
          },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 2,
    })
    expect(contentPartsOf(state.items.get('in-quote-2')!)).toEqual([
      {
        type: 'quote',
        text: '\tQ1\tQ2\nRev\t10\t20',
        label: 'Revenue!A1:C2',
        source: 'FY27 Model · 2×3 cells',
      },
    ])
  })

  it('extracts non-plan inline command contentParts onto projected user messages and parses command inputHint', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('in-cmd-1', 't1', 'user_message', 'completed', {
          content: '/grill-me design auth',
          data: {
            contentParts: [
              { type: 'command', commandID: 'plan', label: 'plan' },
              { type: 'command', commandID: '/plan', label: 'plan' },
              { type: 'command', commandID: '///', label: '///' },
              { type: 'command', commandID: 'bad cmd', label: 'bad cmd' },
              { type: 'command', commandID: 'bad\u0000cmd', label: 'bad' },
              { type: 'command', commandID: 'a'.repeat(65), label: 'too-long' },
              { type: 'command', commandID: ' /grill-me ', label: ' grill-me ' },
              { type: 'command', commandID: 'compact', label: 'compact' },
              { type: 'text', text: ' design auth' },
            ],
          },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      events: [
        {
          seq: 2,
          sessionID: S,
          type: 'x.agents.available_commands',
          createdAt: '2026-12-01T00:00:00Z',
          data: {
            commands: [
              { name: '/grill-me', description: 'Interview me', inputHint: 'topic' },
            ],
          },
        },
      ],
      eventSeq: 2,
    })
    expect(contentPartsOf(state.items.get('in-cmd-1')!)).toEqual([
      { type: 'command', commandID: 'grill-me', label: 'grill-me' },
      { type: 'text', text: ' design auth' },
    ])
    const msgs = project(state)
    expect(msgs[0].contentParts).toEqual([
      { type: 'command', commandID: 'grill-me', label: 'grill-me' },
      { type: 'text', text: ' design auth' },
    ])
    expect(availableCommandsOf(state)).toEqual([
      { name: 'grill-me', description: 'Interview me', inputHint: 'topic' },
    ])
  })

  it('extracts settled render_ui tool receipts and deduplicates updated mocks by id', () => {
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      items: [
        item('msg-1', 't1', 'agent_message', 'completed', {
          phase: 'commentary',
          data: {
            toolCalls: [
              { id: 'c1', name: 'render_ui', arguments: '{}' },
              { id: 'c2', name: 'render_ui', arguments: '{}' },
            ],
          },
        }),
        item('tool-1', 't1', 'tool_call', 'completed', {
          seq: 2,
          content: 'Rendered v1',
          data: {
            callID: 'c1',
            name: 'render_ui',
            ui: { id: 'checkout', title: 'Checkout v1', placement: 'workbench', html: '<div>v1</div>' },
          },
        }),
        item('tool-2', 't1', 'tool_call', 'completed', {
          seq: 3,
          content: 'Rendered v2',
          data: {
            callID: 'c2',
            name: 'render_ui',
            ui: { id: 'checkout', title: 'Checkout v2', placement: 'workbench', summary: 'Updated flow', html: '<div>v2</div>' },
          },
        }),
        item('tool-3', 't1', 'tool_call', 'failed', {
          seq: 4,
          content: 'too large',
          data: {
            callID: 'c3',
            name: 'render_ui',
            error: true,
            ui: { id: 'broken', title: 'Broken', placement: 'inline', html: '<div>bad</div>' },
          },
        }),
        item('tool-4', 't1', 'tool_call', 'completed', {
          seq: 5,
          content: 'Rendered default',
          data: {
            callID: 'c4',
            name: 'render_ui',
            ui: { id: 'defaulted', title: 'Defaulted', html: '<div>default</div>' },
          },
        }),
        item('tool-5', 't1', 'tool_call', 'completed', {
          seq: 6,
          content: 'Rendered inline',
          data: {
            callID: 'c5',
            name: 'render_ui',
            ui: { id: 'sparkline', title: 'Sparkline', placement: 'inline', html: '<svg/>' },
          },
        }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 6,
    })

    const artifacts = uiArtifactsOf(state)
    expect(artifacts.map(a => ({ id: a.id, placement: a.placement, itemID: a.itemID }))).toEqual([
      { id: 'sparkline', placement: 'inline', itemID: 'tool-5' },
      { id: 'defaulted', placement: 'workbench', itemID: 'tool-4' },
      { id: 'checkout', placement: 'workbench', itemID: 'tool-2' },
    ])
    expect(artifacts.find(a => a.id === 'checkout')).toEqual({
      itemID: 'tool-2',
      seq: 3,
      id: 'checkout',
      title: 'Checkout v2',
      placement: 'workbench',
      summary: 'Updated flow',
      html: '<div>v2</div>',
    })
  })

  it('projects running progress on turn.started and transitions queued/waiting via turn.running without reviving completed turns', () => {
    seq = 0
    itemSeq = 0
    const startedRunning = run([
      ev('turn.started', { turn: turn('t0', 'running', { revision: 3, startedAt: at(1) }) }, { turnID: 't0' }),
    ])
    expect(activeTurn(startedRunning)?.status).toBe('running')
    expect(project(startedRunning)[0].progress?.status).toBe('running')

    const state = run([
      ev('turn.started', { turn: turn('t1', 'queued', { revision: 1 }) }, { turnID: 't1' }),
    ])
    expect(project(state)[0].progress?.status).toBe('pending')

    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 3, startedAt: at(2) }) }, { turnID: 't1' }))
    expect(activeTurn(state)?.status).toBe('running')
    expect(project(state)[0].progress?.status).toBe('running')

    applyEvent(state, ev('turn.waiting', { turn: turn('t1', 'waiting', { revision: 4 }) }, { turnID: 't1' }))
    expect(project(state)[0].progress?.status).toBe('waiting')

    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 6 }) }, { turnID: 't1' }))
    expect(activeTurn(state)?.status).toBe('running')
    expect(project(state)[0].progress?.status).toBe('running')

    applyEvent(state, ev('turn.completed', { turn: turn('t1', 'completed', { revision: 7, workedMS: 500 }) }, { turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()
    expect(project(state)[0].progress?.status).toBe('completed')

    // Stale turn.running after terminal completion does not revive the turn.
    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 5 }) }, { turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()
    expect(project(state)[0].progress?.status).toBe('completed')
  })

  it('propagates item.data.stopReason onto the projected assistant message', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', {
        item: {
          id: 'u1', seq: ++itemSeq, sessionID: 's1', turnID: 't1',
          type: 'user_message', role: 'user', status: 'completed', content: 'Build an app', createdAt: at(1),
        },
      }),
      ev('item.completed', {
        item: {
          id: 'm1', seq: ++itemSeq, sessionID: 's1', turnID: 't1',
          type: 'agent_message', role: 'assistant', phase: 'final', status: 'completed',
          content: '[stopped: reached the tool-call limit for one turn]',
          data: { stopReason: 'tool_limit' },
          createdAt: at(2),
        },
      }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ])

    const projected = project(state)
    expect(projected[1].stopReason).toBe('tool_limit')
  })

  it('projects reasoning items into the trace in chronological order and omits blank reasoning', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Inspect the repo' }) }),
      ev('item.started', { item: item('r1', 't1', 'reasoning', 'in_progress', { content: 'First ' }) }),
      ev('item.delta', { delta: 'thought.' }, { turnID: 't1', itemID: 'r1' }),
      ev('item.completed', { item: item('r1', 't1', 'reasoning', 'completed', { content: 'First thought.' }) }),
      ev('item.completed', { item: item('r-empty', 't1', 'reasoning', 'completed', { content: '   \n  ' }) }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'read_file' } }) }),
      ev('item.started', { item: item('r2', 't1', 'reasoning', 'in_progress', { content: 'Second ' }) }),
      ev('item.delta', { delta: 'thought.' }, { turnID: 't1', itemID: 'r2' }),
    ])

    let [, answer] = project(state)
    expect(answer.progress?.trace.map(b => b.kind)).toEqual(['reasoning', 'tool', 'reasoning'])
    expect(answer.progress?.trace[0]).toMatchObject({ id: 'r1', kind: 'reasoning', content: 'First thought.' })
    expect((answer.progress?.trace[0] as { pending?: boolean }).pending).toBeUndefined()
    expect(answer.progress?.trace[2]).toMatchObject({ id: 'r2', kind: 'reasoning', content: 'Second thought.', pending: true })

    for (const e of [
      ev('item.completed', { item: item('r2', 't1', 'reasoning', 'completed', { content: 'Second thought.' }) }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Done.', phase: 'final' }) }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ]) {
      applyEvent(state, e)
    }

    ;[, answer] = project(state)
    expect(answer.content).toBe('Done.')
    expect(answer.progress?.trace.map(b => b.kind)).toEqual(['reasoning', 'tool', 'reasoning'])
    expect((answer.progress?.trace[2] as { pending?: boolean }).pending).toBeUndefined()
  })

  it('orders ephemeral seq 0 reasoning via afterSeq, synthesizes late-join deltas, keeps durable cursors clean, and clears pending on turn end', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Check' }) }),
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'read_file' } }) }),
    ])
    const seqBefore = state.lastSeq
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'r1', type: 'item.delta', createdAt: at(3),
      data: { delta: 'Before tool', type: 'reasoning', afterSeq: 1 },
    })
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'r2', type: 'item.delta', createdAt: at(4),
      data: { delta: 'After tool', type: 'reasoning', afterSeq: 2 },
    })
    expect(state.lastSeq).toBe(seqBefore)
    let [, answer] = project(state)
    expect(answer.progress?.trace.map(b => b.kind)).toEqual(['reasoning', 'tool', 'reasoning'])
    expect(answer.progress?.trace[0]).toMatchObject({ id: 'r1', content: 'Before tool', pending: true })
    expect(answer.progress?.trace[2]).toMatchObject({ id: 'r2', content: 'After tool', pending: true })

    applyEvent(state, ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }))
    ;[, answer] = project(state)
    expect((answer.progress?.trace[0] as { pending?: boolean }).pending).toBeUndefined()
    expect((answer.progress?.trace[2] as { pending?: boolean }).pending).toBeUndefined()

    // Late ephemeral reasoning frames after terminal turn are ignored.
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'r-late-start', type: 'item.started', createdAt: at(5),
      data: { item: { sessionID: S, seq: 0, id: 'r-late-start', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'in_progress', content: 'late' } },
    })
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'r-late-delta', type: 'item.delta', createdAt: at(5),
      data: { delta: 'late', type: 'reasoning', afterSeq: 2 },
    })
    expect(state.items.has('r-late-start')).toBe(false)
    expect(state.items.has('r-late-delta')).toBe(false)
  })

  it('merges ephemeral subagent_reasoning deltas at afterStepID, supports append/replace, and ignores settled subagents', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.started', {
        item: item('sa-t1-sub1', 't1', 'subagent', 'in_progress', {
          data: { id: 'sub1', role: 'Scout', status: 'running', steps: [{ id: 'st-t1', kind: 'tool', name: 'read_file', status: 'completed' }] },
        }),
      }),
    ])
    const seqBefore = state.lastSeq
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: at(3),
      data: { type: 'subagent_reasoning', stepID: 'st-r0', afterStepID: '', delta: 'First' },
    })
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: at(4),
      data: { type: 'subagent_reasoning', stepID: 'st-r1', afterStepID: 'st-t1', delta: 'Step ' },
    })
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: at(5),
      data: { type: 'subagent_reasoning', stepID: 'st-r1', afterStepID: 'st-t1', delta: 'two' },
    })
    applyEvent(state, {
      sessionID: S, seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: at(6),
      data: { type: 'subagent_reasoning', stepID: 'st-r0', afterStepID: '', delta: 'Replaced', replace: true },
    })
    expect(state.lastSeq).toBe(seqBefore)
    const answer = project(state).find(m => m.role === 'assistant')
    const subBlock = answer?.progress?.trace.find(b => b.kind === 'subagent')
    expect(subBlock?.kind === 'subagent' && subBlock.subagent.steps.map(s => [s.id, s.kind, s.text ?? s.name])).toEqual([
      ['st-r0', 'reasoning', 'Replaced'],
      ['st-t1', 'tool', 'read_file'],
      ['st-r1', 'reasoning', 'Step two'],
    ])
  })

  it('hides usage while a turn is waiting or running after resuming from a question, and shows it on completion', () => {
    seq = 0
    itemSeq = 0
    const req: Request = {
      id: 'q1', sessionID: S, turnID: 't1', kind: 'input', state: 'pending', prompt: 'Which branch?',
      createdAt: at(3),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Deploy' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Checking branch options.' }) }, { turnID: 't1', itemID: 'm1' }),
      ev('item.started', { item: item('in1', 't1', 'input', 'in_progress', { content: 'Which branch?', data: req }) }, { turnID: 't1', itemID: 'in1' }),
      ev('turn.waiting', {
        turn: turn('t1', 'waiting', { usage: { inputTokens: 120, outputTokens: 30, usdMicros: 500 } }),
        request: req,
      }, { turnID: 't1' }),
    ])

    let assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(1)
    expect(assistants[0].streaming).toBe(true)
    expect(assistants[0].usage).toBeUndefined()

    const resolved: Request = { ...req, state: 'resolved', response: { answer: 'main' }, resolvedAt: at(4), resolvedBy: 'alice' }
    run([
      ev('input.resolved', { request: resolved }, { turnID: 't1' }),
      ev('item.completed', { item: item('in1', 't1', 'input', 'completed', { seq: 3, content: 'Which branch?', data: resolved }) }, { turnID: 't1', itemID: 'in1' }),
      ev('turn.running', { turn: turn('t1', 'running', { usage: { inputTokens: 120, outputTokens: 30, usdMicros: 500 } }) }, { turnID: 't1' }),
      ev('item.started', { item: item('m2', 't1', 'agent_message', 'in_progress', { content: 'Deploying main…' }) }, { turnID: 't1', itemID: 'm2' }),
    ], state)

    assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(2)
    expect(assistants[0].usage).toBeUndefined()
    expect(assistants[1].streaming).toBe(true)
    expect(assistants[1].usage).toBeUndefined()

    run([
      ev('item.completed', { item: item('m2', 't1', 'agent_message', 'completed', { seq: 4, content: 'Deployed main.', phase: 'final' }) }, { turnID: 't1', itemID: 'm2' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { usage: { inputTokens: 250, outputTokens: 80, usdMicros: 1200 } }) }, { turnID: 't1' }),
    ], state)

    assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(2)
    expect(assistants[0].usage).toBeUndefined()
    expect(assistants[1].streaming).toBe(false)
    expect(assistants[1].usage).toEqual({ inputTokens: 250, outputTokens: 80, usdMicros: 1200 })
  })

  it('hides usage when a usage event arrives before turn.completed', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Hi' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { content: 'Hello!', phase: 'final' }) }, { turnID: 't1', itemID: 'm1' }),
      ev('usage', { usage: { inputTokens: 40, outputTokens: 10, usdMicros: 100 } }, { turnID: 't1' }),
    ])

    let answer = project(state).find(m => m.role === 'assistant')!
    expect(answer.streaming).toBe(true)
    expect(answer.usage).toBeUndefined()

    applyEvent(state, ev('turn.completed', { turn: turn('t1', 'completed', { usage: { inputTokens: 40, outputTokens: 10, usdMicros: 100 } }) }, { turnID: 't1' }))
    answer = project(state).find(m => m.role === 'assistant')!
    expect(answer.streaming).toBe(false)
    expect(answer.usage).toEqual({ inputTokens: 40, outputTokens: 10, usdMicros: 100 })
  })

  it('hides usage while a turn is waiting or running after resuming from an approval, and shows it on completion', () => {
    seq = 0
    itemSeq = 0
    const req: Request = {
      id: 'ap1', sessionID: S, turnID: 't1', kind: 'approval', state: 'pending',
      payload: { tool: 'Bash', args: 'npm test' },
      createdAt: at(3),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Run tests' }) }, { turnID: 't1' }),
      ev('item.started', { item: item('tc1', 't1', 'tool_call', 'in_progress', { data: { callID: 'c1', name: 'Bash', arguments: 'npm test' } }) }, { turnID: 't1', itemID: 'tc1' }),
      ev('item.started', { item: item('ap-item-1', 't1', 'approval', 'in_progress', { data: req }) }, { turnID: 't1', itemID: 'ap-item-1' }),
      ev('turn.waiting', {
        turn: turn('t1', 'waiting', { usage: { inputTokens: 1420, outputTokens: 310, usdMicros: 4200 } }),
        request: req,
      }, { turnID: 't1' }),
    ])

    let assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(1)
    expect(assistants[0].streaming).toBe(true)
    expect(assistants[0].usage).toBeUndefined()

    const resolved: Request = { ...req, state: 'resolved', response: { approved: true }, resolvedAt: at(4), resolvedBy: 'alice' }
    run([
      ev('approval.resolved', { request: resolved }, { turnID: 't1' }),
      ev('item.completed', { item: item('ap-item-1', 't1', 'approval', 'completed', { seq: 3, data: resolved }) }, { turnID: 't1', itemID: 'ap-item-1' }),
      ev('turn.running', { turn: turn('t1', 'running', { usage: { inputTokens: 1420, outputTokens: 310, usdMicros: 4200 } }) }, { turnID: 't1' }),
      ev('item.started', { item: item('m1', 't1', 'agent_message', 'in_progress', { content: 'Running test suite…' }) }, { turnID: 't1', itemID: 'm1' }),
    ], state)

    assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(1)
    expect(assistants[0].streaming).toBe(true)
    expect(assistants[0].usage).toBeUndefined()

    run([
      ev('item.completed', { item: item('tc1', 't1', 'tool_call', 'completed', { seq: 2, content: 'ok', data: { callID: 'c1', name: 'Bash', arguments: 'npm test' } }) }, { turnID: 't1', itemID: 'tc1' }),
      ev('item.completed', { item: item('m1', 't1', 'agent_message', 'completed', { seq: 4, content: 'All tests passed.', phase: 'final' }) }, { turnID: 't1', itemID: 'm1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { usage: { inputTokens: 2100, outputTokens: 480, usdMicros: 6100 } }) }, { turnID: 't1' }),
    ], state)

    assistants = project(state).filter(m => m.role === 'assistant')
    expect(assistants).toHaveLength(1)
    expect(assistants[0].streaming).toBe(false)
    expect(assistants[0].usage).toEqual({ inputTokens: 2100, outputTokens: 480, usdMicros: 6100 })
  })

  it('extracts persisted tool images only on completed, non-error tool_call items', () => {
    seq = 0
    itemSeq = 0
    const imgReceipt = { id: 'att-shot-1', filename: 'calculator-app.png', contentType: 'image/png', sizeBytes: 1024, sha256: 'abc123' }
    const state = emptyChatState(S)
    applyItems(state, [
      item('tc-ok', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'web__browser_take_screenshot', images: [imgReceipt, { id: '', filename: 'bad.png', contentType: 'image/png', sizeBytes: 1, sha256: 'x' }] } }),
      item('tc-pending', 't1', 'tool_call', 'in_progress', { data: { callID: 'c2', name: 'web__browser_take_screenshot', images: [imgReceipt] } }),
      item('tc-fail', 't1', 'tool_call', 'failed', { content: 'boom', data: { callID: 'c3', name: 'web__browser_take_screenshot', error: true, images: [imgReceipt] } }),
    ])
    const [answer] = project(state)
    expect(answer.tools.find(t => t.id === 'c1')?.images).toEqual([{ ...imgReceipt, createdAt: at(2) }])
    expect(answer.tools.find(t => t.id === 'c2')?.images).toBeUndefined()
    expect(answer.tools.find(t => t.id === 'c3')?.images).toBeUndefined()
  })

  it('replays historical turn.continued events and projects their items normally', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'failed', { createdAt: at(1), error: { message: 'boom' } }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Build an app' }) }, { turnID: 't1', itemID: 'u1' }),
      ev('turn.continued', { turn: turn('t2', 'running', { createdAt: at(4), parentTurnID: 't1' }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('u2', 't2', 'user_message', 'completed', { content: 'Continue from where you stopped.' }) }, { turnID: 't2', itemID: 'u2' }),
      ev('item.completed', { item: item('m2', 't2', 'agent_message', 'completed', { content: 'Finished.', phase: 'final' }) }, { turnID: 't2', itemID: 'm2' }),
      ev('turn.completed', { turn: turn('t2', 'completed', { createdAt: at(4) }) }, { turnID: 't2' }),
    ])

    expect(state.turns.get('t2')?.status).toBe('completed')
    expect(state.turns.get('t2')?.parentTurnID).toBe('t1')
    expect(latestTurn(state)?.id).toBe('t2')
    const messages = project(state)
    expect(messages.map(m => ({ role: m.role, turnID: m.turnID, content: m.content }))).toEqual([
      { role: 'user', turnID: 't1', content: 'Build an app' },
      { role: 'assistant', turnID: 't1', content: '' },
      { role: 'user', turnID: 't2', content: 'Continue from where you stopped.' },
      { role: 'assistant', turnID: 't2', content: 'Finished.' },
    ])
  })

  it('projects ACP tool metadata, plan/mode events, snapshot extension events, and reasoning durations', () => {
    seq = 0
    itemSeq = 0
    const state = emptyChatState(S)
    applySnapshot(state, {
      eventSeq: 5,
      turns: [turn('t1', 'running')],
      items: [
        item('r1', 't1', 'reasoning', 'completed', {
          content: 'Checking the test harness',
          createdAt: '2026-12-25T00:00:00Z',
          updatedAt: '2026-12-25T00:00:06Z',
        }),
        item('tc1', 't1', 'tool_call', 'completed', {
          content: 'FAIL',
          data: {
            callID: 'c1',
            name: 'go test ./...',
            title: 'Run unit tests',
            kind: 'execute',
            locations: [{ path: '/repo/pkg/a.go', line: 12 }],
            diffs: [{ path: '/repo/pkg/a.go', additions: 3, deletions: 1 }],
            exitCode: 1,
            durationMS: 2400,
            error: true,
          },
        }),
      ],
      requests: [],
      events: [
        {
          sessionID: S,
          seq: 4,
          turnID: 't1',
          type: 'x.agents.plan',
          data: { steps: [{ content: 'Run tests', status: 'in_progress' }, { content: 'Fix failure', status: 'pending' }] },
          createdAt: at(4),
        },
        {
          sessionID: S,
          seq: 5,
          turnID: 't1',
          type: 'x.agents.mode',
          data: { mode: 'accept-edits' },
          createdAt: at(5),
        },
      ],
    })

    const msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.plan?.steps).toEqual([
      { content: 'Run tests', status: 'in_progress' },
      { content: 'Fix failure', status: 'pending' },
    ])
    expect(msg.progress?.mode).toBe('accept-edits')
    const reasoning = msg.progress?.trace.find(b => b.kind === 'reasoning')
    expect(reasoning).toMatchObject({ kind: 'reasoning', durationMS: 6000 })
    expect(msg.tools[0]).toMatchObject({
      title: 'Run unit tests',
      kind: 'execute',
      locations: [{ path: '/repo/pkg/a.go', line: 12 }],
      diffs: [{ path: '/repo/pkg/a.go', additions: 3, deletions: 1 }],
      exitCode: 1,
      durationMS: 2400,
    })

    applyEvent(state, {
      sessionID: S,
      seq: 6,
      turnID: 't1',
      type: 'x.agents.plan',
      data: { steps: [{ content: 'Run tests', status: 'completed' }, { content: 'Fix failure', status: 'in_progress' }] },
      createdAt: at(6),
    })
    const updated = project(state).find(m => m.role === 'assistant')!
    expect(updated.progress?.plan?.steps[1]).toEqual({ content: 'Fix failure', status: 'in_progress' })

    // Explicit empty plan clears the prior plan.
    applyEvent(state, {
      sessionID: S,
      seq: 7,
      turnID: 't1',
      type: 'x.agents.plan',
      data: { steps: [] },
      createdAt: at(7),
    })
    const cleared = project(state).find(m => m.role === 'assistant')!
    expect(cleared.progress?.plan).toBeUndefined()
  })

  it('handles x.agents.focus, config_options, available_commands, context_usage, and suppresses update_focus/update_steps', () => {
    const state = emptyChatState(S)
    applySnapshot(state, {
      turns: [turn('t1', 'running')],
      items: [item('u1', 't1', 'user_message', 'completed', { seq: 1, content: 'go' })],
      requests: [],
      eventSeq: 1,
    })
    applyEvent(state, { sessionID: S, seq: 2, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Inspecting ACP stream' }, createdAt: at(2) })
    applyEvent(state, { sessionID: S, seq: 3, turnID: 't1', type: 'x.agents.config_options', data: { options: [{ id: 'mode', currentValue: 'accept-edits' }] }, createdAt: at(3) })
    applyEvent(state, { sessionID: S, seq: 4, turnID: 't1', type: 'x.agents.available_commands', data: { commands: [{ name: '/compact', description: 'Compact' }, { name: 'review' }] }, createdAt: at(4) })
    applyEvent(state, { sessionID: S, seq: 5, turnID: 't1', type: 'x.agents.context_usage', data: { used: 42000, size: 200000, inputTokens: 40000, outputTokens: 2000 }, createdAt: at(5) })
    applyEvent(state, {
      sessionID: S,
      seq: 6,
      turnID: 't1',
      itemID: 'tc-focus',
      type: 'item.completed',
      data: { item: item('tc-focus', 't1', 'tool_call', 'completed', { seq: 2, data: { callID: 'c-f', name: 'MCP Tool update_focus', arguments: JSON.stringify({ ServerName: 'platform', ToolName: 'update_focus', Arguments: { focus: 'Wrapped' } }) } }) },
      createdAt: at(6),
    })
    applyEvent(state, {
      sessionID: S,
      seq: 7,
      turnID: 't1',
      itemID: 'tc-steps',
      type: 'item.completed',
      data: { item: item('tc-steps', 't1', 'tool_call', 'completed', { seq: 3, data: { callID: 'c-s', name: 'update_steps', arguments: '{}' } }) },
      createdAt: at(7),
    })

    expect(configOptionsOf(state)[0].currentValue).toBe('accept-edits')
    expect(availableCommandsOf(state).map(c => c.name)).toEqual(['compact', 'review'])
    expect(contextUsageOf(state)).toEqual({ used: 42000, size: 200000, inputTokens: 40000, outputTokens: 2000 })
    const msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.focus).toBe('Inspecting ACP stream')
    expect(msg.tools).toHaveLength(0)

    // x.agents.pull_requests increments pullRequestsVersion while item.delta does not.
    expect(state.pullRequestsVersion ?? 0).toBe(0)
    applyEvent(state, { sessionID: S, seq: 0, turnID: 't1', type: 'item.delta', data: { delta: 'hi' }, createdAt: at(7) })
    expect(state.pullRequestsVersion ?? 0).toBe(0)
    applyEvent(state, { sessionID: S, seq: 0, turnID: '', type: 'x.agents.pull_requests', data: {}, createdAt: at(8) })
    expect(state.pullRequestsVersion).toBe(1)

    // Older history pages do not hydrate settled-turn focus or overwrite live metadata.
    applyHistoryPage(state, {
      turns: [turn('t0', 'completed')],
      items: [item('a0', 't0', 'agent_message', 'completed', { seq: 0.5, content: 'older' })],
      requests: [],
      events: [
        { sessionID: S, seq: 0, turnID: 't0', type: 'x.agents.focus', data: { focus: 'Settled focus' }, createdAt: at(0) },
        { sessionID: S, seq: 0, turnID: 't0', type: 'x.agents.available_commands', data: { commands: [{ name: 'stale' }] }, createdAt: at(0) },
      ],
      eventSeq: 0,
    })
    expect(state.focuses.has('t0')).toBe(false)
    expect(availableCommandsOf(state).map(c => c.name)).toEqual(['compact', 'review'])
  })

  it('tracks focusBeforeSubagents for pre-subagent focus, ignores child item.updated, and refreshes on completion/snapshot', () => {
    const state = emptyChatState(S)
    applySnapshot(state, {
      turns: [turn('t1', 'running')],
      items: [item('u1', 't1', 'user_message', 'completed', { seq: 1, content: 'go' })],
      requests: [],
      eventSeq: 1,
    })

    // Pre-subagent focus becomes stale once subagents start.
    applyEvent(state, { sessionID: S, seq: 2, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Scaffolding' }, createdAt: at(2) })
    applyEvent(state, {
      sessionID: S,
      seq: 3,
      turnID: 't1',
      itemID: 'sa-1',
      type: 'item.started',
      data: { item: item('sa-1', 't1', 'subagent', 'in_progress', { seq: 2, data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] }, createdAt: at(3), updatedAt: at(3) }) },
      createdAt: at(3),
    })
    applyEvent(state, {
      sessionID: S,
      seq: 4,
      turnID: 't1',
      itemID: 'sa-2',
      type: 'item.started',
      data: { item: item('sa-2', 't1', 'subagent', 'in_progress', { seq: 3, data: { id: 'sub-2', role: 'Store Engineer', status: 'running', steps: [] }, createdAt: at(4), updatedAt: at(4) }) },
      createdAt: at(4),
    })
    let msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.focus).toBe('Scaffolding')
    expect(msg.progress?.focusBeforeSubagents).toBe(true)

    // Post-subagent explicit focus stays fresh across child item.updated ticks.
    applyEvent(state, { sessionID: S, seq: 5, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Monitoring Wave 1' }, createdAt: at(5) })
    applyEvent(state, {
      sessionID: S,
      seq: 6,
      turnID: 't1',
      itemID: 'sa-1',
      type: 'item.updated',
      data: { item: item('sa-1', 't1', 'subagent', 'in_progress', { seq: 2, data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [{ id: 'st-1', kind: 'tool', name: 'edit_file', status: 'in_progress' }] }, createdAt: at(3), updatedAt: at(6) }) },
      createdAt: at(6),
    })
    msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.focus).toBe('Monitoring Wave 1')
    expect(msg.progress?.focusBeforeSubagents).toBeUndefined()

    // Completing one subagent refreshes staleness so the earlier explicit focus yields.
    applyEvent(state, {
      sessionID: S,
      seq: 7,
      turnID: 't1',
      itemID: 'sa-2',
      type: 'item.completed',
      data: { item: item('sa-2', 't1', 'subagent', 'completed', { seq: 3, data: { id: 'sub-2', role: 'Store Engineer', status: 'completed', steps: [] }, createdAt: at(4), updatedAt: at(7) }) },
      createdAt: at(7),
    })
    msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.focusBeforeSubagents).toBe(true)

    // Snapshot reload without live subagentLifecycleMeta falls back to timestamps.
    const snapState = emptyChatState(S)
    applySnapshot(snapState, {
      turns: [turn('t1', 'running')],
      items: [
        item('u1', 't1', 'user_message', 'completed', { seq: 1, content: 'go' }),
        item('sa-1', 't1', 'subagent', 'in_progress', { seq: 2, data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] }, createdAt: at(5), updatedAt: at(5) }),
      ],
      events: [{ sessionID: S, seq: 0, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Scaffolding' }, createdAt: at(2) }],
      requests: [],
      eventSeq: 10,
    })
    expect(project(snapState).find(m => m.role === 'assistant')?.progress?.focusBeforeSubagents).toBe(true)

    // x.agents.focus with clear:true removes focus and focusBeforeSubagents.
    applyEvent(state, { sessionID: S, seq: 8, turnID: 't1', type: 'x.agents.focus', data: { focus: '', clear: true }, createdAt: at(8) })
    msg = project(state).find(m => m.role === 'assistant')!
    expect(msg.progress?.focus).toBeUndefined()
    expect(msg.progress?.focusBeforeSubagents).toBeUndefined()
  })

  it('dedupes optionId in approvals and parses/clamps MCP-wrapped railgrid.plan_review results', () => {
    seq = 0
    itemSeq = 0
    const state = emptyChatState(S)
    const req: Request = {
      id: 'req-1',
      sessionID: S,
      turnID: 't2',
      kind: 'approval',
      callID: 'c3',
      prompt: 'Allow bash?',
      state: 'pending',
      payload: {
        tool: 'bash',
        options: [
          { optionId: 'allow', name: 'Allow', kind: 'allow_once' },
          { optionId: 'allow', name: 'Allow Duplicate', kind: 'allow_once' },
          { optionId: 'deny', name: 'Deny', kind: 'reject_once' },
        ],
      },
      createdAt: at(3),
    }
    applySnapshot(state, {
      eventSeq: 3,
      turns: [turn('t1', 'completed'), turn('t2', 'waiting')],
      items: [
        item('tc1', 't1', 'tool_call', 'completed', {
          content: JSON.stringify({
            content: [{
              type: 'text',
              text: JSON.stringify({
                type: 'railgrid.plan_review',
                title: 'T'.repeat(120),
                summary: 'S'.repeat(700),
                steps: Array.from({ length: 20 }, (_, i) => `Step ${i} ${'x'.repeat(250)}`),
              }),
            }],
          }),
          data: {
            callID: 'c1',
            name: 'platform__present_plan',
            args: {},
          },
        }),
        item('tc2', 't2', 'tool_call', 'completed', {
          content: JSON.stringify({ title: 'Spoofed', summary: 'Missing type marker' }),
          data: {
            callID: 'c2',
            name: 'platform__present_plan',
            arguments: { title: 'Fallback Bypass Attempt', summary: 'Should not override invalid result' },
          },
        }),
        item('q-req-1', 't2', 'approval', 'in_progress', { content: req.prompt, data: req }),
      ],
      requests: [req],
    })
    applyRequests(state, [req])

    const messages = project(state).filter(m => m.role === 'assistant')
    expect(messages[0]?.planReview).toBeDefined()
    expect(messages[0]!.planReview!.title.length).toBeLessThanOrEqual(80)
    expect(messages[0]!.planReview!.summary.length).toBeLessThanOrEqual(600)
    expect(messages[0]!.planReview!.steps).toHaveLength(16)
    expect(messages[0]!.planReview!.steps![0]!.length).toBeLessThanOrEqual(200)
    expect(messages[1]?.planReview).toBeUndefined()

    const opts = messages[1]?.approval?.options ?? []
    expect(opts.map(o => o.optionId)).toEqual(['allow', 'deny'])
  })

  it('monotonically advances state.session.updatedAt and eventSeq on new SSE events without regressing', () => {
    const state = emptyChatState(S)
    applySnapshot(state, {
      session: {
        id: S,
        createdBy: 'alice',
        visibility: 'private',
        title: 'Cached thread',
        eventSeq: 5,
        itemSeq: 2,
        createdAt: '2026-12-26T01:27:30Z',
        updatedAt: '2026-12-26T01:27:32Z',
      },
      turns: [],
      items: [],
      requests: [],
      eventSeq: 5,
    })

    // Newer fractional-second event in the same second advances updatedAt and eventSeq
    // without bumping sessionMetadataVersion.
    const beforeMetaVersion = state.sessionMetadataVersion ?? 0
    applyEvent(state, {
      sessionID: S,
      seq: 6,
      turnID: 't-new',
      type: 'turn.started',
      createdAt: '2026-12-26T01:27:32.5Z',
      data: { turn: turn('t-new', 'running', { createdAt: '2026-12-26T01:27:32.5Z' }) },
    })
    expect(state.session?.updatedAt).toBe('2026-12-26T01:27:32.5Z')
    expect(state.session?.eventSeq).toBe(6)
    expect(state.sessionMetadataVersion ?? 0).toBe(beforeMetaVersion)

    // An event with an older createdAt advances eventSeq but never regresses updatedAt.
    applyEvent(state, {
      sessionID: S,
      seq: 7,
      turnID: 't-new',
      type: 'turn.completed',
      createdAt: '2026-12-26T01:27:32Z',
      data: { turn: turn('t-new', 'completed', { createdAt: '2026-12-26T01:27:32.5Z' }) },
    })
    expect(state.session?.updatedAt).toBe('2026-12-26T01:27:32.5Z')
    expect(state.session?.eventSeq).toBe(7)

    // Ephemeral seq 0 events do not mutate session.updatedAt or session.eventSeq.
    const refBeforeEphemeral = state.session
    applyEvent(state, {
      sessionID: S,
      seq: 0,
      turnID: 't-new',
      itemID: 'r-1',
      type: 'item.delta',
      createdAt: '2026-12-26T01:29:00Z',
      data: { type: 'reasoning', delta: 'thinking' },
    })
    expect(state.session).toBe(refBeforeEphemeral)
    expect(state.session?.updatedAt).toBe('2026-12-26T01:27:32.5Z')
    expect(state.session?.eventSeq).toBe(7)

    // Overlapping seq <= lastSeq is ignored completely.
    applyEvent(state, {
      sessionID: S,
      seq: 7,
      type: 'turn.completed',
      createdAt: '2026-12-26T01:30:00Z',
      data: {},
    })
    expect(state.session?.updatedAt).toBe('2026-12-26T01:27:32.5Z')

    // session.updated bumps sessionMetadataVersion.
    applyEvent(state, {
      sessionID: S,
      seq: 8,
      type: 'session.updated',
      createdAt: '2026-12-26T01:28:00Z',
      data: {
        session: {
          ...state.session!,
          title: 'Renamed on server',
          eventSeq: 8,
          updatedAt: '2026-12-26T01:28:00Z',
        },
      },
    })
    expect(state.session?.title).toBe('Renamed on server')
    expect(state.session?.updatedAt).toBe('2026-12-26T01:28:00Z')
    expect(state.sessionMetadataVersion).toBe(beforeMetaVersion + 1)
  })

  it('tracks ACP markdown plan_update, items checklist, plan_removed, and configOption.type', () => {
    const state = emptyChatState(S)
    applySnapshot(state, {
      turns: [turn('t1', 'completed')],
      items: [
        item('u1', 't1', 'user_message', 'completed', { seq: 1, content: 'plan this' }),
        item('a1', 't1', 'agent_message', 'completed', { seq: 2, content: 'Ready.' }),
      ],
      requests: [],
      eventSeq: 2,
    })
    applyEvent(state, {
      sessionID: S,
      seq: 3,
      turnID: 't1',
      type: 'x.agents.config_options',
      data: { options: [{ id: 'strict', type: 'boolean', currentValue: 'true' }] },
      createdAt: at(3),
    })
    applyEvent(state, {
      sessionID: S,
      seq: 4,
      turnID: 't1',
      type: 'x.agents.plan',
      data: { planId: 'p1', planType: 'markdown', title: 'Rollout Plan', content: '# Steps\n\n1. Ship', path: 'docs/plan.md' },
      createdAt: at(4),
    })
    applyEvent(state, {
      sessionID: S,
      seq: 5,
      turnID: 't1',
      type: 'x.agents.plan',
      data: { planId: 'items-1', planType: 'items', steps: [{ content: 'Check tests', status: 'in_progress' }] },
      createdAt: at(5),
    })

    expect(configOptionsOf(state)[0].type).toBe('boolean')
    let assistant = project(state).find(m => m.role === 'assistant')!
    expect(assistant.progress?.markdownPlans).toEqual([
      { id: 'p1', title: 'Rollout Plan', content: '# Steps\n\n1. Ship', path: 'docs/plan.md' },
    ])
    expect(assistant.progress?.plan).toEqual({ id: 'items-1', steps: [{ content: 'Check tests', status: 'in_progress' }] })

    applyEvent(state, {
      sessionID: S,
      seq: 6,
      turnID: 't1',
      type: 'x.agents.plan_removed',
      data: { planId: 'p1' },
      createdAt: at(6),
    })
    assistant = project(state).find(m => m.role === 'assistant')!
    expect(assistant.progress?.markdownPlans).toBeUndefined()
    expect(assistant.progress?.plan?.steps).toHaveLength(1)

    applyEvent(state, {
      sessionID: S,
      seq: 7,
      turnID: 't1',
      type: 'x.agents.plan_removed',
      data: { planId: 'items-other' },
      createdAt: at(7),
    })
    assistant = project(state).find(m => m.role === 'assistant')!
    expect(assistant.progress?.plan?.steps).toHaveLength(1)

    applyEvent(state, {
      sessionID: S,
      seq: 8,
      turnID: 't1',
      type: 'x.agents.plan_removed',
      data: { planId: 'items-1' },
      createdAt: at(8),
    })
    assistant = project(state).find(m => m.role === 'assistant')!
    expect(assistant.progress?.plan).toBeUndefined()
  })

  it('retains phase: final messages across trailing tool calls and skips settling on meta-tools', () => {
    itemSeq = 0
    const s1 = emptyChatState(S)
    applySnapshot(s1, {
      eventSeq: 3,
      turns: [turn('t1', 'completed')],
      items: [
        item('u1', 't1', 'user_message', 'completed', { content: 'ship it' }),
        item('m1', 't1', 'agent_message', 'completed', { phase: 'final', content: 'Opened PR #1464.' }),
        item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'Commit, push, and create GitHub PR' } }),
      ],
      requests: [],
    })
    const a1 = project(s1).find(m => m.role === 'assistant')!
    expect(a1.content).toBe('Opened PR #1464.')
    expect(a1.progress?.trace.map(b => b.kind)).toEqual(['tool'])
    expect(a1.tools).toHaveLength(1)

    itemSeq = 0
    const s2 = emptyChatState(S)
    applySnapshot(s2, {
      eventSeq: 3,
      turns: [turn('t1', 'completed')],
      items: [
        item('m1', 't1', 'agent_message', 'completed', { content: 'Unphased commentary.' }),
        item('m2', 't1', 'agent_message', 'completed', { phase: 'commentary', content: 'Explicit commentary.' }),
        item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'run' } }),
      ],
      requests: [],
    })
    const a2 = project(s2).find(m => m.role === 'assistant')!
    expect(a2.content).toBe('')
    expect(a2.progress?.trace.map(b => b.kind)).toEqual(['commentary', 'commentary', 'tool'])

    itemSeq = 0
    const s3 = emptyChatState(S)
    applySnapshot(s3, {
      eventSeq: 3,
      turns: [turn('t1', 'completed')],
      items: [
        item('m1', 't1', 'agent_message', 'completed', { phase: 'final', content: 'Earlier final.' }),
        item('tc1', 't1', 'tool_call', 'completed', { content: 'ok', data: { callID: 'c1', name: 'run' } }),
        item('m2', 't1', 'agent_message', 'completed', { phase: 'final', content: 'Latest final.' }),
      ],
      requests: [],
    })
    const a3 = project(s3).find(m => m.role === 'assistant')!
    expect(a3.content).toBe('Latest final.')
    expect(a3.progress?.trace.map(b => b.kind === 'commentary' ? `commentary:${b.content}` : b.kind)).toEqual(['tool', 'commentary:Earlier final.'])

    itemSeq = 0
    const s4 = emptyChatState(S)
    applySnapshot(s4, {
      eventSeq: 3,
      turns: [turn('t1', 'running')],
      items: [
        item('m1', 't1', 'agent_message', 'in_progress', { content: 'Streaming answer...' }),
        item('tc-f', 't1', 'tool_call', 'completed', { data: { callID: 'c-f', name: 'MCP Tool update_focus', arguments: JSON.stringify({ focus: 'Wrapping up' }) } }),
        item('tc-s', 't1', 'tool_call', 'completed', { data: { callID: 'c-s', name: 'update_steps', arguments: '{}' } }),
      ],
      requests: [],
    })
    const a4 = project(s4).find(m => m.role === 'assistant')!
    expect(a4.content).toBe('Streaming answer...')
    expect(a4.progress?.trace).toHaveLength(0)
    expect(a4.tools).toHaveLength(0)
    expect(a4.progress?.focus).toBe('Wrapping up')
  })

  it('attaches supersededQuestions on TurnCompleted when input was canceled as superseded, and hides it on Stop', () => {
    seq = 0
    itemSeq = 0
    const req: Request = {
      id: 'q-sup', sessionID: S, turnID: 't1', kind: 'input',
      prompt: 'Which storage destination?',
      payload: {
        questions: [
          { id: 'dest', prompt: 'Which storage destination?' },
          { id: 'ret', prompt: 'What retention window?' },
        ],
      },
      state: 'pending', createdAt: at(2),
    }
    const superseded: Request = {
      ...req, state: 'canceled', response: { superseded: true }, resolvedBy: 'alice', resolvedAt: at(4),
    }
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'set up exports' }) }, { turnID: 't1' }),
      // Intentionally NO assistant prose before ask_user!
      ev('item.started', { item: item('in-q-sup', 't1', 'input', 'in_progress', { content: req.prompt, data: req }) }, { turnID: 't1' }),
      ev('input.requested', { request: req }, { turnID: 't1' }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request: req }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-q-sup', 't1', 'input', 'completed', { content: req.prompt, data: superseded }) }, { turnID: 't1' }),
      ev('input.resolved', { request: superseded }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { result: { superseded: true } }) }, { turnID: 't1' }),
      ev('turn.started', { turn: turn('t2', 'running') }, { turnID: 't2' }),
      ev('item.completed', { item: item('u2', 't2', 'user_message', 'completed', { content: 'Use S3 with 90 days' }) }, { turnID: 't2' }),
    ])
    const msgs = project(state)
    expect(msgs.map(m => m.role)).toEqual(['user', 'assistant', 'user', 'assistant'])
    expect(msgs[1].approval).toBeUndefined()
    expect(msgs[1].progress?.status).toBe('completed')
    expect(msgs[1].supersededQuestions).toEqual(['Which storage destination?', 'What retention window?'])

    // Explicit Stop (canceled WITHOUT superseded: true) does NOT attach supersededQuestions.
    seq = 0
    itemSeq = 0
    const stoppedReq: Request = {
      ...req, state: 'canceled', response: null, resolvedBy: 'system', resolvedAt: at(4),
    }
    const stopState = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'set up exports' }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-q-stop', 't1', 'input', 'completed', { content: req.prompt, data: stoppedReq }) }, { turnID: 't1' }),
      ev('input.resolved', { request: stoppedReq }, { turnID: 't1' }),
      ev('turn.interrupted', { turn: turn('t1', 'interrupted') }, { turnID: 't1' }),
    ])
    const stopAssistant = project(stopState).find(m => m.role === 'assistant')
    expect(stopAssistant?.supersededQuestions).toBeUndefined()
  })
})
