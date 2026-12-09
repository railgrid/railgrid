<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { ChevronRight, Plus } from 'lucide-vue-next'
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
  resolvedExpanded?: boolean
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
  resolvedExpanded: false,
  emptyMessage: 'Select content or choose New comment to start a discussion.',
  canCreate: true,
  createLabel: 'New comment',
  hasThreads: false,
})

const emit = defineEmits<{
  'update:filter': [value: CommentsFilter]
  'update:search': [value: string]
  'update:resolvedExpanded': [value: boolean]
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
    <div v-else-if="!resolvedCount && !$slots.composer" class="k-comments-panel__empty">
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
    <p v-else-if="!resolvedCount" class="k-comments-panel__empty">
      <span>{{ emptyMessage }}</span>
    </p>

    <div v-if="resolvedCount > 0 && $slots.resolved" class="k-comments-panel__resolved-section">
      <button
        type="button"
        class="k-comments-panel__resolved-toggle"
        :aria-expanded="resolvedExpanded ? 'true' : 'false'"
        @click="emit('update:resolvedExpanded', !resolvedExpanded)"
      >
        <span class="k-comments-panel__resolved-label">
          <span>Resolved</span>
          <span class="k-comments-panel__resolved-count">{{ resolvedCount }}</span>
        </span>
        <ChevronRight
          :size="15"
          class="k-comments-panel__resolved-chevron"
          :class="{ 'is-expanded': resolvedExpanded }"
          aria-hidden="true"
        />
      </button>
      <div v-if="resolvedExpanded" class="k-comments-panel__resolved-list">
        <slot name="resolved" />
      </div>
    </div>

    <slot name="after-list" />
  </div>
</template>
