import { describe, expect, it } from 'vitest'
import { isSyntheticSubagentWaitFocus, subagentLiveActivity, subagentVerbLabel, subagentWaitingFocus } from './subagentPresentation'
import type { SubagentCall } from './types'

function makeSubagent(overrides: Partial<SubagentCall> = {}): SubagentCall {
  return {
    itemID: 'sa-1',
    seq: 1,
    id: 'sub-1',
    role: 'Vue 3 Portal Engineer',
    status: 'running',
    steps: [],
    ...overrides,
  }
}

describe('subagentPresentation', () => {
  it('maps subagent statuses to verb labels', () => {
    expect(subagentVerbLabel('running')).toBe('Running')
    expect(subagentVerbLabel('completed')).toBe('Completed')
    expect(subagentVerbLabel('failed')).toBe('Failed')
    expect(subagentVerbLabel('cancelled')).toBe('Stopped')
  })

  it('prefers the latest running non-meta tool step with inferred kind', () => {
    const sub = makeSubagent({
      steps: [
        { id: 't1', kind: 'tool', name: 'read_file', args: JSON.stringify({ path: 'src/App.vue' }), status: 'completed' },
        { id: 't2', kind: 'tool', name: 'edit_file', args: JSON.stringify({ path: 'src/views/NotebookView.vue' }), status: 'in_progress' },
        { id: 't3', kind: 'tool', name: 'MCP Tool update_focus', args: '{"focus":"ignore"}', status: 'in_progress' },
        { id: 'm1', kind: 'message', text: 'Commentary after tool start' },
      ],
    })
    expect(subagentLiveActivity(sub)).toBe('Editing NotebookView.vue')

    const execSub = makeSubagent({
      steps: [
        { id: 't1', kind: 'tool', name: 'run_command', args: JSON.stringify({ command: 'go test -race ./internal/dag' }), status: 'running' },
      ],
    })
    expect(subagentLiveActivity(execSub)).toBe('Running go test -race ./internal/dag')
  })

  it('falls back to completed non-meta tool, commentary preview, or generic Thinking… for reasoning', () => {
    expect(subagentLiveActivity(makeSubagent({
      steps: [
        { id: 't1', kind: 'tool', name: 'read_file', args: JSON.stringify({ path: 'pkg/foo.go' }), status: 'completed' },
        { id: 't2', kind: 'tool', name: 'platform__update_steps', status: 'completed' },
      ],
    }))).toBe('Read foo.go')

    expect(subagentLiveActivity(makeSubagent({
      steps: [
        { id: 't1', kind: 'tool', name: 'run_command', args: JSON.stringify({ command: 'go test ./...' }), status: 'failed' },
      ],
    }))).toBe('Failed go test ./...')

    expect(subagentLiveActivity(makeSubagent({
      steps: [
        { id: 't1', kind: 'tool', name: 'read_file', args: JSON.stringify({ path: 'pkg/foo.go' }), status: 'completed' },
        { id: 'm1', kind: 'message', text: '### **Checking** `RLS` policies\nSecond line' },
      ],
    }))).toBe('Checking RLS policies')

    expect(subagentLiveActivity(makeSubagent({
      steps: [
        { id: 'r1', kind: 'reasoning', text: 'Secret chain of thought should never leak' },
      ],
    }))).toBe('Thinking…')

    expect(subagentLiveActivity(makeSubagent({ steps: [] }))).toBe('')
  })

  it('formats waiting focus copy for 0, 1, 2, 3, and 4+ running subagents', () => {
    expect(subagentWaitingFocus([])).toBe('')
    expect(subagentWaitingFocus([makeSubagent({ status: 'completed' })])).toBe('')

    expect(subagentWaitingFocus([
      makeSubagent({ role: 'Vue 3 Portal Engineer', steps: [] }),
    ])).toBe('Waiting on Vue 3 Portal Engineer')

    expect(subagentWaitingFocus([
      makeSubagent({
        role: 'Vue 3 Portal Engineer',
        steps: [{ id: 't1', kind: 'tool', name: 'run_command', args: JSON.stringify({ command: 'vitest run' }), status: 'in_progress' }],
      }),
    ])).toBe('Waiting on Vue 3 Portal Engineer · Running vitest run')

    expect(subagentWaitingFocus([
      makeSubagent({ id: 'a', role: 'DAG Engineer' }),
      makeSubagent({ id: 'b', role: 'Vue 3 Portal Engineer' }),
      makeSubagent({ id: 'c', role: 'Store Engineer', status: 'completed' }),
    ])).toBe('Waiting on 2 subagents · DAG Engineer, Vue 3 Portal Engineer')

    expect(subagentWaitingFocus([
      makeSubagent({ id: 'a', role: 'Alpha' }),
      makeSubagent({ id: 'b', role: 'Beta' }),
      makeSubagent({ id: 'c', role: 'Gamma' }),
      makeSubagent({ id: 'd', role: 'Delta' }),
    ])).toBe('Waiting on 4 subagents · Alpha, Beta, +2 more')

    // Deduplicates aliased trace entries sharing the same canonical id, keeping the latest.
    expect(subagentWaitingFocus([
      makeSubagent({ id: 'same', role: 'Subagent', steps: [] }),
      makeSubagent({
        id: 'same',
        role: 'Vue 3 Portal Engineer',
        steps: [{ id: 't1', kind: 'tool', name: 'edit_file', args: JSON.stringify({ path: 'src/App.vue' }), status: 'in_progress' }],
      }),
    ])).toBe('Waiting on Vue 3 Portal Engineer · Editing App.vue')
  })

  it('detects synthetic subagent waiting focus without matching unrelated explicit focus', () => {
    const subs = [
      makeSubagent({ role: 'Vue 3 Portal Engineer', agentType: 'portal-worker', status: 'completed' }),
    ]
    expect(isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer', subs)).toBe(true)
    expect(isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer · Editing App.vue', subs)).toBe(true)
    expect(isSyntheticSubagentWaitFocus('Waiting on portal-worker', subs)).toBe(true)
    expect(isSyntheticSubagentWaitFocus('Waiting on 2 subagents · Alpha, Beta', subs)).toBe(true)
    expect(isSyntheticSubagentWaitFocus('Waiting on subagent', subs)).toBe(true)
    expect(isSyntheticSubagentWaitFocus('Waiting on CI approval', subs)).toBe(false)
    expect(isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer', [])).toBe(false)
  })
})
