<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { Eye, Loader2, RotateCcw } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import ResourceTimestamp from './ResourceTimestamp.vue'

export interface RevisionListItem {
  id: string
  title?: string
  authorName: string
  timestamp?: string | null
  current?: boolean
  namedVersion?: string
  canPreview?: boolean
  canRestore?: boolean
}

export interface RevisionListGroup {
  label: string
  items: readonly RevisionListItem[]
}

withDefaults(defineProps<{
  groups: readonly RevisionListGroup[]
  activePreviewId?: string
  loading?: boolean
  hasMore?: boolean
  emptyMessage?: string
}>(), {
  activePreviewId: '',
  loading: false,
  hasMore: false,
  emptyMessage: 'No saved revisions yet.',
})

const emit = defineEmits<{
  preview: [id: string]
  restore: [id: string]
  loadMore: []
}>()

ensureRailgridUIStyles()
</script>

<template>
  <div class="k-revision-list">
    <slot name="summary" />
    <div v-if="loading && !groups.length" class="k-revision-list__loading" role="status">
      <Loader2 class="k-spin" :size="14" aria-hidden="true" />
      <span>Loading revisions…</span>
    </div>
    <p v-else-if="!groups.length && !loading" class="k-revision-list__meta">{{ emptyMessage }}</p>
    <section v-for="group in groups" :key="group.label" class="k-revision-list__group">
      <div class="k-eyebrow">{{ group.label }}</div>
      <ul class="k-revision-list__items">
        <li
          v-for="item in group.items"
          :key="item.id"
          class="k-revision-list__item"
          :class="{ 'k-revision-list__item--active': item.current || item.id === activePreviewId }"
        >
          <div class="k-revision-list__row">
            <span class="k-revision-list__title">{{ item.namedVersion || item.title || 'Saved revision' }}</span>
            <span v-if="item.current" class="k-badge k-badge--label">Current</span>
          </div>
          <div class="k-revision-list__row k-revision-list__meta">
            <span>{{ item.authorName }}</span>
            <ResourceTimestamp :value="item.timestamp" label="Saved" />
          </div>
          <div v-if="$slots['item-details']" class="k-revision-list__details">
            <slot name="item-details" :item="item" />
          </div>
          <div v-if="(!item.current && (item.canPreview !== false || item.canRestore !== false)) || $slots['item-actions']" class="k-revision-list__actions">
            <button
              v-if="!item.current && item.canPreview !== false"
              type="button"
              class="k-btn k-btn--ghost k-btn--sm"
              @click="emit('preview', item.id)"
            >
              <Eye :size="13" aria-hidden="true" />
              <span>Preview</span>
            </button>
            <button
              v-if="!item.current && item.canRestore !== false"
              type="button"
              class="k-btn k-btn--ghost k-btn--sm"
              @click="emit('restore', item.id)"
            >
              <RotateCcw :size="13" aria-hidden="true" />
              <span>Restore</span>
            </button>
            <slot name="item-actions" :item="item" />
          </div>
        </li>
      </ul>
    </section>

    <button
      v-if="hasMore"
      type="button"
      class="k-btn k-btn--ghost k-btn--sm"
      :disabled="loading"
      @click="emit('loadMore')"
    >
      <Loader2 v-if="loading" class="k-spin" :size="14" aria-hidden="true" />
      <span>{{ loading ? 'Loading older revisions…' : 'Load older revisions' }}</span>
    </button>
  </div>
</template>
