import { beforeEach, describe, expect, it } from 'vitest'
import type { Item, Request, SessionEvent, Turn } from './types'
import {
  activePlan, activeTurn, applyEvent, applyHistoryPage, applyItems, applySnapshot, canContinue, changedPaths, emptyState,
  mergeOptimistic, oldestItemSeq, pendingRequests, pendingRequestView, project, settledOptimistic, workingLabel, type AssistantState,
} from './reducer'

const S = 's-abc'
let seq = 0
let itemSeq = 0
const at = (n: number) => `2026-12-05T10:${String(Math.floor(n / 60)).padStart(2, '0')}:${String(n % 60).padStart(2, '0')}Z`

beforeEach(() => { seq = 0; itemSeq = 0 })

function ev(type: string, data: unknown, extra: Partial<SessionEvent> = {}): SessionEvent {
  seq++
  return { sessionID: S, seq, type, data, createdAt: at(seq), ...extra }
}

function turn(id: string, status: Turn['status'], extra: Partial<Turn> = {}): Turn {
  return { id, sessionID: S, actor: 'alice', status, createdAt: at(1), ...extra }
}

function item(id: string, turnID: string, type: string, status: string, extra: Partial<Item> = {}): Item {
  return { sessionID: S, seq: extra.seq ?? ++itemSeq, id, turnID, type, status, createdAt: at(itemSeq), updatedAt: at(itemSeq), ...extra }
}

function run(events: SessionEvent[], state: AssistantState = emptyState(S)): AssistantState {
  for (const e of events) applyEvent(state, e)
  return state
}

// A tool_call item as the sessions/{name} events verb serves it: the
// engine's {callID, name, arguments} plus the action feed's payloads.
function toolItem(id: string, turnID: string, status: string, data: Record<string, unknown>, extra: Partial<Item> = {}): Item {
  return item(id, turnID, 'tool_call', status, { data, ...extra })
}

const started = (t: string, content: string) => [
  ev('turn.started', { turn: turn(t, 'queued') }, { turnID: t }),
  ev('item.completed', { item: item(`in-${t}`, t, 'user_message', 'completed', { content }) }, { turnID: t, itemID: `in-${t}` }),
  ev('turn.continued', { turn: turn(t, 'running', { startedAt: at(2) }) }, { turnID: t }),
]

describe('a tool round', () => {
  it('streams commentary, a read and an exec, then the final answer', () => {
    const state = run(started('t1', 'Run the tests'))
    const c = item('c1', 't1', 'agent_message', 'in_progress')
    const read = toolItem('call-read', 't1', 'in_progress', {
      callID: 'r1', name: 'read_file', arguments: '{"path":"src/App.vue"}',
      action: { id: 'feed-1', kind: 'inspect', status: 'running', title: 'Reading file', target: 'src/App.vue', severity: 'normal', groupKey: 'inspect:files', groupTitle: 'Read files', sequence: 1 },
    })
    run([
      ev('item.started', { item: c }, { turnID: 't1', itemID: 'c1' }),
      ev('item.delta', { delta: 'Let me look ' }, { turnID: 't1', itemID: 'c1' }),
      ev('item.delta', { delta: 'first.' }, { turnID: 't1', itemID: 'c1' }),
    ], state)
    // While nothing followed, the streamed message reads as the answer.
    let view = project(state)
    expect(view.map(m => [m.role, m.content])).toEqual([['user', 'Run the tests'], ['assistant', 'Let me look first.']])
    expect(view[1]).toMatchObject({ status: 'running', streaming: true })

    run([
      ev('item.completed', { item: { ...c, status: 'completed', content: 'Let me look first.' } }, { turnID: 't1', itemID: 'c1' }),
      ev('item.started', { item: read }, { turnID: 't1', itemID: read.id }),
    ], state)
    view = project(state)
    // The model kept working: the message was commentary.
    expect(view[1].content).toBe('')
    expect(view[1].trace?.map(b => b.kind)).toEqual(['progress', 'actions'])
    const actions = view[1].trace![1]
    expect(actions.kind === 'actions' && actions.items[0]).toMatchObject({ title: 'Reading file', status: 'running', target: 'src/App.vue', tool: 'read_file' })

    const exec = toolItem('call-exec', 't1', 'completed', {
      callID: 'x1', name: 'exec_command',
      action: {
        id: 'feed-2', kind: 'run', status: 'succeeded', title: 'Ran command', severity: 'normal', sequence: 2,
        exec: { argv: ['npm', 'test'], status: 'succeeded', exitCode: 0, durationMs: 1400, stdout: ['ok 3 tests'] },
      },
      toolCall: { id: 'x1', name: 'exec_command', status: 'succeeded' },
    }, { content: '{"state":"succeeded"}' })
    const answer = item('a1', 't1', 'agent_message', 'completed', { phase: 'final', content: 'All 3 tests pass.' })
    run([
      ev('item.completed', { item: { ...read, status: 'completed', data: { ...read.data as object, action: { ...(read.data as { action: object }).action, status: 'succeeded', title: 'Read file' } } } }, { turnID: 't1', itemID: read.id }),
      ev('item.completed', { item: exec }, { turnID: 't1', itemID: exec.id }),
      ev('item.completed', { item: answer }, { turnID: 't1', itemID: 'a1' }),
      ev('usage', { usage: { inputTokens: 1200, outputTokens: 80, usdMicros: 5100 } }, { turnID: 't1' }),
      ev('turn.completed', { turn: turn('t1', 'completed', { workedMS: 4200 }) }, { turnID: 't1' }),
    ], state)
    view = project(state)
    expect(view).toHaveLength(2)
    expect(view[1]).toMatchObject({ content: 'All 3 tests pass.', status: 'completed', streaming: false, workedMS: 4200, usage: { inputTokens: 1200, outputTokens: 80, usdMicros: 5100 } })
    const block = view[1].trace![1]
    expect(block.kind).toBe('actions')
    if (block.kind === 'actions') {
      expect(block.items.map(i => i.title)).toEqual(['Read file', 'Ran command'])
      expect(block.items[1].exec).toMatchObject({ argv: ['npm', 'test'], exitCode: 0, stdout: ['ok 3 tests'] })
    }
    expect(activeTurn(state)).toBeUndefined()
    expect(workingLabel(activeTurn(state))).toBe('')
  })

  it('drops an action row that does not validate, and a quiet `other` row', () => {
    const state = run(started('t1', 'go'))
    run([
      ev('item.completed', { item: toolItem('bad', 't1', 'completed', { name: 'x', action: { id: 'f', kind: 'inspect', status: 'succeeded', title: 'x', severity: 'normal', raw: 'leak' } }) }),
      ev('item.completed', { item: toolItem('other', 't1', 'completed', { name: 'y', action: { id: 'g', kind: 'other', status: 'succeeded', title: 'Did y', severity: 'normal' } }) }),
    ], state)
    expect(project(state)[1].trace).toEqual([])
  })
})

describe('a file edit under always_ask', () => {
  it('waits on the approval, then shows the change with its diff', () => {
    const state = run(started('t1', 'Rename the title'))
    const request: Request = {
      id: 'q-t1-e1', sessionID: S, turnID: 't1', kind: 'approval', callID: 'e1', prompt: 'Allow edit_file?',
      payload: { tool: 'edit_file', callID: 'e1', args: { path: 'src/App.vue', old: 'a', new: 'b' } },
      state: 'pending', createdAt: at(5),
    }
    // The approval item as the events verb serves it: the request, plus the
    // feed's waiting row for the call it would authorize.
    const waitingData = {
      ...request,
      action: { id: 'feed-q', kind: 'edit', status: 'waiting', title: 'Updating files', target: 'src/App.vue', severity: 'attention' },
      toolCall: { id: 'approval:e1', name: 'edit_file', status: 'permission_required' },
    }
    run([
      ev('item.started', { item: item('req-q-t1-e1', 't1', 'approval', 'in_progress', { content: request.prompt, data: waitingData }) }, { turnID: 't1' }),
      ev('approval.requested', { request }, { turnID: 't1' }),
      ev('turn.waiting', { turn: turn('t1', 'waiting'), request }, { turnID: 't1' }),
    ], state)

    expect(pendingRequests(state).map(r => r.id)).toEqual(['q-t1-e1'])
    const card = pendingRequestView(pendingRequests(state)[0])
    expect(card).toMatchObject({ kind: 'permission', title: 'Approval required', tool: 'edit_file', target: 'src/App.vue' })
    expect(workingLabel(activeTurn(state), { waitingOn: 'approval' })).toBe('Waiting for approval')
    let view = project(state)
    expect(view[1].status).toBe('waiting')
    const waiting = view[1].trace![0]
    expect(waiting.kind === 'actions' && waiting.items[0]).toMatchObject({ status: 'waiting', severity: 'attention', target: 'src/App.vue', tool: 'edit_file' })

    const resolved = { ...request, state: 'resolved' as const, response: { approved: true }, resolvedBy: 'alice', resolvedAt: at(6) }
    // An approved approval settles undecorated: the call's own row follows.
    const settled = item('req-q-t1-e1', 't1', 'approval', 'completed', { seq: state.items.get('req-q-t1-e1')!.seq, content: request.prompt, data: resolved })
    const edit = toolItem('call-e1', 't1', 'completed', {
      callID: 'e1', name: 'edit_file',
      action: { id: 'feed-e', kind: 'edit', status: 'succeeded', title: 'Edited file', target: 'src/App.vue', outcome: '+1 -1', severity: 'normal', groupKey: 'edit:files', groupTitle: 'Edited files' },
      toolCall: { id: 'e1', name: 'edit_file', status: 'succeeded', mutation: { operation: 'edit_file', changed: true, path: 'src/App.vue', additions: 1, deletions: 1, diff: '@@ -1 +1 @@\n-a\n+b\n' } },
    })
    run([
      ev('item.completed', { item: settled }, { turnID: 't1', itemID: settled.id }),
      ev('approval.resolved', { request: resolved }, { turnID: 't1' }),
      ev('turn.continued', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: edit }, { turnID: 't1', itemID: edit.id }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ], state)
    expect(pendingRequests(state)).toEqual([])
    view = project(state)
    const block = view[1].trace![0]
    expect(block.kind).toBe('actions')
    if (block.kind === 'actions') {
      // An approved call's own row replaces the waiting one.
      expect(block.items).toHaveLength(1)
      expect(block.items[0]).toMatchObject({ title: 'Edited file', outcome: '+1 -1', mutation: { changed: true, path: 'src/App.vue', diff: '@@ -1 +1 @@\n-a\n+b\n' } })
    }
    expect(changedPaths(state.items.get('call-e1')!)).toEqual(['src/App.vue'])
  })

  it('shows a denied call as rejected', () => {
    const state = run(started('t1', 'Delete it'))
    const request: Request = {
      id: 'q-t1-d', sessionID: S, turnID: 't1', kind: 'approval', payload: { tool: 'delete_file', args: '{"path":"README.md"}' },
      state: 'resolved', response: { approved: false }, createdAt: at(5),
    }
    const data = {
      ...request,
      action: { id: 'feed-d', kind: 'edit', status: 'rejected', title: 'File update failed', target: 'README.md', severity: 'error' },
      toolCall: { id: 'approval:d', name: 'delete_file', status: 'rejected' },
    }
    run([ev('item.completed', { item: item('req-q-t1-d', 't1', 'approval', 'completed', { data }) })], state)
    const block = project(state)[1].trace![0]
    expect(block.kind === 'actions' && block.items[0]).toMatchObject({ status: 'rejected', title: 'File update failed', target: 'README.md', tool: 'delete_file' })
  })

  it('draws an approval only from the feed payload the server added', () => {
    const state = run(started('t1', 'Run it'))
    const request: Request = {
      id: 'q-t1-x', sessionID: S, turnID: 't1', kind: 'approval', callID: 'x', state: 'pending', createdAt: at(5),
      payload: { tool: 'exec_command', callID: 'x', args: { argv: ['npm', 'test'] } },
    }
    // Undecorated, the item is still the request the card answers, but no row.
    run([ev('item.started', { item: item('req-q-t1-x', 't1', 'approval', 'in_progress', { data: request }) })], state)
    expect(pendingRequests({ ...state, turns: new Map([['t1', turn('t1', 'waiting')]]) }).map(r => r.id)).toEqual(['q-t1-x'])
    expect(project(state)[1].trace).toEqual([])
    const decorated = {
      ...request,
      action: { id: 'feed-x', kind: 'run', status: 'waiting', title: 'Running command', severity: 'attention', exec: { argv: ['npm', 'test'], status: 'permission_required' } },
      toolCall: { id: 'approval:x', name: 'exec_command', status: 'permission_required' },
    }
    run([ev('item.started', { item: item('req-q-t1-x', 't1', 'approval', 'in_progress', { seq: state.items.get('req-q-t1-x')!.seq, data: decorated }) })], state)
    const block = project(state)[1].trace![0]
    expect(block.kind === 'actions' && block.items[0]).toMatchObject({ id: 'feed-x', status: 'waiting', title: 'Running command', tool: 'exec_command', exec: { argv: ['npm', 'test'] } })
  })

  it('shows an exec approval with its command', () => {
    const request: Request = {
      id: 'q', sessionID: S, turnID: 't1', kind: 'approval', state: 'pending', createdAt: at(1),
      payload: { tool: 'exec_command', args: { argv: ['npm', 'run', 'build'], workdir: 'web' } },
    }
    expect(pendingRequestView(request).exec).toMatchObject({ argv: ['npm', 'run', 'build'], workdir: 'web', status: 'permission_required' })
  })
})

describe('an input request', () => {
  it('asks inline and splits the turn around the answer', () => {
    const state = run(started('t1', 'Build a landing page'))
    const request: Request = { id: 'q-t1-ask', sessionID: S, turnID: 't1', kind: 'input', prompt: 'Which colour scheme?', state: 'pending', createdAt: at(5) }
    run([
      ev('item.completed', { item: item('c', 't1', 'agent_message', 'completed', { content: 'I need one detail.' }) }),
      ev('item.started', { item: item('req-q-t1-ask', 't1', 'input', 'in_progress', { content: request.prompt, data: request }) }),
      ev('input.requested', { request }, { turnID: 't1' }),
      ev('turn.waiting', { turn: turn('t1', 'waiting') }, { turnID: 't1' }),
    ], state)
    const card = pendingRequestView(pendingRequests(state)[0])
    expect(card).toMatchObject({ kind: 'follow_up', title: 'Clarification needed', questions: [{ id: 'answer', question: 'Which colour scheme?' }] })
    let view = project(state)
    const waiting = view[1].trace!.at(-1)!
    expect(waiting.kind === 'actions' && waiting.items[0]).toMatchObject({ kind: 'clarify', status: 'waiting' })

    run([
      ev('input.resolved', { request: { ...request, state: 'resolved', response: { answer: 'Dark' }, resolvedBy: 'alice', resolvedAt: at(9) } }, { turnID: 't1' }),
      ev('turn.continued', { turn: turn('t1', 'running') }, { turnID: 't1' }),
      ev('item.completed', { item: item('a', 't1', 'agent_message', 'completed', { phase: 'final', content: 'Dark it is.' }) }),
      ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' }),
    ], state)
    view = project(state)
    expect(view.map(m => [m.role, m.content, m.questionPrompt ?? ''])).toEqual([
      ['user', 'Build a landing page', ''],
      ['assistant', '', ''],
      ['user', 'Dark', 'Which colour scheme?'],
      ['assistant', 'Dark it is.', ''],
    ])
    expect(view[1].trace![0]).toMatchObject({ kind: 'progress', message: 'I need one detail.' })
    expect(pendingRequests(state)).toEqual([])
  })
})

describe('steering', () => {
  it('puts the steer where it arrived and keeps one turn', () => {
    const state = run(started('t1', 'Add a footer'))
    run([
      ev('item.completed', { item: item('c', 't1', 'agent_message', 'completed', { content: 'Adding a footer.' }) }),
      ev('turn.steered', { item: item('steer-1', 't1', 'user_message', 'completed', { content: 'Make it sticky', data: { steer: true } }) }, { turnID: 't1' }),
      ev('item.started', { item: item('a', 't1', 'agent_message', 'in_progress') }, { itemID: 'a' }),
      ev('item.delta', { delta: 'Sticky footer added.' }, { itemID: 'a' }),
    ], state)
    const view = project(state)
    expect(view.map(m => [m.role, m.content, !!m.steer])).toEqual([
      ['user', 'Add a footer', false],
      ['assistant', 'Adding a footer.', false],
      ['user', 'Make it sticky', true],
      ['assistant', 'Sticky footer added.', false],
    ])
    expect(view[1]).toMatchObject({ status: 'completed', final: false })
    expect(view[3]).toMatchObject({ status: 'running', streaming: true, final: true })
    // The optimistic steer leaves once the journal has it.
    const pending = [{ id: 'o1', content: 'Make it sticky', createdAt: at(1), steer: true }]
    expect(settledOptimistic(view, pending)).toEqual([])
    expect(mergeOptimistic(view, pending)).toHaveLength(4)
  })
})

describe('interrupt, failure and continue', () => {
  it('ends an interrupted turn, then continues it as a new turn', () => {
    const state = run(started('t1', 'Refactor'))
    run([
      ev('turn.continued', { turn: turn('t1', 'running', { cancelRequested: true }) }, { turnID: 't1' }),
    ], state)
    expect(project(state)[1].status).toBe('stopping')
    expect(workingLabel(activeTurn(state))).toBe('Stopping…')
    run([ev('turn.interrupted', { turn: turn('t1', 'interrupted', { workedMS: 900 }) }, { turnID: 't1' })], state)
    expect(project(state)[1]).toMatchObject({ status: 'interrupted', streaming: false })
    expect(canContinue(state)?.id).toBe('t1')

    run([
      ev('turn.started', { turn: turn('t2', 'queued', { parentTurnID: 't1', createdAt: at(30) }) }, { turnID: 't2' }),
      ev('item.completed', { item: item('in-t2', 't2', 'user_message', 'completed', { content: 'Continue from where you stopped.' }) }),
    ], state)
    expect(canContinue(state)).toBeUndefined()
    expect(activeTurn(state)?.id).toBe('t2')
  })

  it('shows a failure with its message and offers to continue', () => {
    const state = run(started('t1', 'Deploy'))
    run([ev('turn.failed', { turn: turn('t1', 'failed', { error: { message: 'no model: choose one for the session' } }) }, { turnID: 't1' })], state)
    const view = project(state)
    expect(view[1]).toMatchObject({ status: 'failed', error: 'no model: choose one for the session' })
    expect(canContinue(state)?.status).toBe('failed')
  })

  it('cancels what a turn waited on once it ended', () => {
    const state = run(started('t1', 'x'))
    const request: Request = { id: 'q', sessionID: S, turnID: 't1', kind: 'approval', payload: { tool: 'exec_command' }, state: 'pending', createdAt: at(3) }
    run([
      ev('approval.requested', { request }),
      ev('turn.interrupted', { turn: turn('t1', 'interrupted') }),
    ], state)
    expect(pendingRequests(state)).toEqual([])
  })
})

describe('reconnect', () => {
  it('resumes after afterSequence without applying an event twice', () => {
    const all = [
      ...started('t1', 'hello'),
      ev('item.started', { item: item('a', 't1', 'agent_message', 'in_progress') }, { itemID: 'a' }),
      ev('item.delta', { delta: 'Hel' }, { itemID: 'a' }),
      ev('item.delta', { delta: 'lo!' }, { itemID: 'a' }),
      ev('item.completed', { item: item('a', 't1', 'agent_message', 'completed', { seq: 2, content: 'Hello!' }) }, { itemID: 'a' }),
      ev('turn.completed', { turn: turn('t1', 'completed') }),
    ]
    const whole = run(all)

    // The stream drops after the first delta; the reconnect asks for
    // afterSequence = lastSeq and the server replays with an overlap.
    const state = run(all.slice(0, 5))
    expect(state.lastSeq).toBe(5)
    expect(project(state)[1].content).toBe('Hel')
    run(all.slice(3), state)
    expect(project(state)).toEqual(project(whole))
    expect(project(state)[1].content).toBe('Hello!')
  })

  it('loads a transcript page, then follows the journal from its sequence', () => {
    const state = emptyState(S)
    applyItems(state, [
      item('in-t1', 't1', 'user_message', 'completed', { content: 'earlier' }),
      item('a', 't1', 'agent_message', 'completed', { content: 'earlier answer', phase: 'final' }),
    ])
    state.lastSeq = 40
    run([ev('turn.completed', { turn: turn('t1', 'completed') }, { seq: 12 })], state)
    expect(state.turns.has('t1')).toBe(false)
    run([ev('turn.completed', { turn: turn('t1', 'completed') }, { seq: 41 })], state)
    expect(project(state).map(m => m.content)).toEqual(['earlier', 'earlier answer'])
  })
})

describe('the plan', () => {
  it('follows x.apps.plan while the turn runs', () => {
    const state = run(started('t1', 'Build it'))
    run([
      ev('x.apps.plan', { steps: [{ content: 'Scaffold', activeForm: 'Scaffolding', status: 'in_progress' }, { content: 'Test', activeForm: 'Testing', status: 'pending' }] }, { turnID: 't1' }),
    ], state)
    expect(activePlan(state)).toMatchObject({ turnID: 't1', plan: { steps: [{ content: 'Scaffold', status: 'in_progress' }, { content: 'Test' }] } })
    run([
      ev('x.apps.plan', { steps: [{ content: 'Scaffold', activeForm: 'Scaffolding', status: 'completed' }, { content: 'Test', activeForm: 'Testing', status: 'in_progress' }] }, { turnID: 't1' }),
    ], state)
    expect(activePlan(state)?.plan.steps.map(s => s.status)).toEqual(['completed', 'in_progress'])
    // An invalid update (two steps in progress) leaves the last good plan.
    run([ev('x.apps.plan', { steps: [{ content: 'a', status: 'in_progress' }, { content: 'b', status: 'in_progress' }] }, { turnID: 't1' })], state)
    expect(activePlan(state)?.plan.steps.map(s => s.status)).toEqual(['completed', 'in_progress'])
    run([ev('turn.completed', { turn: turn('t1', 'completed') }, { turnID: 't1' })], state)
    expect(activePlan(state)).toBeUndefined()
  })
})

describe('attachments', () => {
  it('shows the uploads a message carried, sent and once the journal has it', () => {
    const pending = [{ id: 'o1', content: 'look at this', createdAt: at(1), attachments: ['att-1'] }]
    expect(mergeOptimistic([], pending)[0]).toMatchObject({ role: 'user', optimistic: true, attachments: ['att-1'] })
    const state = run([
      ev('turn.started', { turn: turn('t1', 'queued') }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-t1', 't1', 'user_message', 'completed', { content: 'look at this', data: { attachments: ['att-1', 'att-2'], skills: ['x'] } }) }),
    ])
    expect(project(state)[0]).toMatchObject({ role: 'user', content: 'look at this', attachments: ['att-1', 'att-2'] })
    // A message of files only is still the person's message.
    const filesOnly = run([
      ev('turn.started', { turn: turn('t2', 'queued') }, { turnID: 't2' }),
      ev('item.completed', { item: item('in-t2', 't2', 'user_message', 'completed', { data: { attachments: ['att-3'] } }) }),
    ])
    expect(project(filesOnly)[0]).toMatchObject({ role: 'user', content: '', attachments: ['att-3'] })
  })
})

describe('pendingRequestView', () => {
  it('flags invalid exec_command approval disclosures', () => {
    const invalidView = pendingRequestView({
      id: 'req-bad',
      sessionID: S,
      turnID: 't1',
      kind: 'approval',
      state: 'pending',
      payload: {
        tool: 'apps.exec_command',
        args: { workdir: '../escape', timeoutSeconds: 999 },
        reason: 'Run a command',
      },
      createdAt: at(1),
    })
    expect(invalidView.kind).toBe('permission')
    expect(invalidView.exec).toBeUndefined()
    expect(invalidView.execDisclosureInvalid).toBe(true)

    const validView = pendingRequestView({
      id: 'req-good',
      sessionID: S,
      turnID: 't1',
      kind: 'approval',
      state: 'pending',
      payload: {
        tool: 'apps.exec_command',
        args: { argv: ['npm', 'test'], workdir: '.', timeoutSeconds: 30, component: 'web' },
        reason: 'Run tests',
      },
      createdAt: at(2),
    })
    expect(validView.execDisclosureInvalid).toBeUndefined()
    expect(validView.exec).toMatchObject({ argv: ['npm', 'test'], component: 'web', workdir: '.', timeoutSeconds: 30 })
  })

  it('parses structured questions and options from input requests', () => {
    const view = pendingRequestView({
      id: 'req-input',
      sessionID: S,
      turnID: 't1',
      kind: 'input',
      state: 'pending',
      prompt: 'Fallback prompt',
      payload: {
        questions: [
          {
            id: 'auth',
            header: 'Auth',
            question: 'Which auth provider?',
            options: [{ label: 'Railgrid Auth', description: 'Built-in auth' }, { label: 'None' }],
            isOther: true,
          },
        ],
      },
      createdAt: at(3),
    })
    expect(view.kind).toBe('follow_up')
    expect(view.questions).toEqual([
      {
        id: 'auth',
        header: 'Auth',
        question: 'Which auth provider?',
        options: [{ label: 'Railgrid Auth', description: 'Built-in auth' }, { label: 'None' }],
        isOther: true,
      },
    ])
  })
})

describe('snapshot hydration', () => {
  it('folds completed turns, usage, workedMS, active plans, and eventSeq without activeTurn flash', () => {
    const state = emptyState(S)
    applySnapshot(state, {
      session: {
        id: S, createdBy: 'alice', visibility: 'private', eventSeq: 721, itemSeq: 4, createdAt: at(0), updatedAt: at(10),
      },
      items: [
        item('in-1', 't1', 'user_message', 'completed', { content: 'Build' }),
        item('out-1', 't1', 'agent_message', 'completed', { content: 'Done', phase: 'final' }),
      ],
      turns: [
        turn('t1', 'completed', { workedMS: 5120, usage: { inputTokens: 1500, outputTokens: 250, usdMicros: 0 } }),
      ],
      requests: [],
      eventSeq: 721,
    })

    expect(state.lastSeq).toBe(721)
    expect(activeTurn(state)).toBeUndefined()
    expect(workingLabel(activeTurn(state))).toBe('')
    const view = project(state)
    expect(view[1]).toMatchObject({ status: 'completed', streaming: false, workedMS: 5120, usage: { inputTokens: 1500, outputTokens: 250 } })

    // Replaying or receiving an older seq <= 721 must be ignored.
    applyEvent(state, ev('turn.started', { turn: turn('t1', 'running') }, { seq: 2, turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()
    // Even if a stale event arrived past lastSeq with lower revision/non-terminal status, terminal status wins.
    applyEvent(state, ev('turn.started', { turn: turn('t1', 'running', { startedAt: at(1) }) }, { seq: 722, turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()
  })

  it('restores active-turn plan from snapshot events', () => {
    const state = emptyState(S)
    applySnapshot(state, {
      items: [
        item('in-1', 't2', 'user_message', 'completed', { content: 'Plan it' }),
      ],
      turns: [
        turn('t2', 'running'),
      ],
      requests: [],
      events: [
        ev('x.apps.plan', { steps: [{ content: 'Read', status: 'completed' }, { content: 'Edit', status: 'in_progress' }] }, { seq: 50, turnID: 't2' }),
      ],
      eventSeq: 55,
    })
    expect(state.lastSeq).toBe(55)
    expect(activeTurn(state)?.id).toBe('t2')
    expect(activePlan(state)?.plan.steps.map(s => s.status)).toEqual(['completed', 'in_progress'])
  })

  it('prepends older history pages via applyHistoryPage without overwriting lastSeq', () => {
    const state = emptyState(S)
    applySnapshot(state, {
      items: [
        item('in-2', 't2', 'user_message', 'completed', { seq: 11, content: 'Second' }),
        item('out-2', 't2', 'agent_message', 'completed', { seq: 12, content: 'Second reply', phase: 'final' }),
      ],
      turns: [turn('t2', 'completed')],
      requests: [],
      eventSeq: 50,
    })
    expect(oldestItemSeq(state)).toBe(11)

    applyHistoryPage(state, {
      items: [
        item('in-1', 't1', 'user_message', 'completed', { seq: 9, content: 'First' }),
        item('out-1', 't1', 'agent_message', 'completed', { seq: 10, content: 'First reply', phase: 'final' }),
      ],
      turns: [turn('t1', 'completed')],
      requests: [],
      eventSeq: 99,
    })
    expect(oldestItemSeq(state)).toBe(9)
    expect(state.lastSeq).toBe(50)
    expect(project(state).map(m => m.content)).toEqual(['First', 'First reply', 'Second', 'Second reply'])
  })

  it('transitions queued or waiting turns to running on turn.running without reviving completed turns', () => {
    const state = run([
      ev('turn.started', { turn: turn('t1', 'queued', { revision: 1 }) }, { turnID: 't1' }),
      ev('item.completed', { item: item('in-1', 't1', 'user_message', 'completed', { content: 'Go' }) }, { turnID: 't1', itemID: 'in-1' }),
    ])
    expect(project(state)[1].status).toBe('pending')

    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 3, startedAt: at(2) }) }, { turnID: 't1' }))
    expect(activeTurn(state)?.status).toBe('running')
    expect(project(state)[1].status).toBe('running')

    applyEvent(state, ev('turn.waiting', { turn: turn('t1', 'waiting', { revision: 4 }) }, { turnID: 't1' }))
    expect(project(state)[1].status).toBe('waiting')

    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 6 }) }, { turnID: 't1' }))
    expect(project(state)[1].status).toBe('running')

    applyEvent(state, ev('turn.completed', { turn: turn('t1', 'completed', { revision: 7, workedMS: 500 }) }, { turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()

    applyEvent(state, ev('turn.running', { turn: turn('t1', 'running', { revision: 5 }) }, { turnID: 't1' }))
    expect(activeTurn(state)).toBeUndefined()
  })
})
