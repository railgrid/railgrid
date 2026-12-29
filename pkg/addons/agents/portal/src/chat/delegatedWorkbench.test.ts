import { describe, expect, it } from 'vitest'
import {
  countDelegatedActionable,
  groupSubagentChildren,
  isDetachedGroupStatus,
  isTerminalGroupStatus,
  mergeDelegatedPullRequests,
  safeExternalHref,
  workerStateLabel,
} from './delegatedWorkbench'
import { buildVerbTargetPath } from '../api'
import {
  enrichWorkbenchForEdgeWorkspace,
  enrichWorkbenchForProject,
  openAgentWorkbenchTab,
  stripDelegatedWorkbenchTab,
  createDefaultAgentWorkbenchState,
} from '../agent-workbench'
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
    expect(prs[0].state).toBe('open')
    expect(prs[0].source).toBe('delegated')
    expect(prs[0].dismissible).toBe(false)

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

  it('sanitizes external badge hrefs and rejects javascript/data PR URLs', () => {
    expect(safeExternalHref('https://github.com/org/repo/pull/5')).toBe('https://github.com/org/repo/pull/5')
    expect(safeExternalHref('http://example.com/status')).toBe('http://example.com/status')
    expect(safeExternalHref('javascript:alert(1)')).toBeNull()
    expect(safeExternalHref('data:text/html,<script>alert(1)</script>')).toBeNull()
    expect(safeExternalHref('vbscript:msgbox(1)')).toBeNull()
    expect(safeExternalHref('not a url')).toBeNull()

    const groups = groupSubagentChildren([
      child({
        subagent: {
          ...child().subagent,
          groupStatus: {
            label: 'Merged',
            tone: 'success',
            badges: [
              { label: 'Evil PR', href: 'javascript:alert(1)//org/repo/pull/99' },
              { label: 'Data PR', href: 'data:text/plain,/org/repo/pull/98' },
              { label: 'Real PR', href: 'https://github.com/org/repo/pull/5/files' },
            ],
          },
        },
      }),
    ])
    // Rejects unsafe URLs, canonicalizes /files URL, and upgrades existing open PR to merged.
    const merged = mergeDelegatedPullRequests([
      {
        key: 'github:github.com:org/repo#5',
        provider: 'github',
        host: 'github.com',
        owner: 'org',
        repo: 'repo',
        number: 5,
        title: 'PR #5',
        url: 'https://github.com/org/repo/pull/5',
        state: 'open',
      },
    ], groups)
    expect(merged).toHaveLength(1)
    expect(merged[0].state).toBe('merged')
    expect(merged[0].number).toBe(5)
  })

  it('orders groupStatus timestamps numerically across sub-second precision and promotes explicit groupTitle', () => {
    const groups = groupSubagentChildren([
      child({
        sessionId: 's-1',
        title: 'Fallback Title',
        subagent: {
          ...child().subagent,
          groupTitle: '',
          groupStatus: { label: 'Newer', tone: 'success', updatedAt: '2026-12-26T20:02:00.500Z' },
        },
      }),
      child({
        sessionId: 's-2',
        subagent: {
          ...child().subagent,
          groupTitle: 'Explicit Group Title',
          groupStatus: { label: 'Older', tone: 'info', updatedAt: '2026-12-26T20:02:00Z' },
        },
      }),
    ])
    expect(groups).toHaveLength(1)
    expect(groups[0].groupTitle).toBe('Explicit Group Title')
    expect(groups[0].groupStatus?.label).toBe('Newer')
  })

  it('validates verb target paths and prevents traversal or empty segments', () => {
    expect(buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: 'detach-thread',
    })).toContain('/items/my-item/detach-thread')

    expect(() => buildVerbTargetPath('root:ws', {
      group: '', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: 'cancel',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: '../delete',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: 'cancel?x=1',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: '..', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: 'cancel',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: '..', resource: 'items', name: 'my-item', verb: 'cancel',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: '.', name: 'my-item', verb: 'cancel',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: 'items', name: '..', verb: 'cancel',
    })).toThrow()
    expect(() => buildVerbTargetPath('root:ws', {
      group: 'sample.example.com', version: 'v1alpha1', resource: 'items', name: 'my-item', verb: '.',
    })).toThrow()

    // Does not downgrade merged/closed PRs back to open when a group has a non-terminal status.
    const noDowngrade = mergeDelegatedPullRequests([
      {
        key: 'github:github.com:org/repo#5',
        provider: 'github',
        host: 'github.com',
        owner: 'org',
        repo: 'repo',
        number: 5,
        title: 'PR #5',
        url: 'https://github.com/org/repo/pull/5',
        state: 'merged',
      },
    ], groupSubagentChildren([
      child({
        subagent: {
          ...child().subagent,
          groupStatus: { label: 'Done', tone: 'success', badges: [{ label: 'PR #5', href: 'https://github.com/org/repo/pull/5' }] },
        },
      }),
    ]))
    expect(noDowngrade[0].state).toBe('merged')
  })

  it('preserves and strips the delegated workbench tab across edge/project enrichment', () => {
    const withDelegated = openAgentWorkbenchTab(createDefaultAgentWorkbenchState(), 'delegated')
    expect(withDelegated.tabs.some(t => t.kind === 'delegated')).toBe(true)

    const enrichedEdge = enrichWorkbenchForEdgeWorkspace(withDelegated, 'code')
    expect(enrichedEdge.tabs.some(t => t.kind === 'delegated')).toBe(true)

    const enrichedProject = enrichWorkbenchForProject(withDelegated, 'preview')
    expect(enrichedProject.tabs.some(t => t.kind === 'delegated')).toBe(true)

    const stripped = stripDelegatedWorkbenchTab(withDelegated)
    expect(stripped.tabs.some(t => t.kind === 'delegated')).toBe(false)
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

  it('marks unseen blocked/failed workers unread when seenSet is provided', () => {
    const groups = groupSubagentChildren([
      child({
        sessionId: 's-blocked',
        subagent: { ...child().subagent, workerState: 'blocked' },
      }),
    ], new Set())
    expect(groups[0].hasUnread).toBe(true)
    const seenGroups = groupSubagentChildren([
      child({
        sessionId: 's-blocked',
        subagent: { ...child().subagent, workerState: 'blocked' },
      }),
    ], new Set(['s-blocked']))
    expect(seenGroups[0].hasUnread).toBe(false)
  })
})
