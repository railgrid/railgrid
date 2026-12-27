import { describe, expect, it } from 'vitest'
import {
  countDelegatedActionable,
  groupSubagentChildren,
  isDetachedGroupStatus,
  isTerminalGroupStatus,
  mergeDelegatedPullRequests,
  workerStateLabel,
} from './delegatedWorkbench'
import type { SubagentChildEntry } from '../types'
import delegatedGroupSource from '../components/DelegatedSubagentGroup.vue?raw'
import agentWorkbenchSource from '../views/AgentWorkbench.vue?raw'
import threadsWorkspaceSource from '../views/ThreadsWorkspace.vue?raw'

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
    expect(prs[0].state).toBe('open')

    const terminalPrs = mergeDelegatedPullRequests([], [
      { ...groups[0], groupStatus: { label: 'Merged', tone: 'success', badges: [{ label: 'PR #6', href: 'https://github.com/org/repo/pull/6' }] } },
      { ...groups[0], groupStatus: { label: 'Closed', tone: 'warning', badges: [{ label: 'PR #7', href: 'https://github.com/org/repo/pull/7' }] } },
    ])
    expect(terminalPrs.map(p => [p.number, p.state])).toEqual([[6, 'merged'], [7, 'closed']])
  })

  it('recognizes detached/terminal group statuses and filters out detached groups', () => {
    expect(isDetachedGroupStatus({ label: 'Detached' })).toBe(true)
    expect(isDetachedGroupStatus({ label: 'Merged' })).toBe(false)
    expect(isTerminalGroupStatus({ label: 'Merged' })).toBe(true)
    expect(isTerminalGroupStatus({ label: 'Closed' })).toBe(true)
    expect(isTerminalGroupStatus({ label: 'Cancelled' })).toBe(true)
    expect(isTerminalGroupStatus({ label: 'Detached' })).toBe(true)
    expect(isTerminalGroupStatus({ label: 'Waiting' })).toBe(false)
    expect(isTerminalGroupStatus({ label: 'PR Open' })).toBe(false)

    const groups = groupSubagentChildren([
      child({
        sessionId: 's-detached',
        subagent: {
          groupId: 'g-detached',
          groupTitle: 'Old task',
          kindLabel: 'Delegated',
          addon: 'sample',
          role: 'Implementer',
          roleKind: 'worker',
          contextMode: 'parent-snapshot',
          workerState: 'done',
          groupStatus: { label: 'Detached', tone: 'neutral', updatedAt: '2026-12-26T20:05:00Z' },
        },
      }),
      child({
        sessionId: 's-merged',
        subagent: {
          groupId: 'g-merged',
          groupTitle: 'Merged task',
          kindLabel: 'Delegated',
          addon: 'sample',
          role: 'Implementer',
          roleKind: 'worker',
          contextMode: 'parent-snapshot',
          workerState: 'done',
          groupStatus: { label: 'Merged', tone: 'success', updatedAt: '2026-12-26T20:06:00Z' },
        },
      }),
    ])
    expect(groups.map(g => g.groupId)).toEqual(['g-merged'])
  })

  it('wires terminal Stop hiding, detach toast, and synchronous workbench blur', () => {
    expect(delegatedGroupSource).toContain('isTerminalGroupStatus')
    expect(delegatedGroupSource).toContain('showCancelAction')
    expect(delegatedGroupSource).toContain('showDetachAction')

    expect(threadsWorkspaceSource).toContain('const delegatedBusyAction = ref(false)')
    expect(threadsWorkspaceSource).toContain(':busy-action="delegatedBusyAction"')
    expect(threadsWorkspaceSource).toContain("toast('ok', 'Detached from thread.')")
    expect(threadsWorkspaceSource).toContain("toast('ok', 'Stopped delegated group.')")

    expect(agentWorkbenchSource).toContain("flush: 'sync'")
    expect(agentWorkbenchSource).toContain('focused.blur()')
    expect(agentWorkbenchSource).toContain(':inert="!isActive(')
  })

  it('sorts children chronologically within each group with sessionId tie-break', () => {
    const groups = groupSubagentChildren([
      child({ sessionId: 's-aud-2', createdAt: '2026-12-26T20:05:00Z', subagent: { ...child().subagent, role: 'Auditor 2' } }),
      child({ sessionId: 's-rev', createdAt: '2026-12-26T20:02:00Z', subagent: { ...child().subagent, role: 'Reviewer' } }),
      child({ sessionId: 's-aud-1', createdAt: '2026-12-26T20:05:00Z', subagent: { ...child().subagent, role: 'Auditor 1' } }),
      child({ sessionId: 's-impl', createdAt: '2026-12-26T20:00:00Z', subagent: { ...child().subagent, role: 'Implementer' } }),
    ])
    expect(groups).toHaveLength(1)
    expect(groups[0].children.map(c => c.sessionId)).toEqual(['s-impl', 's-rev', 's-aud-1', 's-aud-2'])
  })

  it('renders optional worker summary and model in DelegatedSubagentGroup', () => {
    expect(delegatedGroupSource).toContain('child.subagent.summary')
    expect(delegatedGroupSource).toContain('child.subagent.model')
  })
})
