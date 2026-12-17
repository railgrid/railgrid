<script setup lang="ts">
// The heading of a management page: single-level ResourcePage h1 + description,
// how many rows it lists, and a Refresh control.
import { computed } from 'vue'
import { RefreshCw } from 'lucide-vue-next'
import { managementSections } from './managementSections'

const props = defineProps<{
  // The section's path under /management.
  path: string
  // "12 organizations", or '' while nothing is loaded.
  count: string
  loading: boolean
}>()

const emit = defineEmits<{ refresh: [] }>()

const section = computed(() => managementSections.find(s => s.path === props.path))
const title = computed(() => section.value?.title ?? '')
const description = computed(() => section.value?.description ?? '')

function refresh() {
  if (!props.loading) emit('refresh')
}
</script>

<template>
  <header class="k-resource-page__header mb-4">
    <div class="k-resource-page__heading">
      <h1 :id="`management-${path}-title`" class="k-resource-page__title" tabindex="-1">{{ title }}</h1>
      <div class="k-resource-page__meta">
        <span role="status" aria-live="polite" aria-atomic="true" data-management-count>{{ count }}</span>
      </div>
      <p v-if="description" class="k-resource-page__subtitle">{{ description }}</p>
    </div>
    <div class="k-resource-page__header-side">
      <div class="k-resource-page__actions">
        <button
          type="button"
          class="k-btn k-btn--ghost"
          :aria-disabled="loading || undefined"
          :aria-busy="loading || undefined"
          @click="refresh"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="loading ? 'k-spin' : ''" :stroke-width="1.75" aria-hidden="true" />
          {{ loading ? 'Refreshing…' : 'Refresh' }}
        </button>
      </div>
    </div>
  </header>
</template>
