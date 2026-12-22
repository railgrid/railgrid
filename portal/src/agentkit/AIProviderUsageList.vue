<script setup lang="ts">
import type { AIUsageGroupDisplay } from './providerUsage'
import { formatFullTimestamp } from '../portalkit/timestamp'

defineProps<{
  groups: readonly AIUsageGroupDisplay[]
}>()

const USAGE_RING_RADIUS = 9
const USAGE_RING_CIRCUMFERENCE = 2 * Math.PI * USAGE_RING_RADIUS

function usageRingDashOffset(pct: number): string {
  const clamped = Math.max(0, Math.min(100, pct))
  return (USAGE_RING_CIRCUMFERENCE * (1 - clamped / 100)).toFixed(2)
}
</script>

<template>
  <div v-for="group in groups" :key="group.provider" class="k-ai-model-menu__usage-group">
    <div class="k-ai-model-menu__usage-group-title">{{ group.label }}</div>
    <div v-for="win in group.windows" :key="win.key" class="k-ai-model-menu__usage-row">
      <div class="k-ai-model-menu__usage-meta">
        <div class="k-ai-model-menu__usage-label">{{ win.label }}</div>
        <div
          v-if="win.resetText"
          class="k-ai-model-menu__usage-reset"
          :class="{ 'is-danger': win.tone === 'danger' }"
          :title="win.resetTime ? formatFullTimestamp(win.resetTime) : undefined"
        >
          {{ win.resetText }}
        </div>
      </div>
      <div class="k-ai-model-menu__usage-right">
        <span class="k-ai-model-menu__usage-pct" :class="`is-${win.tone}`">{{ win.percentText }}</span>
        <svg
          v-if="win.remainingPercent !== null"
          class="k-ai-model-menu__usage-ring"
          viewBox="0 0 20 20"
          aria-hidden="true"
        >
          <circle class="k-ai-model-menu__usage-ring-track" cx="10" cy="10" :r="USAGE_RING_RADIUS" fill="none" stroke-width="2" />
          <circle
            class="k-ai-model-menu__usage-ring-arc"
            :class="`is-${win.tone}`"
            cx="10"
            cy="10"
            :r="USAGE_RING_RADIUS"
            fill="none"
            stroke-width="2"
            stroke-linecap="round"
            :stroke-dasharray="USAGE_RING_CIRCUMFERENCE.toFixed(2)"
            :stroke-dashoffset="usageRingDashOffset(win.remainingPercent)"
          />
        </svg>
      </div>
    </div>
  </div>
</template>
