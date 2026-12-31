<!--
  Quiet inline save/sync status indicator for full-bleed workbench headers.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { AlertTriangle, Check, Eye, LoaderCircle, WifiOff } from 'lucide-vue-next'

export type SaveStatusState =
  | 'saved'
  | 'saving'
  | 'unsaved'
  | 'live'
  | 'viewing-live'
  | 'reconnecting'
  | 'offline'
  | 'view-only'
  | 'error'
  | 'conflict'

const props = withDefaults(defineProps<{
  state: SaveStatusState
  label?: string
  actionLabel?: string
  actionDisabled?: boolean
}>(), {
  label: '',
  actionLabel: '',
  actionDisabled: false,
})

const emit = defineEmits<{
  action: []
}>()

const defaultLabels: Record<SaveStatusState, string> = {
  saved: 'Saved',
  saving: 'Saving…',
  unsaved: 'Unsaved',
  live: 'Saved',
  'viewing-live': 'View only',
  reconnecting: 'Reconnecting…',
  offline: 'Offline',
  'view-only': 'View only',
  error: 'Not saved',
  conflict: 'Edit conflict',
}

const resolvedLabel = computed(() => props.label.trim() || defaultLabels[props.state])
const toneClass = computed(() => {
  if (props.state === 'error') return 'k-save-status--danger'
  if (props.state === 'conflict' || props.state === 'offline' || props.state === 'reconnecting') return 'k-save-status--warning'
  return ''
})
const spinning = computed(() => props.state === 'saving' || props.state === 'reconnecting')
</script>

<template>
  <span class="k-save-status" :class="toneClass" role="status" aria-live="polite">
    <LoaderCircle v-if="spinning" class="k-spin" :size="13" :stroke-width="1.75" aria-hidden="true" />
    <AlertTriangle v-else-if="state === 'error' || state === 'conflict'" :size="13" :stroke-width="1.75" aria-hidden="true" />
    <WifiOff v-else-if="state === 'offline'" :size="13" :stroke-width="1.75" aria-hidden="true" />
    <Eye v-else-if="state === 'view-only' || state === 'viewing-live'" :size="13" :stroke-width="1.75" aria-hidden="true" />
    <Check v-else-if="state === 'saved' || state === 'live'" :size="13" :stroke-width="1.75" aria-hidden="true" />
    <span>{{ resolvedLabel }}</span>
    <button
      v-if="actionLabel"
      type="button"
      class="k-save-status__action"
      :disabled="actionDisabled"
      @click="emit('action')"
    >
      {{ actionLabel }}
    </button>
  </span>
</template>
