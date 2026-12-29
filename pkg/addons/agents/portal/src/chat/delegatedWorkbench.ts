import { parsePullRequestURL } from '@portal/agentkit/thread/pullRequests'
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

export function safeExternalHref(raw?: string | null): string | null {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return null
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return null
    if (!parsed.host) return null
    return parsed.href
  } catch {
    return null
  }
}

function parseTimestampMs(raw?: string): number {
  if (!raw) return Number.NaN
  return Date.parse(raw)
}

export function groupSubagentChildren(
  children: readonly SubagentChildEntry[],
  seenSet?: ReadonlySet<string>,
): DelegatedSubagentGroupView[] {
  const byGroup = new Map<string, DelegatedSubagentGroupView>()
  const hasExplicitTitle = new Set<string>()
  for (const child of children) {
    const sub = child.subagent
    if (!sub?.groupId) continue
    const explicitTitle = sub.groupTitle?.trim() || ''
    let group = byGroup.get(sub.groupId)
    if (!group) {
      if (explicitTitle) hasExplicitTitle.add(sub.groupId)
      group = {
        groupId: sub.groupId,
        groupTitle: explicitTitle || child.title || sub.groupId,
        kindLabel: sub.kindLabel?.trim() || 'Delegated',
        addon: sub.addon?.trim() || '',
        ...(sub.groupStatus ? { groupStatus: sub.groupStatus } : {}),
        ...(sub.groupActions ? { actions: sub.groupActions } : {}),
        children: [],
        hasUnread: false,
      }
      byGroup.set(sub.groupId, group)
    } else {
      if (!hasExplicitTitle.has(sub.groupId) && explicitTitle) {
        group.groupTitle = explicitTitle
        hasExplicitTitle.add(sub.groupId)
      }
      if (sub.groupStatus?.updatedAt) {
        const nextMs = parseTimestampMs(sub.groupStatus.updatedAt)
        const prevMs = parseTimestampMs(group.groupStatus?.updatedAt)
        if (Number.isNaN(prevMs)) {
          group.groupStatus = sub.groupStatus
        } else if (!Number.isNaN(nextMs) && nextMs >= prevMs) {
          group.groupStatus = sub.groupStatus
        }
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
  const out = [...base]
  const indexByKey = new Map<string, number>()
  for (let i = 0; i < out.length; i++) {
    const parsed = parsePullRequestURL(out[i].url || '')
    const key = parsed?.key || out[i].key || out[i].url
    if (key) indexByKey.set(key, i)
  }
  for (const g of groups) {
    const label = (g.groupStatus?.label ?? '').trim().toLowerCase()
    const state: TrackedPullRequest['state'] = label === 'merged' ? 'merged' : label === 'closed' ? 'closed' : 'open'
    const badges = g.groupStatus?.badges ?? []
    for (const badge of badges) {
      const safeHref = safeExternalHref(badge.href)
      if (!safeHref) continue
      const parsed = parsePullRequestURL(safeHref)
      if (!parsed) continue
      const existingIdx = indexByKey.get(parsed.key)
      if (existingIdx !== undefined) {
        const curState = out[existingIdx].state
        if (state === 'merged' || (state === 'closed' && curState !== 'merged') || !curState) {
          out[existingIdx] = {
            ...out[existingIdx],
            state,
          }
        }
        continue
      }
      indexByKey.set(parsed.key, out.length)
      out.push({
        key: parsed.key,
        provider: parsed.provider,
        host: parsed.host,
        owner: parsed.owner,
        repo: parsed.repo,
        number: parsed.number,
        title: badge.label,
        url: parsed.url,
        state,
        source: 'delegated',
        dismissible: false,
      })
    }
  }
  return out
}
