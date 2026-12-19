<script setup lang="ts">
import { computed } from 'vue'
import AIExecutionDetails from '@portal/agentkit/AIExecutionDetails.vue'
import type { AIExecutionView } from '@portal/agentkit/activity'
import { redactTechnicalSecrets } from '../failure-presentation'
import { formatToolLocation, toolCommand, toolOutcome } from '../toolExecution'
import { prettyJSON, type ToolCall } from '../types'

const props = defineProps<{
  tool: ToolCall
  failed?: boolean
}>()

const execution = computed<AIExecutionView>(() => {
  const value = props.tool.durationMS
  const command = toolCommand(props.tool)
  const outcome = toolOutcome(props.tool)
  const errorText = typeof props.tool.error === 'string' ? props.tool.error : ''
  const result = props.tool.result
  const text = outcome ? result
    : command ? result || errorText
    : errorText || result
  const output = text
    ? [command || outcome || props.tool.error ? redactTechnicalSecrets(text) : prettyJSON(text)]
    : undefined
  const locationsDetail = props.tool.locations?.length
    ? props.tool.locations.map(loc => formatToolLocation(loc, false)).filter(Boolean).join(', ')
    : ''
  const detail = [outcome?.detail, locationsDetail].filter(Boolean).join(' · ') || undefined
  return {
    ...(command ? {
      command,
    } : {}),
    heading: command ? 'Shell' : `Tool · ${props.tool.name}`,
    ...(!command && props.tool.args ? { input: prettyJSON(props.tool.args), inputLabel: 'Arguments' } : {}),
    output,
    outputLabel: command || !output ? undefined : !outcome && props.tool.error ? 'Error' : 'Output',
    status: outcome?.kind === 'exit' ? 'exited'
      : outcome?.kind === 'unknown' ? 'outcome_unknown'
      : props.tool.pending ? 'running'
      : props.failed || props.tool.error ? 'failed' : 'succeeded',
    statusLabel: outcome?.label,
    exitCode: outcome?.exitCode,
    detail,
    ...(typeof value === 'number' && Number.isFinite(value) && value >= 0 ? { durationMs: value } : {}),
  }
})
</script>

<template>
  <AIExecutionDetails :execution="execution" variant="activity" />
</template>
