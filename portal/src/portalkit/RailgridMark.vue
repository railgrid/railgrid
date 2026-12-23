<!--
  Canonical: portal/src/portalkit (the console). Add-on bundles import it from
  source as @portal/portalkit/RailgridMark.vue (or ../portalkit/RailgridMark.vue
  from agentkit).

  Shared gradient-stroked Railgrid hexagon brand mark. Pass sizing and layout
  classes on the host element; Vue forwards them directly onto the root <svg>.
-->
<script setup lang="ts">
import { useId } from 'vue'

withDefaults(defineProps<{
  strokeWidth?: number
  topOpacity?: number
  bottomOpacity?: number
}>(), {
  strokeWidth: 2.5,
  topOpacity: 0.9,
  bottomOpacity: 0.22,
})

const gradientId = `rg-mark-${useId()}`
</script>

<template>
  <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
    <defs>
      <linearGradient :id="gradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="var(--color-accent)" :stop-opacity="topOpacity" />
        <stop offset="100%" stop-color="var(--color-accent)" :stop-opacity="bottomOpacity" />
      </linearGradient>
    </defs>
    <path
      d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
      fill="none"
      :stroke="`url(#${gradientId})`"
      :stroke-width="strokeWidth"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
  </svg>
</template>
