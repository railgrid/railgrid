<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { AlertTriangle, Check, Eye, Loader2, Wifi, WifiOff } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'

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

ensureRailgridUIStyles()

const defaultLabels: Record<SaveStatusState, string> = {
  saved: 'Saved',
  saving: 'Saving…',
  unsaved: 'Unsaved',
  live: 'Live editing',
  'viewing-live': 'Viewing live',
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
  if (props.state === 'live' || props.state === 'viewing-live') return 'k-save-status--accent'
  return ''
})
const spinning = computed(() => props.state === 'saving' || props.state === 'reconnecting')
</script>

<template>
  <span class="k-save-status" :class="toneClass" role="status" aria-live="polite">
    <Loader2 v-if="spinning" class="k-spin" :size="13" :stroke-width="2" aria-hidden="true" />
    <AlertTriangle v-else-if="state === 'error' || state === 'conflict'" :size="13" :stroke-width="2" aria-hidden="true" />
    <WifiOff v-else-if="state === 'offline'" :size="13" :stroke-width="2" aria-hidden="true" />
    <Wifi v-else-if="state === 'live' || state === 'viewing-live'" :size="13" :stroke-width="2" aria-hidden="true" />
    <Eye v-else-if="state === 'view-only'" :size="13" :stroke-width="2" aria-hidden="true" />
    <Check v-else-if="state === 'saved'" :size="13" :stroke-width="2" aria-hidden="true" />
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
