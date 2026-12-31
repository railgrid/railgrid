<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AINoModelsSetupCard renders the dormant conversation composer when a workspace
  has zero chat models, reusing AIComposer so its surface, border, radius, and
  shadow match the live composer across light and dark modes.
-->
<script setup lang="ts">
import AIComposer from './AIComposer.vue'
import AIProviderBrandIcon from './AIProviderBrandIcon.vue'
import type { AIProviderBrand } from './modelBrand'
import { ensureAgentUIStyles } from './styles'

withDefaults(defineProps<{
  title: string
  placeholder: string
  statusText: string
  providerState?: 'none' | 'ready' | 'unready'
  providerLabel?: string
  providerBrand?: AIProviderBrand | null
  compact?: boolean
}>(), {
  providerState: 'none',
  providerLabel: '',
  providerBrand: null,
  compact: false,
})

ensureAgentUIStyles()
</script>

<template>
  <div class="k-ai-model-setup" :class="{ 'k-ai-model-setup--compact': compact }">
    <h2 class="k-ai-sr-only">{{ title }}</h2>
    <AIComposer :compact="compact" class="k-ai-model-setup__composer">
      <template #editor>
        <div class="k-ai-model-setup__surface">
          <p class="k-ai-model-setup__placeholder">{{ placeholder }}</p>
          <div class="k-ai-model-setup__bar">
            <div class="k-ai-model-setup__status">
              <template v-if="providerState === 'none'">
                <span class="k-ai-model-setup__brands" aria-hidden="true">
                  <AIProviderBrandIcon brand="openai" :size="12" />
                  <AIProviderBrandIcon brand="anthropic" :size="12" />
                  <AIProviderBrandIcon brand="google" :size="12" />
                  <AIProviderBrandIcon brand="openrouter" :size="12" />
                </span>
                <span class="k-ai-model-setup__status-text">{{ statusText }}</span>
              </template>
              <template v-else>
                <AIProviderBrandIcon :brand="providerBrand" :size="13" aria-hidden="true" />
                <span v-if="providerLabel" class="k-ai-model-setup__provider-name">{{ providerLabel }}</span>
                <span
                  class="k-ai-model-setup__dot"
                  :class="providerState === 'ready' ? 'k-ai-model-setup__dot--ready' : 'k-ai-model-setup__dot--warning'"
                  aria-hidden="true"
                />
                <span class="k-ai-model-setup__status-text">{{ statusText }}</span>
              </template>
            </div>
            <div v-if="$slots.primary" class="k-ai-model-setup__primary">
              <slot name="primary" />
            </div>
          </div>
        </div>
      </template>
    </AIComposer>
    <div v-if="$slots.secondary" class="k-ai-model-setup__caption">
      <slot name="secondary" />
    </div>
  </div>
</template>
