<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIWelcomeHero owns the floating faded Railgrid hexagon emblem, greeting
  heading, optional subtitle, and centered follow-on slot shared across Home,
  Threads, and the Agents side panel.
-->
<script setup lang="ts">
import { useId } from 'vue'
import { ensureAgentUIStyles } from './styles'

withDefaults(defineProps<{
  heading: string
  headingId?: string
  headingTag?: 'h1' | 'h2'
  subtitle?: string
  compact?: boolean
  markStrokeWidth?: number
}>(), {
  headingId: '',
  headingTag: 'h1',
  subtitle: '',
  compact: false,
  markStrokeWidth: 2.5,
})

ensureAgentUIStyles()

const markGradientId = `rg-welcome-mark-${useId()}`
</script>

<template>
  <div class="k-ai-welcome-hero" :class="{ 'k-ai-welcome-hero--compact': compact }">
    <svg class="k-ai-welcome-hero__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <defs>
        <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
          <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
        </linearGradient>
      </defs>
      <path
        d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
        fill="none"
        :stroke="`url(#${markGradientId})`"
        :stroke-width="markStrokeWidth"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
    </svg>
    <component
      :is="headingTag"
      :id="headingId || undefined"
      class="k-ai-welcome-hero__heading"
    >
      {{ heading }}
    </component>
    <p v-if="subtitle" class="k-ai-welcome-hero__subtitle">{{ subtitle }}</p>
    <slot />
  </div>
</template>
