<script setup lang="ts">
import { computed } from 'vue'

type Tone = 'success' | 'warning' | 'danger' | 'muted'
type ToneConfig = { toneClass: string; dotClass: string }

const props = withDefaults(
  defineProps<{
    status: string
    connected?: boolean | null
    tone?: Tone | null
  }>(),
  { connected: null, tone: null },
)

const toneConfig: Record<Tone, ToneConfig> = {
  success: { toneClass: 'k-badge--success', dotClass: 'k-badge__dot--success' },
  warning: { toneClass: 'k-badge--warning', dotClass: 'k-badge__dot--warning' },
  danger: { toneClass: 'k-badge--danger', dotClass: 'k-badge__dot--danger' },
  muted: { toneClass: 'k-badge--muted', dotClass: 'k-badge__dot--muted' },
}

const config = computed(() => {
  if (props.connected === false)
    return toneConfig.danger

  if (props.tone) {
    return toneConfig[props.tone]
  }

  switch (props.status?.toLowerCase()) {
    case 'ready':
    case 'succeeded':
    case 'committed':
    case 'active':
    case 'connected':
    case 'loaded':
      return toneConfig.success
    case 'scheduling':
    case 'queued':
    case 'building':
    case 'pending':
    case 'provisioning':
    case 'running':
    case 'retrying':
    case 'status unavailable':
    case 'loading':
    case 'starting':
    case 'loaded unverified':
      return toneConfig.warning
    case 'terminating':
    case 'failed':
    case 'error':
    case 'repository missing':
    case 'connection missing':
    case 'disconnected':
    case 'unreachable':
    case 'needs attention':
      return toneConfig.danger
    default:
      return toneConfig.muted
  }
})

const isInProgress = computed(() => {
  const status = props.status?.toLowerCase()
  return props.connected !== false && config.value.toneClass !== toneConfig.danger.toneClass &&
    ['scheduling', 'queued', 'building', 'pending', 'provisioning', 'running', 'retrying', 'loading', 'starting', 'deleting', 'deleting…'].includes(status)
})
</script>

<template>
  <span
    class="k-badge k-status-badge"
    :class="config.toneClass"
  >
    <span
      class="k-badge__dot"
      :class="[config.dotClass, { 'live-dot': isInProgress }]"
      aria-hidden="true"
    />
    {{ status }}
  </span>
</template>
