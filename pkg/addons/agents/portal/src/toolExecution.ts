import { commandActivityPresentation, type AIActivityCategory } from '@portal/agentkit/activity'
import { redactTechnicalSecrets } from './failure-presentation'
import { formatToolLabel } from './toolLabel'
import type { ToolCall } from './types'

function parseArgsObject(raw?: string): Record<string, unknown> | undefined {
  if (!raw?.trim()) return undefined
  try {
    const value: unknown = JSON.parse(raw)
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      return value as Record<string, unknown>
    }
  } catch {
    // Non-JSON arguments (e.g. plain command string).
  }
  return undefined
}

/** Project known shell tools and ACP kind="execute" calls; foreign tools retain their ordinary arguments. */
export function toolCommand(tool: ToolCall): string | undefined {
  const isShellName = /^(command_?execution|exec_command|shell_command|shell|bash)$/i.test(tool.name)
  const isExecuteKind = tool.kind?.toLowerCase() === 'execute'
  if ((!isShellName && !isExecuteKind) || !tool.args?.trim()) return undefined
  let command: unknown = tool.args
  try {
    const value: unknown = JSON.parse(tool.args)
    if (typeof value === 'string') command = value
    else if (value && typeof value === 'object' && !Array.isArray(value)) {
      const args = value as Record<string, unknown>
      command = args.command ?? args.CommandLine ?? args.cmd
    } else return undefined
  } catch {
    // Harness command_execution items carry the command as plain text.
    if (/^[{[]/.test(tool.args.trim())) return undefined
  }
  if (typeof command !== 'string' || !command.trim()) return undefined
  // A simple quoted shell wrapper is presentation noise. Complex quoting
  // is displayed verbatim.
  const wrapped = command.match(/^(?:\/[^\s]+\/)?(?:ba|z)?sh -[a-z]*c\s+'([^']*)'$/s)
  return redactTechnicalSecrets(wrapped?.[1] || command)
}

export function toolCommandTitle(tool: ToolCall): string | undefined {
  const command = toolCommand(tool)
  if (!command) return undefined
  const verb = toolOutcome(tool)?.kind === 'exit' ? 'Ran' : tool.pending ? 'Running' : tool.error ? 'Failed' : 'Ran'
  return `${verb} ${command.replace(/\s+/g, ' ').trim()}`
}

export function toolOutcome(tool: Pick<ToolCall, 'exitCode' | 'outcomeUnknown'>) {
  if (typeof tool.exitCode === 'number' && Number.isSafeInteger(tool.exitCode)) {
    return {
      kind: 'exit' as const,
      label: 'Completed',
      exitCode: tool.exitCode,
    }
  }
  if (tool.outcomeUnknown === true) {
    return {
      kind: 'unknown' as const,
      label: 'Outcome unknown',
      detail: 'No completion was confirmed. Check what the tool did before retrying.',
    }
  }
  return undefined
}

export function toolOutcomeLabel(outcome: ReturnType<typeof toolOutcome>): string {
  if (!outcome) return ''
  return outcome.kind === 'unknown' ? outcome.label : `${outcome.label} · exit ${outcome.exitCode}`
}

export function toolCommandActivity(command: string, status: string, statusLabel: string) {
  const activity = commandActivityPresentation(command)
  return {
    ...activity,
    title: status === 'succeeded' ? activity.title : status === 'running' ? activity.runningTitle : `${statusLabel} ${command}`,
  }
}

export function formatDiffSummary(diffs?: ToolCall['diffs']): string {
  if (!diffs?.length) return ''
  let additions = 0
  let deletions = 0
  for (const diff of diffs) {
    additions += diff.additions ?? 0
    deletions += diff.deletions ?? 0
  }
  const parts: string[] = []
  if (additions > 0) parts.push(`+${additions}`)
  if (deletions > 0) parts.push(`-${deletions}`)
  return parts.join(' ')
}

function pathBasename(filePath: string): string {
  const clean = filePath.replace(/[\\/]+$/, '')
  const parts = clean.split(/[\\/]/)
  return parts[parts.length - 1] || filePath
}

function primaryLocation(tool: ToolCall): { path: string; line?: number; endLine?: number } | undefined {
  const args = parseArgsObject(tool.args)
  const rawArgPath = args ? (args.Path ?? args.path ?? args.file_path ?? args.filePath ?? args.TargetFile) : undefined
  const argPath = typeof rawArgPath === 'string' && rawArgPath.trim() ? rawArgPath.trim() : undefined
  const endRaw = args ? (args.EndLine ?? args.endLine) : undefined
  const argEndLine = typeof endRaw === 'number' && Number.isFinite(endRaw) && endRaw > 0 ? Math.trunc(endRaw) : undefined

  const loc = tool.locations?.[0]
  if (loc?.path?.trim()) {
    const locPath = loc.path.trim()
    const line = loc.line && loc.line > 0 ? loc.line : undefined
    const sameFile = !argPath || argPath === locPath || pathBasename(argPath) === pathBasename(locPath)
    const endLine = line && argEndLine && sameFile && argEndLine >= line ? argEndLine : undefined
    return { path: locPath, ...(line ? { line } : {}), ...(endLine ? { endLine } : {}) }
  }
  if (!argPath || !args) return undefined
  const startRaw = args.StartLine ?? args.startLine ?? args.line
  const line = typeof startRaw === 'number' && Number.isFinite(startRaw) && startRaw > 0 ? Math.trunc(startRaw) : undefined
  return { path: argPath, ...(line ? { line } : {}), ...(argEndLine && line && argEndLine >= line ? { endLine: argEndLine } : {}) }
}

function commandSummaryFromArgs(tool: ToolCall): string {
  const args = parseArgsObject(tool.args)
  if (!args) return ''
  for (const key of ['toolSummary', 'description', 'summary']) {
    const val = args[key]
    if (typeof val === 'string' && val.trim()) return val.trim()
  }
  return ''
}

function formatExecuteSummaryTitle(summary: string, status: string): string {
  const clean = summary.trim()
  if (/^(ran|running|failed)\s+/i.test(clean)) return clean
  const body = clean.replace(/^run\s+/i, '').trim() || clean
  const verb = status === 'running' || status === 'waiting' ? 'Running' : status === 'failed' ? 'Failed' : 'Ran'
  return `${verb} ${body}`
}

function isDistinctTitle(title: string | undefined, command: string | undefined): title is string {
  const t = title?.trim()
  if (!t) return false
  if (!command) return true
  const norm = (s: string) => s.replace(/\s+/g, ' ').trim().toLowerCase()
  const nt = norm(t).replace(/…$/, '')
  const nc = norm(command)
  if (!nt) return false
  return nt !== nc && !nc.startsWith(nt)
}

export interface ToolActivityPresentation {
  title: string
  target?: string
  outcome?: string
  category?: AIActivityCategory
  iconKey?: string
}

function fileVerb(kind: string, status: string): string {
  const running = status === 'running' || status === 'waiting'
  switch (kind) {
    case 'read': return running ? 'Reading' : 'Read'
    case 'edit': return running ? 'Editing' : 'Edited'
    case 'delete': return running ? 'Deleting' : 'Deleted'
    case 'move': return running ? 'Moving' : 'Moved'
    default: return running ? 'Inspecting' : 'Inspected'
  }
}

export function presentToolActivity(tool: ToolCall, status: string, statusLabel: string): ToolActivityPresentation {
  const kind = tool.kind?.toLowerCase() ?? ''
  const outcome = toolOutcome(tool)
  const command = toolCommand(tool)
  const diffSummary = formatDiffSummary(tool.diffs)
  const rawDisplayTitle = tool.title?.trim() || ''

  if (kind === 'read' || kind === 'edit' || kind === 'delete' || kind === 'move' || (tool.locations?.length && kind !== 'execute')) {
    const loc = primaryLocation(tool)
    if (loc) {
      const base = pathBasename(loc.path)
      const range = loc.line ? (loc.endLine && loc.endLine > loc.line ? ` #L${loc.line}-${loc.endLine}` : ` #L${loc.line}`) : ''
      const verb = fileVerb(kind || 'read', status)
      const isEdit = kind === 'edit' || kind === 'delete' || kind === 'move'
      return {
        title: `${verb} ${base}${range}`,
        ...(diffSummary ? { outcome: diffSummary } : {}),
        category: isEdit ? 'edit' : 'inspect',
        iconKey: kind === 'delete' ? 'delete' : isEdit ? 'edit' : 'read',
      }
    }
  }

  if (kind === 'execute' || command) {
    const cmdOutcome = outcome?.kind === 'unknown'
      ? outcome.label
      : outcome?.kind === 'exit' && outcome.exitCode !== 0
        ? `Exited with code ${outcome.exitCode}`
        : ''
    if (outcome?.kind === 'unknown' && command) {
      return { title: command, outcome: cmdOutcome, category: 'run', iconKey: 'run' }
    }
    const candidateSummary = isDistinctTitle(rawDisplayTitle, command)
      ? rawDisplayTitle
      : commandSummaryFromArgs(tool)
    if (candidateSummary && !/^(command_?execution|exec_command|shell_command|shell|bash)$/i.test(candidateSummary)) {
      return {
        title: formatExecuteSummaryTitle(candidateSummary, status),
        ...(cmdOutcome ? { outcome: cmdOutcome } : {}),
        category: 'run',
        iconKey: 'run',
      }
    }
    if (command) {
      const activity = toolCommandActivity(command, outcome ? 'succeeded' : status, statusLabel)
      return {
        title: activity.title,
        ...(cmdOutcome ? { outcome: cmdOutcome } : {}),
        category: activity.category,
        iconKey: activity.iconKey,
      }
    }
  }

  if (kind === 'search') {
    return { title: rawDisplayTitle || formatToolLabel(tool.name), category: 'inspect', iconKey: 'search' }
  }
  if (kind === 'fetch') {
    return { title: rawDisplayTitle || formatToolLabel(tool.name), category: 'inspect', iconKey: 'fetch' }
  }
  if (kind === 'think') {
    return { title: rawDisplayTitle || formatToolLabel(tool.name), category: 'other', iconKey: 'think' }
  }
  if (kind === 'switch_mode') {
    return { title: rawDisplayTitle || formatToolLabel(tool.name), category: 'other', iconKey: 'mode' }
  }

  return {
    title: rawDisplayTitle || formatToolLabel(tool.name),
    ...(diffSummary ? { outcome: diffSummary } : {}),
  }
}
