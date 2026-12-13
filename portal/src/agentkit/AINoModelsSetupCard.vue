<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AINoModelsSetupCard presents the zero-chat-models setup prompt with a
  recommended action slot and secondary escape hatch (such as switching to or
  creating a Harness agent).
-->
<script setup lang="ts">
import { Cpu } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'

withDefaults(defineProps<{
  title: string
  badge?: string
  description: string
  compact?: boolean
}>(), {
  badge: '',
  compact: false,
})

ensureAgentUIStyles()
</script>

<template>
  <div class="k-card k-card--flat k-ai-model-setup" :class="{ 'k-ai-model-setup--compact': compact }">
    <div class="k-ai-model-setup__lead">
      <span class="k-ai-model-setup__badge" aria-hidden="true">
        <Cpu :size="18" :stroke-width="1.75" />
      </span>
      <div class="k-ai-model-setup__copy">
        <div class="k-ai-model-setup__title-row">
          <h2 class="k-ai-model-setup__title">{{ title }}</h2>
          <span v-if="badge" class="k-ai-model-setup__tag">{{ badge }}</span>
        </div>
        <p class="k-ai-model-setup__desc">{{ description }}</p>
      </div>
    </div>
    <div v-if="$slots.primary || $slots.secondary" class="k-ai-model-setup__actions">
      <slot name="primary" />
      <slot name="secondary" />
    </div>
  </div>
</template>
