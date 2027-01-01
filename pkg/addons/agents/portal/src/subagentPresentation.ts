import { presentToolActivity } from './toolExecution'
import type { SubagentCall, SubagentStatus, SubagentStep, ToolCall } from './types'

const MAX_ACTIVITY_CHARS = 80
const MAX_WAITING_FOCUS_CHARS = 140

function clampLine(raw: string, maxChars: number): string {
  const clean = raw.replace(/\s+/g, ' ').trim()
  if (clean.length <= maxChars) return clean
  return `${clean.slice(0, maxChars - 1).trimEnd()}…`
}

export function subagentVerbLabel(status: SubagentStatus): string {
  switch (status) {
    case 'completed':
      return 'Completed'
    case 'failed':
      return 'Failed'
    case 'cancelled':
      return 'Stopped'
    default:
      return 'Running'
  }
}

export function inferStepToolKind(name: string): string | undefined {
  const trimmed = name.trim()
  if (!trimmed) return undefined
  if (/(?:^|[\s_:./-])(run_command|command_?execution|exec_command|shell_command|shell|bash)$/i.test(trimmed)) {
    return 'execute'
  }
  if (/(?:^|[\s_:./-])(edit_file|write_file|write_to_file|multi_replace_file_content|replace_file_content|edit|write|patch)$/i.test(trimmed)) {
    return 'edit'
  }
  if (/(?:^|[\s_:./-])(read_file|view_file|read)$/i.test(trimmed)) {
    return 'read'
  }
  if (/(?:^|[\s_:./-])(delete_file|remove_file)$/i.test(trimmed)) {
    return 'delete'
  }
  return undefined
}

export function isMetaSubagentTool(name?: string): boolean {
  if (!name) return false
  const n = name.trim().replace(/^(?:run|mcp tool)\s+/i, '').trim().toLowerCase()
  return n === 'update_focus'
    || n === 'update_steps'
    || n.endsWith(':update_focus')
    || n.endsWith(': update_focus')
    || n.endsWith('.update_focus')
    || n.endsWith('__update_focus')
    || n.endsWith(':update_steps')
    || n.endsWith(': update_steps')
    || n.endsWith('.update_steps')
    || n.endsWith('__update_steps')
}

export function isSubagentToolStepRunning(step: SubagentStep): boolean {
  if (step.kind !== 'tool') return false
  const status = (step.status ?? '').trim().toLowerCase()
  return status === ''
    || status === 'in_progress'
    || status === 'inprogress'
    || status === 'pending'
    || status === 'running'
    || status === 'started'
}

function firstPlainTextLine(text?: string): string {
  if (!text) return ''
  const line = text
    .split(/\r?\n/)
    .map(entry => entry.trim())
    .find(entry => entry && !/^(?:`{3,}|~{3,})/.test(entry) && !/^(?:[-*_]\s*){3,}$/.test(entry))
  if (!line) return ''
  let stripped = line
  let prev = ''
  while (stripped !== prev) {
    prev = stripped
    stripped = stripped.replace(/^(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+)/, '')
  }
  return stripped
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\*\*([^*\n]+?)\*\*/g, '$1')
    .replace(/__([^_\n]+?)__/g, '$1')
    .replace(/(^|[\s([{"'])(\*|_)([^\s*_](?:.*?[^\s*_])?)\2(?=[\s.,;:!?)\]}"']|$)/g, '$1$3')
    .replace(/`/g, '')
    .replace(/\*\*/g, '')
    .replace(/\s+/g, ' ')
    .trim()
}

function stepToolCall(step: SubagentStep, pending: boolean): ToolCall {
  const name = step.name?.trim() || 'tool'
  const kind = inferStepToolKind(name)
  return {
    id: step.id,
    name,
    ...(kind ? { kind } : {}),
    ...(step.args ? { args: step.args } : {}),
    pending,
    ...(step.failed ? { error: true } : {}),
  }
}

export function subagentLiveActivity(subagent: SubagentCall): string {
  const steps = subagent.steps
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i]
    if (step.kind === 'tool' && !isMetaSubagentTool(step.name) && isSubagentToolStepRunning(step)) {
      const title = presentToolActivity(stepToolCall(step, true), 'running', 'Running').title
      if (title) return clampLine(title, MAX_ACTIVITY_CHARS)
    }
  }
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i]
    if (step.kind === 'tool') {
      if (isMetaSubagentTool(step.name)) continue
      const isFailed = step.failed === true || /^(?:failed|error|aborted)$/i.test(step.status?.trim() ?? '')
      const status = isFailed ? 'failed' : 'succeeded'
      const statusLabel = isFailed ? 'Failed' : 'Completed'
      const title = presentToolActivity(stepToolCall(step, false), status, statusLabel).title
      if (title) return clampLine(title, MAX_ACTIVITY_CHARS)
      continue
    }
    if (step.kind === 'message') {
      const preview = firstPlainTextLine(step.text)
      if (preview) return clampLine(preview, MAX_ACTIVITY_CHARS)
      continue
    }
    if (step.kind === 'reasoning') {
      return 'Thinking…'
    }
  }
  return ''
}

export function subagentWaitingFocus(subagents: readonly SubagentCall[]): string {
  const byID = new Map<string, SubagentCall>()
  for (const sub of subagents) {
    if (sub.status === 'running') byID.set(sub.id, sub)
  }
  const running = [...byID.values()]
  if (running.length === 0) return ''
  if (running.length === 1) {
    const role = running[0].role.trim() || 'subagent'
    const activity = subagentLiveActivity(running[0])
    return clampLine(activity ? `Waiting on ${role} · ${activity}` : `Waiting on ${role}`, MAX_WAITING_FOCUS_CHARS)
  }
  const limit = running.length <= 3 ? running.length : 2
  const names = running.slice(0, limit).map(sub => sub.role.trim() || 'Subagent').join(', ')
  const suffix = running.length > 3 ? `, +${running.length - 2} more` : ''
  return clampLine(`Waiting on ${running.length} subagents · ${names}${suffix}`, MAX_WAITING_FOCUS_CHARS)
}
