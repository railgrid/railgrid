import type { SubagentCall } from './types'

export const MAX_WAITING_FOCUS_CHARS = 140

function clampFocusLine(raw: string, maxChars = MAX_WAITING_FOCUS_CHARS): string {
  const clean = raw.replace(/\s+/g, ' ').trim()
  if (clean.length <= maxChars) return clean
  return `${clean.slice(0, maxChars - 1).trimEnd()}…`
}

export function formatSubagentWaitingFocus(
  subagents: readonly SubagentCall[],
  options?: { liveActivity?: (subagent: SubagentCall) => string; maxChars?: number },
): string {
  const byID = new Map<string, SubagentCall>()
  for (const sub of subagents) {
    if (sub.status === 'running') byID.set(sub.id, sub)
  }
  const running = [...byID.values()]
  if (running.length === 0) return ''
  const maxChars = options?.maxChars ?? MAX_WAITING_FOCUS_CHARS
  if (running.length === 1) {
    const role = running[0].role.trim() || 'subagent'
    const activity = options?.liveActivity?.(running[0])?.trim() || ''
    return clampFocusLine(activity ? `Waiting on ${role} · ${activity}` : `Waiting on ${role}`, maxChars)
  }
  const limit = running.length <= 3 ? running.length : 2
  const names = running.slice(0, limit).map(sub => sub.role.trim() || 'Subagent').join(', ')
  const suffix = running.length > 3 ? `, +${running.length - 2} more` : ''
  return clampFocusLine(`Waiting on ${running.length} subagents · ${names}${suffix}`, maxChars)
}

export function isSyntheticSubagentWaitFocus(
  focus: string | undefined,
  subagents: readonly Pick<SubagentCall, 'role' | 'agentType'>[],
): boolean {
  if (!focus || subagents.length === 0) return false
  const clean = focus.replace(/\s+/g, ' ').trim()
  const match = /^Waiting on\s+(.+)$/i.exec(clean)
  if (!match) return false
  const rest = match[1].trim()
  if (/^\d+\s+subagents?(?:\s*·|$)/i.test(rest)) return true
  const head = rest.split(/\s*·\s*/, 1)[0].trim().toLowerCase()
  if (head === 'subagent') return true
  return subagents.some((sub) => {
    const role = sub.role.replace(/\s+/g, ' ').trim().toLowerCase()
    const agentType = (sub.agentType ?? '').replace(/\s+/g, ' ').trim().toLowerCase()
    return (role !== '' && head === role) || (agentType !== '' && head === agentType)
  })
}
