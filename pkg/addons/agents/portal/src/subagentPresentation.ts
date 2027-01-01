import { isMetaTurnTool } from '@portal/agentkit/thread/reducer'
import { formatSubagentWaitingFocus, isSyntheticSubagentWaitFocus } from '@portal/agentkit/thread/subagentFocus'
import { presentToolActivity } from './toolExecution'
import type { SubagentCall, SubagentStatus, SubagentStep, ToolCall } from './types'

export { isSyntheticSubagentWaitFocus }

const MAX_ACTIVITY_CHARS = 80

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
  return Boolean(name && isMetaTurnTool(name))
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
  return formatSubagentWaitingFocus(subagents, { liveActivity: subagentLiveActivity })
}
