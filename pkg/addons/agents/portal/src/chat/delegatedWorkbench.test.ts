import { describe, expect, it } from 'vitest'
import {
  countDelegatedActionable,
  groupSubagentChildren,
  mergeDelegatedPullRequests,
  workerStateLabel,
} from './delegatedWorkbench'
import type { SubagentChildEntry } from '../types'

function child(overrides: Partial<SubagentChildEntry> = {}): SubagentChildEntry {
  return {
    agentRef: 'claude-code',
    sessionId: 's-impl',
    title: 'Implementer',
    visibility: 'private',
    parentSessionId: 's-main',
    parentItemSeq: 4,
    subagent: {
      groupId: 'g-1',
      groupTitle: 'Add Reverse helper',
      kindLabel: 'Orchestrator',
      addon: 'orchestrator',
      role: 'Implementer',
      roleKind: 'worker',
      contextMode: 'parent-snapshot',
      workerState: 'waiting',
    },
    createdAt: '2026-12-26T20:00:00Z',
    updatedAt: '2026-12-26T20:01:00Z',
    ...overrides,
  }
}

describe('delegatedWorkbench', () => {
  it('groups children by groupId and surfaces pending approval unread count', () => {
    const groups = groupSubagentChildren([
      child(),
      child({
        sessionId: 's-rev',
        title: 'Reviewer',
        subagent: {
          groupId: 'g-1',
          groupTitle: 'Add Reverse helper',
          kindLabel: 'Orchestrator',
          addon: 'orchestrator',
          role: 'Reviewer',
          roleKind: 'reviewer',
          contextMode: 'artifacts-only',
          workerState: 'blocked',
          groupStatus: { label: 'PR Open', tone: 'info', updatedAt: '2026-12-26T20:02:00Z', badges: [{ label: 'PR #5', href: 'https://github.com/org/repo/pull/5' }] },
        },
        pendingRequests: [{ id: 'req-1', turnId: 't-1', kind: 'approval', prompt: 'Allow bash?', createdAt: '2026-12-26T20:02:00Z' }],
      }),
    ])
    expect(groups).toHaveLength(1)
    expect(groups[0].groupStatus?.label).toBe('PR Open')
    expect(groups[0].hasUnread).toBe(true)
    expect(countDelegatedActionable(groups)).toBe(1)
    expect(workerStateLabel('blocked')).toBe('Needs attention')
    const prs = mergeDelegatedPullRequests([], groups)
    expect(prs).toHaveLength(1)
    expect(prs[0].number).toBe(5)
  })
})
