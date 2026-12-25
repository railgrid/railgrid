// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { formatToolPayload, type AIActivityRow, type AIActivityStatus } from '../activity'
import { formatStructuredValue } from '../agentClient'
import type { ToolCall } from './types'

export interface FormattedToolDetails {
  args: string
  output: string
  error: string
}

function formatPayloadValue(value: unknown): string {
  return typeof value === 'string' ? formatToolPayload(value) : formatStructuredValue(value)
}

/** Map a projected assistant tool call onto AgentKit's neutral activity row. */
export function toolCallToActivityRow(tool: ToolCall): AIActivityRow {
  const failed = Boolean(tool.error) || (tool.exitCode !== undefined && tool.exitCode !== 0)
  const status: AIActivityStatus = failed ? 'failed' : tool.pending ? 'running' : 'succeeded'
  const details = formatToolDetails(tool)
  return {
    id: tool.id,
    title: tool.name || 'tool',
    status,
    ...(tool.outcomeUnknown ? { attention: true } : {}),
    ...(tool.exitCode !== undefined ? { exitCode: tool.exitCode } : {}),
    busy: tool.pending,
    error: failed,
    expandable: Boolean(details.args || details.output || details.error),
  }
}

/** Format a tool call's arguments, result, and error for disclosure panels. */
export function formatToolDetails(tool: ToolCall): FormattedToolDetails {
  const args = formatPayloadValue(tool.args)
  const output = tool.pending ? '' : formatPayloadValue(tool.result)
  const error = typeof tool.error === 'string'
    ? formatPayloadValue(tool.error)
    : (tool.error === true ? 'Tool call failed' : '')
  return { args, output, error }
}
