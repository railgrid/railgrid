import { describe, expect, it } from 'vitest'
import type { Item, Request, SessionEvent, Turn } from '../types'
import { activeTurn, applyEvent, applyHistoryPage, applyItems, applySnapshot, attachmentsOf, contentPartsOf, emptyChatState, latestTurn, oldestItemSeq, pendingRequests, project, skillsOf, subagentsOf, uiArtifactsOf, type ChatState } from './reducer'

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

  it('places steering messages after the turn they were sent into', () => {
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
      ['assistant', '', false],
      ['user', 'shorter please', true],
    ])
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

  it('projects tool kind, locations, and live in_progress output from item.updated', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Run tests' }) }),
      ev('item.started', { item: item('tc1', 't1', 'tool_call', 'in_progress', { data: { callID: 'c1', name: 'run_command' } }) }),
    ])
    let [, answer] = project(state)
    expect(answer.tools[0].result).toBeUndefined()

    applyEvent(state, ev('item.updated', {
      item: item('tc1', 't1', 'tool_call', 'in_progress', {
        content: 'running suite...',
        data: { callID: 'c1', name: 'run_command', kind: 'execute', locations: [{ path: '/repo/a.go', line: 12 }] },
      }),
    }))
    ;[, answer] = project(state)
    expect(answer.tools[0]).toMatchObject({
      kind: 'execute',
      result: 'running suite...',
      pending: true,
      locations: [{ path: '/repo/a.go', line: 12 }],
    })

    // Partial item.updated / item.completed omitting kind/locations/args must preserve prior metadata.
    applyEvent(state, ev('item.updated', {
      item: item('tc1', 't1', 'tool_call', 'in_progress', {
        content: 'still running...',
        data: { callID: 'c1', name: 'run_command' },
      }),
    }))
    ;[, answer] = project(state)
    expect(answer.tools[0]).toMatchObject({
      kind: 'execute',
      result: 'still running...',
      pending: true,
      locations: [{ path: '/repo/a.go', line: 12 }],
    })

    applyEvent(state, ev('item.completed', {
      item: item('tc1', 't1', 'tool_call', 'completed', {
        content: 'done',
        data: { callID: 'c1', name: 'run_command' },
      }),
    }))
    ;[, answer] = project(state)
    expect(answer.tools[0]).toMatchObject({
      kind: 'execute',
      result: 'done',
      pending: false,
      locations: [{ path: '/repo/a.go', line: 12 }],
    })
  })

  it('preserves reasoning steps in subagent items', () => {
    seq = 0
    itemSeq = 0
    const state = run([
      ev('turn.started', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('u1', 't1', 'user_message', 'completed', { content: 'Delegate' }) }),
      ev('item.started', {
        item: item('sa1', 't1', 'subagent', 'in_progress', {
          data: {
            id: 'sub-1',
            role: 'Researcher',
            status: 'running',
            steps: [
              { id: 'r1', kind: 'reasoning', text: 'Checking callers first.' },
              { id: 'm1', kind: 'message', text: 'Looking at reducer.ts.' },
            ],
          },
        }),
      }),
    ])
    const subagents = subagentsOf(state)
    expect(subagents).toHaveLength(1)
    expect(subagents[0].steps.map(s => ({ id: s.id, kind: s.kind, text: s.text }))).toEqual([
      { id: 'r1', kind: 'reasoning', text: 'Checking callers first.' },
      { id: 'm1', kind: 'message', text: 'Looking at reducer.ts.' },
    ])
  })
})
