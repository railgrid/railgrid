import type { RunSubagentGroupActions, RunSubagentGroupStatus, SubagentChildEntry, TrackedPullRequest } from '../types'

export interface DelegatedSubagentGroupView {
  groupId: string
  groupTitle: string
  kindLabel: string
  addon: string
  groupStatus?: RunSubagentGroupStatus
  actions?: RunSubagentGroupActions
  children: SubagentChildEntry[]
  hasUnread: boolean
}

export function groupSubagentChildren(
  children: readonly SubagentChildEntry[],
  seenSet?: ReadonlySet<string>,
): DelegatedSubagentGroupView[] {
  const byGroup = new Map<string, DelegatedSubagentGroupView>()
  for (const child of children) {
    const sub = child.subagent
    if (!sub?.groupId) continue
    let group = byGroup.get(sub.groupId)
    if (!group) {
      group = {
        groupId: sub.groupId,
        groupTitle: sub.groupTitle?.trim() || child.title || sub.groupId,
        kindLabel: sub.kindLabel?.trim() || 'Delegated',
        addon: sub.addon?.trim() || '',
        ...(sub.groupStatus ? { groupStatus: sub.groupStatus } : {}),
        ...(sub.groupActions ? { actions: sub.groupActions } : {}),
        children: [],
        hasUnread: false,
      }
      byGroup.set(sub.groupId, group)
    } else {
      if (!group.groupTitle && sub.groupTitle?.trim()) group.groupTitle = sub.groupTitle.trim()
      if (sub.groupStatus?.updatedAt) {
        const prevAt = group.groupStatus?.updatedAt ?? ''
        if (!prevAt || sub.groupStatus.updatedAt >= prevAt) group.groupStatus = sub.groupStatus
      } else if (!group.groupStatus && sub.groupStatus) {
        group.groupStatus = sub.groupStatus
      }
      if (!group.actions && sub.groupActions) group.actions = sub.groupActions
    }
    group.children.push(child)
    const isUnread = Boolean(
      (child.pendingRequests?.length ?? 0) > 0
      || (seenSet && !seenSet.has(child.sessionId) && (child.subagent.workerState === 'blocked' || child.subagent.workerState === 'failed')),
    )
    if (isUnread) group.hasUnread = true
  }
  const groups = [...byGroup.values()].filter(group => !isDetachedGroupStatus(group.groupStatus))
  for (const group of groups) {
    group.children.sort((a, b) => {
      const ta = Date.parse(a.createdAt || '')
      const tb = Date.parse(b.createdAt || '')
      if (!Number.isNaN(ta) && !Number.isNaN(tb) && ta !== tb) return ta - tb
      if (a.createdAt !== b.createdAt) return (a.createdAt || '').localeCompare(b.createdAt || '')
      return a.sessionId.localeCompare(b.sessionId)
    })
  }
  return groups
}

export function isDetachedGroupStatus(status?: RunSubagentGroupStatus): boolean {
  return (status?.label ?? '').trim().toLowerCase() === 'detached'
}

export function isTerminalGroupStatus(status?: RunSubagentGroupStatus): boolean {
  const label = (status?.label ?? '').trim().toLowerCase()
  return label === 'merged'
    || label === 'closed'
    || label === 'cancelled'
    || label === 'canceled'
    || label === 'detached'
}

export function countDelegatedActionable(groups: readonly DelegatedSubagentGroupView[]): number {
  let count = 0
  for (const g of groups) {
    for (const c of g.children) {
      if ((c.pendingRequests?.length ?? 0) > 0 || c.subagent.workerState === 'blocked') {
        count += 1
      }
    }
  }
  return count
}

export function workerStateLabel(state?: string, activeTurnState?: string): string {
  const s = (state || '').trim().toLowerCase()
  if (s === 'working' || activeTurnState === 'running' || activeTurnState === 'queued') return 'Working'
  if (s === 'blocked' || activeTurnState === 'waiting') return 'Needs attention'
  if (s === 'failed') return 'Failed'
  if (s === 'done') return 'Done'
  if (s === 'waiting') return 'Waiting'
  return 'Idle'
}

export function workerStateTone(state?: string, activeTurnState?: string): 'accent' | 'warning' | 'danger' | 'success' | 'muted' {
  const label = workerStateLabel(state, activeTurnState)
  switch (label) {
    case 'Working': return 'accent'
    case 'Needs attention': return 'warning'
    case 'Failed': return 'danger'
    case 'Done': return 'success'
    default: return 'muted'
  }
}

export function mergeDelegatedPullRequests(
  base: readonly TrackedPullRequest[],
  groups: readonly DelegatedSubagentGroupView[],
): TrackedPullRequest[] {
  const seen = new Set(base.map(pr => pr.url || pr.key))
  const out = [...base]
  for (const g of groups) {
    const label = (g.groupStatus?.label ?? '').trim().toLowerCase()
    const state: TrackedPullRequest['state'] = label === 'merged' ? 'merged' : label === 'closed' ? 'closed' : 'open'
    const badges = g.groupStatus?.badges ?? []
    for (const badge of badges) {
      const href = badge.href?.trim()
      if (!href || !/\/pull\/\d+/i.test(href) || seen.has(href)) continue
      seen.add(href)
      const match = href.match(/\/([^/]+)\/([^/]+)\/pull\/(\d+)/i)
      let host = ''
      try { host = new URL(href).host } catch { host = '' }
      out.push({
        key: href,
        provider: 'github',
        host,
        owner: match?.[1] || '',
        repo: match?.[2] || '',
        number: Number(match?.[3] || 0),
        title: badge.label,
        url: href,
        state,
      })
    }
  }
  return out
}
