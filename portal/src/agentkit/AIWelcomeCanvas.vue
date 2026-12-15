<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIWelcomeCanvas renders the centered AIWelcomeHero and bottom-docked
  composer/setup shell (and centered setup mode with subtle wavy contour grid
  when AI setup is needed) shared by Workspace Home and zero-agent empty states.
-->
<script setup lang="ts">
import AIWelcomeHero from './AIWelcomeHero.vue'
import { ensureAgentUIStyles } from './styles'

withDefaults(defineProps<{
  heading: string
  headingId?: string
  headingTag?: 'h1' | 'h2'
  subtitle?: string
  setupMode?: boolean
  compact?: boolean
  showDock?: boolean
  ariaLabel?: string
}>(), {
  headingId: '',
  headingTag: 'h1',
  subtitle: '',
  setupMode: false,
  compact: false,
  showDock: true,
  ariaLabel: '',
})

ensureAgentUIStyles()
</script>

<template>
  <section
    class="k-ai-welcome-canvas"
    :class="{
      'k-ai-welcome-canvas--setup': setupMode,
      'k-ai-welcome-canvas--compact': compact,
    }"
    :aria-labelledby="headingId || undefined"
    :aria-label="!headingId ? (ariaLabel || heading) : undefined"
  >
    <div v-if="setupMode" class="contour-grid k-ai-welcome-canvas__contour" aria-hidden="true" />
    <div class="k-ai-welcome-canvas__hero">
      <AIWelcomeHero
        :heading="heading"
        :heading-id="headingId"
        :heading-tag="headingTag"
        :subtitle="subtitle"
        :compact="compact"
      >
        <slot name="hero-extra" />
      </AIWelcomeHero>
    </div>
    <div v-if="showDock" class="k-ai-welcome-canvas__dock">
      <slot name="actions" />
      <div v-if="$slots.dock || $slots.caption" class="k-ai-welcome-canvas__composer-shell">
        <div class="k-ai-welcome-canvas__composer-wrap">
          <slot name="dock" />
          <div v-if="$slots.caption" class="k-ai-welcome-canvas__caption">
            <slot name="caption" />
          </div>
        </div>
      </div>
    </div>
  </section>
</template>
