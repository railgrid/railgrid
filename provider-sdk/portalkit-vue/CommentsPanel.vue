<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { Plus } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import SegmentedControl from './SegmentedControl.vue'

export type CommentsFilter = 'open' | 'resolved' | 'all'

withDefaults(defineProps<{
  filter?: CommentsFilter
  search?: string
  showFilter?: boolean
  showSearch?: boolean
  openCount?: number
  resolvedCount?: number
  emptyMessage?: string
  canCreate?: boolean
  createLabel?: string
  hasThreads?: boolean
}>(), {
  filter: 'open',
  search: '',
  showFilter: true,
  showSearch: false,
  openCount: 0,
  resolvedCount: 0,
  emptyMessage: 'Select content or choose New comment to start a discussion.',
  canCreate: true,
  createLabel: 'New comment',
  hasThreads: false,
})

const emit = defineEmits<{
  'update:filter': [value: CommentsFilter]
  'update:search': [value: string]
  create: []
}>()

ensureRailgridUIStyles()

const filterOptions = [
  { value: 'open', label: 'Open' },
  { value: 'resolved', label: 'Resolved' },
  { value: 'all', label: 'All' },
]
</script>

<template>
  <div class="k-comments-panel">
    <div v-if="showFilter || canCreate" class="k-comments-panel__controls">
      <SegmentedControl
        v-if="showFilter"
        :model-value="filter"
        :options="filterOptions"
        ariaLabel="Comment filter"
        @update:model-value="emit('update:filter', $event as CommentsFilter)"
      />
      <button
        v-if="canCreate"
        type="button"
        class="k-btn k-btn--ghost k-btn--sm"
        @click="emit('create')"
      >
        <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ createLabel }}</span>
      </button>
    </div>

    <input
      v-if="showSearch"
      :value="search"
      type="search"
      class="k-comments-panel__search"
      placeholder="Search comments…"
      aria-label="Search comments"
      @input="emit('update:search', ($event.target as HTMLInputElement).value)"
    />

    <slot name="composer" />
    <slot name="before-list" />

    <div v-if="hasThreads" class="k-comments-panel__list">
      <slot />
    </div>
    <div v-else-if="!$slots.composer" class="k-comments-panel__empty">
      <span>{{ emptyMessage }}</span>
      <button
        v-if="canCreate"
        type="button"
        class="k-btn k-btn--primary k-btn--sm"
        @click="emit('create')"
      >
        <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ createLabel }}</span>
      </button>
    </div>
    <p v-else class="k-comments-panel__empty">
      <span>{{ emptyMessage }}</span>
    </p>

    <slot name="after-list" />
  </div>
</template>
