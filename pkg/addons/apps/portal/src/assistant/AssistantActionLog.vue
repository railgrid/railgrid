<script setup lang="ts">
// One contiguous block of a turn's actions: App Studio's AssistantActionLog,
// on AgentKit's AITranscriptActivity. A command row opens onto its exec
// disclosure, as in v1; new in v2, an edit row opens onto its diff and a
// preview check onto its result, from the toolCall payload the feed adds,
// with the screenshot it took (the capture payload).
import { computed } from 'vue'
import { ExternalLink } from 'lucide-vue-next'
import { commandActivityPresentation, type AIActivityRow } from '@portal/agentkit/activity'
import AITranscriptActivity from '@portal/agentkit/AITranscriptActivity.vue'
import { assistantActionStatusLabel, previewInspectionOutcome } from './actionFeed'
import AssistantExecDetails from './AssistantExecDetails.vue'
import CaptureThumbnail from './CaptureThumbnail.vue'
import { assistantExecStatusPresentation, formatAssistantExecCommand } from './execDisclosure'
import FileDiff from './FileDiff.vue'
import type { ActionRow } from './types'

const props = withDefaults(defineProps<{ messageId: string; items: ActionRow[]; stopping?: boolean }>(), { stopping: false })
const emit = defineEmits<{ 'open-file': [path: string]; 'open-preview': [] }>()
const panelID = `app-studio-assistant-actions-${props.messageId.replace(/[^a-zA-Z0-9_-]/g, '-')}`

function hasDiff(item: ActionRow): boolean {
  return !!item.mutation && (item.mutation.diff !== undefined || item.mutation.changed)
}

// Preserve every call and its supplied order (v1).
const rows = computed<AIActivityRow[]>(() => props.items.map(item => {
  const status = item.exec ? assistantExecStatusPresentation(item.exec, item.status) : undefined
  const command = item.exec ? formatAssistantExecCommand(item.exec) : ''
  const activity = command ? commandActivityPresentation(command, item.exec?.argv) : undefined
  const busy = !props.stopping && (status?.busy ?? (item.status === 'running' || item.status === 'retrying'))
  const error = status ? status.error : (item.status === 'failed' || item.status === 'rejected') && item.severity === 'error'
  const attention = status ? status.attention : item.status === 'waiting' || item.severity === 'attention'
  const inspection = item.previewInspection
  const outcome = item.exec ? '' : item.outcome || (inspection ? previewInspectionOutcome(inspection) : '')
  return {
    id: item.id,
    title: activity ? status?.label === 'Ran' ? activity.title : status?.label === 'Running' ? activity.runningTitle : `${status?.label || 'Command'} ${command}` : item.title,
    category: activity?.category || (item.kind === 'inspect' || item.kind === 'edit' || item.kind === 'run' || item.kind === 'commit' ? item.kind : 'other'),
    iconKey: item.mediaKind === 'image' ? 'image' : activity?.iconKey || (item.groupKey === 'inspect:files' ? 'read' : item.kind),
    status: status?.state === 'ran' ? 'succeeded' : status?.state || item.status,
    statusLabel: status?.label || assistantActionStatusLabel(item.status, item.severity),
    target: item.exec ? '' : item.target,
    outcome,
    busy, error, attention,
    canceled: status ? status.state === 'canceled' : item.status === 'canceled',
    ...(item.exec?.exitCode !== undefined && item.exec.exitCode !== null ? { exitCode: item.exec.exitCode } : {}),
    expandable: Boolean(item.exec || hasDiff(item) || inspection || item.diagnostic || item.capture?.attachmentID),
    detailsId: `${panelID}-${item.id}-details`,
  }
}))

function itemFor(row: AIActivityRow): ActionRow | undefined {
  return props.items.find(item => item.id === row.id)
}
</script>

<template>
  <AITranscriptActivity :panel-id="panelID" :rows="rows">
    <template #details="{ row }">
      <template v-if="itemFor(row)">
        <AssistantExecDetails v-if="itemFor(row)!.exec" :exec="itemFor(row)!.exec" variant="activity" />
        <FileDiff v-else-if="hasDiff(itemFor(row)!)" :mutation="itemFor(row)!.mutation!" @open-file="emit('open-file', $event)" />
        <div v-else-if="itemFor(row)!.previewInspection" class="mt-1 flex flex-wrap items-center gap-2 rounded-md border border-border-subtle bg-surface px-2.5 py-2 text-[11px] text-text-secondary">
          <span class="min-w-0 flex-1">{{ previewInspectionOutcome(itemFor(row)!.previewInspection!) || 'The preview was inspected.' }}</span>
          <span v-if="itemFor(row)!.capture?.error === 'artifact_unavailable' || (itemFor(row)!.capture && !itemFor(row)!.capture?.attachmentID)" class="text-text-muted">Screenshot unavailable</span>
          <button
            type="button"
            class="app-studio-touch-target inline-flex items-center gap-1 rounded-sm px-1.5 py-0.5 font-medium text-accent transition hover:bg-accent-subtle focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
            @click="emit('open-preview')"
          >
            <ExternalLink class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
            Open preview
          </button>
        </div>
        <CaptureThumbnail v-if="itemFor(row)!.capture?.attachmentID" :capture="itemFor(row)!.capture!" />
        <div v-if="itemFor(row)!.diagnostic" class="mt-1 rounded-md border border-danger/30 bg-danger-subtle px-2.5 py-2 text-[11px] leading-4 text-danger" role="note">
          <div class="font-medium">{{ itemFor(row)!.diagnostic!.message }}</div>
          <div v-if="itemFor(row)!.diagnostic!.guidance" class="mt-0.5 text-text-secondary">{{ itemFor(row)!.diagnostic!.guidance }}</div>
          <div class="mt-0.5 font-mono text-text-muted">Reference {{ itemFor(row)!.diagnostic!.referenceID }}</div>
        </div>
      </template>
    </template>
  </AITranscriptActivity>
</template>
