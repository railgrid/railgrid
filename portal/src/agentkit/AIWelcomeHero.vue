<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIWelcomeHero owns the floating faded Railgrid hexagon emblem, greeting
  heading, optional subtitle, and centered follow-on slot shared across Home,
  Threads, and the Agents side panel.
-->
<script setup lang="ts">
import RailgridMark from '../portalkit/RailgridMark.vue'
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
</script>

<template>
  <div class="k-ai-welcome-hero" :class="{ 'k-ai-welcome-hero--compact': compact }">
    <RailgridMark class="k-ai-welcome-hero__mark" :stroke-width="markStrokeWidth" />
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
