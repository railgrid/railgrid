<script setup lang="ts">
// The heading of a management page: its title from managementSections, how
// many rows it lists, and a Refresh control.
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

const title = computed(() => managementSections.find(section => section.path === props.path)?.title ?? '')

function refresh() {
  if (!props.loading) emit('refresh')
}
</script>

<template>
  <header class="mb-4 flex flex-wrap items-center justify-between gap-3">
    <div class="flex min-w-0 flex-wrap items-baseline gap-2">
      <h2 :id="`management-${path}-title`" class="text-[15px] font-semibold text-text-primary outline-none">{{ title }}</h2>
      <span class="text-[11px] text-text-muted" role="status" aria-live="polite" aria-atomic="true" data-management-count>{{ count }}</span>
    </div>
    <button
      type="button"
      class="k-btn k-btn--ghost text-[11px]"
      :aria-disabled="loading || undefined"
      :aria-busy="loading || undefined"
      @click="refresh"
    >
      <RefreshCw class="h-3.5 w-3.5" :class="loading ? 'k-spin' : ''" :stroke-width="1.75" aria-hidden="true" />
      {{ loading ? 'Refreshing…' : 'Refresh' }}
    </button>
  </header>
</template>
