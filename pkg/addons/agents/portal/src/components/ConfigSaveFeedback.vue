<script setup lang="ts">
import { computed } from 'vue'
import InlineNotification, { type InlineNotificationTone } from '@portal/portalkit/InlineNotification.vue'

export type ConfigSaveStatus = 'idle' | 'dirty' | 'pending' | 'saved' | 'error'

const props = withDefaults(defineProps<{
  status: ConfigSaveStatus
  action: string
  newerEdits?: boolean
  id?: string
  error?: string
}>(), { newerEdits: false, id: undefined, error: undefined })

const tone = computed<InlineNotificationTone>(() => {
  if (props.status === 'error') return 'error'
  if (props.status === 'saved') return 'success'
  if (props.status === 'dirty') return 'warning'
  return 'info'
})

const message = computed(() => {
  switch (props.status) {
    case 'dirty': return 'Unsaved changes'
    case 'pending': return props.newerEdits ? `Saving ${props.action}… Newer edits remain unsaved.` : `Saving ${props.action}…`
    case 'saved': return `${props.action[0]?.toUpperCase() || ''}${props.action.slice(1)} saved.`
    case 'error': return props.error || `Could not save ${props.action}. Try again.`
    default: return ''
  }
})
</script>

<template>
  <InlineNotification
    v-if="status !== 'idle'"
    :id="id"
    class="agents-config-save-feedback"
    :tone="tone"
    :busy="status === 'pending'"
    :announce="status === 'error' ? 'assertive' : 'polite'"
    :data-config-save-status="status"
    :message="message"
  />
</template>
