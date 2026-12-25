<script setup lang="ts">
import { computed } from 'vue'
import { FileCode2 } from 'lucide-vue-next'
import AIExecutionDetails from '@portal/agentkit/AIExecutionDetails.vue'
import { formatToolPayload, type AIExecutionView } from '@portal/agentkit/activity'
import type { FileLinkIndex, FileLinkTarget } from '@portal/agentkit/fileLinks'
import { redactTechnicalSecrets } from '../failure-presentation'
import { toolCommand, toolOutcome } from '../toolExecution'
import type { ToolCall } from '../types'

const props = withDefaults(defineProps<{
  tool: ToolCall
  failed?: boolean
  fileLinks?: FileLinkIndex
  canOpenFile?: boolean
}>(), {
  failed: false,
  fileLinks: undefined,
  canOpenFile: false,
})

const emit = defineEmits<{
  'open-file': [target: FileLinkTarget]
}>()

function basename(path: string): string {
  const clean = path.replace(/[\\/]+$/, '')
  const parts = clean.split(/[\\/]/)
  return parts[parts.length - 1] || path
}

const locationChips = computed(() => {
  const seen = new Set<string>()
  const out: Array<{
    key: string
    path: string
    line?: number
    label: string
    resolved: { path: string; folderId?: string } | null
  }> = []
  for (const loc of props.tool.locations ?? []) {
    const key = `${loc.path}:${loc.line ?? ''}`
    if (seen.has(key)) continue
    seen.add(key)
    const resolved = props.canOpenFile ? props.fileLinks?.resolve(loc.path) : null
    const label = loc.line ? `${basename(loc.path)}:${loc.line}` : basename(loc.path)
    out.push({
      key,
      path: loc.path,
      line: loc.line,
      label,
      resolved: resolved ?? null,
    })
  }
  return out
})

const diffTotals = computed(() => {
  const diffs = props.tool.diffs
  if (!diffs?.length) return null
  let additions = 0
  let deletions = 0
  for (const d of diffs) {
    additions += d.additions ?? 0
    deletions += d.deletions ?? 0
  }
  if (additions === 0 && deletions === 0) return null
  return { additions, deletions, count: diffs.length }
})

function openLocation(chip: { path: string; line?: number; resolved: { path: string; folderId?: string } | null }): void {
  if (!chip.resolved || !props.canOpenFile) return
  emit('open-file', {
    path: chip.resolved.path,
    ...(chip.resolved.folderId ? { folderId: chip.resolved.folderId } : {}),
    ...(chip.line && chip.line > 0 ? { startLine: chip.line } : {}),
  })
}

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
    ? [command || outcome || props.tool.error ? redactTechnicalSecrets(text) : formatToolPayload(text)]
    : undefined
  const headingLabel = props.tool.title?.trim() || props.tool.name
  return {
    ...(command ? {
      command,
    } : {}),
    heading: command ? (props.tool.title?.trim() || 'Shell') : `Tool · ${headingLabel}`,
    ...(!command && props.tool.args ? { input: formatToolPayload(props.tool.args), inputLabel: 'Arguments' } : {}),
    output,
    outputLabel: command || !output ? undefined : !outcome && props.tool.error ? 'Error' : 'Output',
    status: outcome?.kind === 'exit' ? 'exited'
      : outcome?.kind === 'unknown' ? 'outcome_unknown'
      : props.tool.pending ? 'running'
      : props.failed || props.tool.error ? 'failed' : 'succeeded',
    statusLabel: outcome?.label,
    exitCode: outcome?.exitCode,
    detail: outcome?.detail,
    ...(typeof value === 'number' && Number.isFinite(value) && value >= 0 ? { durationMs: value } : {}),
  }
})
</script>

<template>
  <div class="agents-tool-details-wrap">
    <div v-if="locationChips.length || diffTotals" class="agents-tool-meta">
      <template v-for="chip in locationChips" :key="chip.key">
        <button
          v-if="chip.resolved"
          type="button"
          class="agents-tool-loc-chip is-link"
          :title="`Open ${chip.path}${chip.line ? `:${chip.line}` : ''}`"
          @click="openLocation(chip)"
        >
          <FileCode2 :size="12" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ chip.label }}</span>
        </button>
        <span v-else class="agents-tool-loc-chip" :title="chip.path">
          <FileCode2 :size="12" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ chip.label }}</span>
        </span>
      </template>
      <span v-if="diffTotals" class="agents-tool-diff-totals">
        <span v-if="diffTotals.additions > 0" class="agents-diff-add">+{{ diffTotals.additions }}</span>
        <span v-if="diffTotals.deletions > 0" class="agents-diff-del">-{{ diffTotals.deletions }}</span>
      </span>
    </div>
    <AIExecutionDetails :execution="execution" variant="activity" />
  </div>
</template>
