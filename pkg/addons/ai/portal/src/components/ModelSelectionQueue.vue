<!-- Shared right-hand model staging queue for ProviderEditor (Screen 8) and
     ModelEditor (Screen 12). -->
<script setup lang="ts">
import { Star, X } from 'lucide-vue-next'

withDefaults(defineProps<{
  selected: readonly string[]
  title: string
  emptyHint: string
  footerHint: string
  makeDefault: boolean
  defaultModelId: string
  disabled?: boolean
  ariaLabel?: string
}>(), {
  disabled: false,
  ariaLabel: 'Selected models',
})

const emit = defineEmits<{
  'toggle-default': [id: string]
  remove: [id: string]
}>()
</script>

<template>
  <aside class="ai-wb-right" :aria-label="ariaLabel">
    <div class="ai-wb-right__top">
      <div class="ai-row-between">
        <span class="ai-section-label">{{ title }}</span>
        <span class="ai-count">{{ selected.length }} model{{ selected.length === 1 ? '' : 's' }}</span>
      </div>

      <div v-if="!selected.length" class="ai-queue-empty">
        <p class="ai-queue-empty__title">No models selected</p>
        <p class="ai-hint">{{ emptyHint }}</p>
      </div>
      <ul v-else class="ai-selection-list" aria-label="Models staged to add">
        <li v-for="id in selected" :key="id" class="ai-selected-item">
          <code class="ai-selected-id" :title="id">{{ id }}</code>
          <div class="ai-selected-actions">
            <button
              type="button"
              class="ai-default-btn"
              :class="{ 'is-active': makeDefault && defaultModelId === id }"
              :aria-pressed="makeDefault && defaultModelId === id"
              :title="makeDefault && defaultModelId === id ? 'Workspace default model (click to unset)' : `Make ${id} workspace default`"
              :disabled="disabled"
              @click="emit('toggle-default', id)"
            >
              <Star :size="11" :stroke-width="1.9" aria-hidden="true" />
              <span>{{ makeDefault && defaultModelId === id ? 'Default' : 'Set default' }}</span>
            </button>
            <button
              type="button"
              class="ai-remove-btn"
              :aria-label="`Remove ${id}`"
              :title="`Remove ${id}`"
              :disabled="disabled"
              @click="emit('remove', id)"
            >
              <X :size="13" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
        </li>
      </ul>
    </div>

    <div class="ai-wb-right__bottom">
      <p class="ai-hint">{{ footerHint }}</p>
      <slot name="footer" />
    </div>
  </aside>
</template>
