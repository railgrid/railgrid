import { describe, expect, it } from 'vitest'
import type { Item, Request, Run, RunTrace } from './types'
import { replyAnswer, requestArgs, requestQuestions, requestTool, runChecks, runOutcome, runSummary, traceState, traceView } from './runs'

const at = '2026-12-05T10:00:00Z'

describe('runSummary', () => {
  it('reads the Run object, tolerating a missing status', () => {
    const run = {
      metadata: { name: 'r1', creationTimestamp: at },
      spec: { agentRef: 'helper', trigger: 'schedule', inputPreview: 'do it' },
    } as Run
    expect(runSummary(run)).toMatchObject({ id: 'r1', agent: 'helper', trigger: 'schedule', class: 'background', phase: 'Pending', inputTokens: 0, createdAt: at, harness: false })
  })

  it('takes the session from the turn and marks channel runs interactive and harness runs', () => {
    const run = {
      metadata: { name: 'r2' },
      spec: { agentRef: 'a', trigger: 'channel', harnessSettings: { model: 'x' } },
      status: { phase: 'Succeeded', turn: { sessionID: 's9', turnID: 't9' }, usage: { inputTokens: 3, usdMicros: 7 } },
    } as Run
    expect(runSummary(run)).toMatchObject({ class: 'interactive', phase: 'Succeeded', sessionID: 's9', inputTokens: 3, usdMicros: 7, harness: true })
  })
})

describe('requests', () => {
  it('reads an engine approval and a harness approval as JSON text', () => {
    expect(requestTool({ tool: 'github__merge', args: { pr: 7 } })).toBe('github__merge')
    expect(requestArgs({ tool: 'github__merge', args: { pr: 7 } })).toBe('{"pr":7}')
    expect(requestArgs({ tool: 'Bash', input: '{"command":"ls"}' })).toBe('{"command":"ls"}')
    expect(requestArgs(undefined)).toBe('')
  })

  it('reads a harness\'s several questions', () => {
    expect(requestQuestions({ question: 'q', questions: [{ question: 'Which?', options: [{ label: 'a' }, { nope: 1 }] }, { id: 'x', prompt: 'Why?' }] })).toEqual([
      { id: '0', prompt: 'Which?', options: [{ label: 'a' }] },
      { id: 'x', prompt: 'Why?' },
    ])
    expect(requestQuestions({ tool: 'x' })).toBeUndefined()
  })

  it('sends an answer as text, several as JSON', () => {
    expect(replyAnswer('  main ')).toBe('main')
    expect(replyAnswer({ a: 'x' })).toBe('{"a":"x"}')
  })
})

describe('trace', () => {
  const item = (id: string, type: string, status: string, extra: Partial<Item> = {}): Item =>
    ({ sessionID: 's', seq: 0, id, turnID: 't', type, status, createdAt: at, updatedAt: at, ...extra })

  it('projects the turn into request, answer, steps and the pending approval', () => {
    const req: Request = { id: 'q1', sessionID: 's', turnID: 't', kind: 'approval', state: 'pending', payload: { tool: 'deploy', args: { env: 'prod' } }, createdAt: at }
    const trace: RunTrace = {
      runId: 'r', sessionID: 's', turnID: 't',
      turn: { id: 't', sessionID: 's', actor: 'system', status: 'waiting', createdAt: at },
      items: [
        item('in', 'user_message', 'completed', { seq: 1, content: 'Summarize the failures' }),
        item('m1', 'agent_message', 'completed', { seq: 2, content: 'Looking.' }),
        item('t1', 'tool_call', 'completed', { seq: 3, content: 'ok', data: { callID: 'c1', name: 'logs', arguments: '{}' } }),
        item('t2', 'tool_call', 'failed', { seq: 4, content: 'boom', data: { callID: 'c2', name: 'edges', error: true } }),
        item('q-q1', 'approval', 'in_progress', { seq: 5, data: req }),
      ],
      events: [], next: 0,
    }
    const view = traceView(traceState(trace), 't')
    expect(view.input).toBe('Summarize the failures')
    expect(view.steps.map(s => [s.tool, s.outcome])).toEqual([['logs', 'ok'], ['edges', 'error']])
    expect(view.pending).toEqual({ inboxID: 'q1', kind: 'approval', tool: 'deploy', args: '{"env":"prod"}' })
  })

  it('records a decided approval as a step and keeps the answer', () => {
    const req: Request = { id: 'q1', sessionID: 's', turnID: 't', kind: 'approval', state: 'resolved', response: { approved: false }, payload: { tool: 'deploy', args: {} }, createdAt: at }
    const trace: RunTrace = {
      runId: 'r', sessionID: 's', turnID: 't',
      turn: { id: 't', sessionID: 's', actor: 'system', status: 'failed', error: { message: 'model down' }, createdAt: at },
      items: [item('q-q1', 'approval', 'completed', { seq: 1, data: req }), item('m', 'agent_message', 'completed', { seq: 2, content: 'Not deployed.' })],
      events: [], next: 0,
    }
    const view = traceView(traceState(trace), 't')
    expect(view.steps).toEqual([{ id: 'q-q1', tool: 'deploy', args: '{}', outcome: 'denied' }])
    expect(view.output).toBe('Not deployed.')
    expect(view.error).toBe('model down')
    expect(view.pending).toBeUndefined()
  })
})

describe('run checks', () => {
  const run = (status: Record<string, unknown>) => ({ metadata: { name: 'r' }, spec: { agentRef: 'a', trigger: 'api' }, status } as unknown as Run)

  it('says a run waits for its next attempt, or ran out of them', () => {
    expect(runChecks(run({ phase: 'Pending', conditions: [{ type: 'TurnStarted', status: 'False', reason: 'RetryScheduled', message: 'next attempt at 10:01' }] })))
      .toEqual([{ type: 'TurnStarted', title: 'Retry', tone: 'warning', status: 'Retry scheduled', message: 'next attempt at 10:01' }])
    expect(runChecks(run({ phase: 'Failed', conditions: [{ type: 'TurnStarted', status: 'False', reason: 'RetriesExhausted', message: '24 attempts' }] }))[0])
      .toMatchObject({ tone: 'danger', status: 'Retries exhausted' })
  })

  it('shows the deadline, the structured result and the callback', () => {
    const checks = runChecks(run({ phase: 'Failed', conditions: [
      { type: 'DeadlineExceeded', status: 'True', reason: 'DeadlineExceeded', message: 'ran past 600s' },
      { type: 'StructuredResult', status: 'False', reason: 'Invalid', message: 'missing field x' },
      { type: 'CallbackDelivered', status: 'True', reason: 'Delivered' },
    ] }))
    expect(checks.map(c => [c.type, c.tone, c.status])).toEqual([
      ['DeadlineExceeded', 'danger', 'Deadline exceeded'],
      ['StructuredResult', 'danger', 'Invalid'],
      ['CallbackDelivered', 'success', 'Delivered'],
    ])
    expect(runChecks(run({ phase: 'Succeeded', conditions: [{ type: 'StructuredResult', status: 'True', reason: 'Valid', message: 'sha256:ab, 120 bytes' }] }))[0])
      .toMatchObject({ tone: 'success', status: 'Valid' })
  })

  it('announces a run that ended or parked, and nothing for one still working', () => {
    expect(runOutcome(run({ phase: 'Succeeded' }))).toEqual({ tone: 'ok', text: 'finished.' })
    expect(runOutcome(run({ phase: 'Failed', message: 'model down' }))).toEqual({ tone: 'error', text: 'failed: model down' })
    expect(runOutcome(run({ phase: 'PendingApproval' }))?.tone).toBe('info')
    expect(runOutcome(run({ phase: 'Running' }))).toBeUndefined()
  })

  it('projects subagent items into RunTraceView steps', () => {
    const trace: RunTrace = {
      runId: 'r', sessionID: 's', turnID: 't',
      turn: { id: 't', sessionID: 's', actor: 'alice', status: 'completed', createdAt: '2026-12-05T10:00:00Z' },
      items: [
        {
          sessionID: 's', seq: 1, id: 'sa-t-sub1', turnID: 't', type: 'subagent', status: 'completed',
          content: 'Checked files.', createdAt: '2026-12-05T10:00:01Z', updatedAt: '2026-12-05T10:00:02Z',
          data: { id: 'sub1', role: 'Explorer', prompt: 'Inspect repo', status: 'completed', final: 'Checked files.', durationMs: 250 },
        },
      ],
      events: [],
    }
    const view = traceView(traceState(trace), 't')
    expect(view.steps).toEqual([{
      id: 'sa-t-sub1',
      tool: 'Subagent: Explorer',
      args: 'Inspect repo',
      result: 'Checked files.',
      outcome: 'ok',
      error: undefined,
      durationMS: 250,
      at: '2026-12-05T10:00:01Z',
    }])
  })
})
