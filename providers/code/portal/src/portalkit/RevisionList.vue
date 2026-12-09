<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { ChevronRight, Eye, Loader2, MoreHorizontal, RotateCcw } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'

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

interface RevisionCluster {
  id: string
  head: RevisionListItem
  children: RevisionListItem[]
  authors: string[]
  totalCount: number
}

const props = withDefaults(defineProps<{
  groups: readonly RevisionListGroup[]
  activePreviewId?: string
  burstWindowMs?: number
  loading?: boolean
  hasMore?: boolean
  emptyMessage?: string
}>(), {
  activePreviewId: '',
  burstWindowMs: 10 * 60_000,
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

const rootRef = ref<HTMLElement | null>(null)
const expandedClusters = ref<Set<string>>(new Set())
const openMenuFor = ref<string | null>(null)

const timeFormatter = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' })
const fullTimeFormatter = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function parseMs(iso?: string | null): number | null {
  if (!iso) return null
  const ts = Date.parse(iso)
  return Number.isFinite(ts) ? ts : null
}

function formatHeadline(item: RevisionListItem): string {
  const ts = parseMs(item.timestamp)
  if (ts !== null) return timeFormatter.format(new Date(ts))
  return item.namedVersion || item.title || 'Saved revision'
}

function formatExactTime(iso?: string | null): string | undefined {
  const ts = parseMs(iso)
  return ts !== null ? fullTimeFormatter.format(new Date(ts)) : undefined
}

function uniqueAuthors(items: readonly RevisionListItem[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const item of items) {
    const name = item.authorName?.trim()
    if (name && !seen.has(name)) {
      seen.add(name)
      out.push(name)
    }
  }
  return out
}

const groupedClusters = computed(() =>
  props.groups.map((group) => {
    const clusters: RevisionCluster[] = []
    for (const item of group.items) {
      const prev = clusters.length ? clusters[clusters.length - 1] : undefined
      const prevItem = prev ? (prev.children.length ? prev.children[prev.children.length - 1] : prev.head) : undefined
      const prevMs = parseMs(prevItem?.timestamp)
      const currMs = parseMs(item.timestamp)
      const sameBurst =
        props.burstWindowMs > 0 &&
        prev &&
        prevMs !== null &&
        currMs !== null &&
        !prev.head.namedVersion &&
        !item.namedVersion &&
        Math.abs(prevMs - currMs) <= props.burstWindowMs

      if (sameBurst && prev) {
        prev.children.push(item)
        prev.totalCount += 1
        prev.authors = uniqueAuthors([prev.head, ...prev.children])
      } else {
        clusters.push({
          id: item.id,
          head: item,
          children: [],
          authors: uniqueAuthors([item]),
          totalCount: 1,
        })
      }
    }
    return { label: group.label, clusters }
  }),
)

function clusterSubtitle(cluster: RevisionCluster): string {
  if (cluster.head.current) {
    return cluster.children.length > 0
      ? `Current version · ${cluster.totalCount} edits`
      : 'Current version'
  }
  if (cluster.children.length > 0) return `${cluster.totalCount} edits`
  return cluster.head.title || ''
}

function hasItemActions(item: RevisionListItem): boolean {
  return !item.current && (item.canPreview !== false || item.canRestore !== false)
}

function toggleCluster(id: string): void {
  const next = new Set(expandedClusters.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expandedClusters.value = next
}

function toggleMenu(id: string): void {
  openMenuFor.value = openMenuFor.value === id ? null : id
}

function closeMenu(): void {
  openMenuFor.value = null
}

function activateItem(item: RevisionListItem): void {
  closeMenu()
  if (!item.current && item.canPreview !== false) emit('preview', item.id)
}

function onDocumentPointerDown(event: PointerEvent): void {
  if (!openMenuFor.value) return
  const target = event.target as HTMLElement | null
  if (target && target.closest('.k-revision-list__menu, .k-revision-list__more') && rootRef.value?.contains(target)) {
    return
  }
  closeMenu()
}

function onKeyDown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && openMenuFor.value) {
    event.stopPropagation()
    closeMenu()
  }
}

onMounted(() => {
  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', onDocumentPointerDown, true)
  }
})

onBeforeUnmount(() => {
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', onDocumentPointerDown, true)
  }
})
</script>

<template>
  <div ref="rootRef" class="k-revision-list" @keydown="onKeyDown">
    <slot name="summary" />
    <div v-if="loading && !groups.length" class="k-revision-list__loading" role="status">
      <Loader2 class="k-spin" :size="14" aria-hidden="true" />
      <span>Loading revisions…</span>
    </div>
    <p v-else-if="!groups.length && !loading" class="k-revision-list__meta">{{ emptyMessage }}</p>

    <section v-for="group in groupedClusters" :key="group.label" class="k-revision-list__group">
      <div class="k-revision-list__day">{{ group.label }}</div>
      <ul class="k-revision-list__items">
        <li v-for="cluster in group.clusters" :key="cluster.id" class="k-revision-list__cluster">
          <div
            class="k-revision-list__entry"
            :class="{
              'is-active': cluster.head.id === activePreviewId,
              'is-current': cluster.head.current,
              'is-clickable': !cluster.head.current && cluster.head.canPreview !== false,
              'is-menu-open': openMenuFor === cluster.head.id,
            }"
            @click="activateItem(cluster.head)"
          >
            <button
              v-if="cluster.children.length > 0"
              type="button"
              class="k-revision-list__toggle"
              :aria-expanded="expandedClusters.has(cluster.id) ? 'true' : 'false'"
              aria-label="Show detailed versions"
              title="Show detailed versions"
              @click.stop="toggleCluster(cluster.id)"
            >
              <ChevronRight
                :size="14"
                class="k-revision-list__chevron"
                :class="{ 'is-expanded': expandedClusters.has(cluster.id) }"
                aria-hidden="true"
              />
            </button>
            <span v-else class="k-revision-list__gutter" aria-hidden="true" />

            <div class="k-revision-list__main">
              <div class="k-revision-list__headline">
                <span class="k-revision-list__time" :title="formatExactTime(cluster.head.timestamp)">
                  {{ formatHeadline(cluster.head) }}
                </span>
                <span v-if="cluster.head.namedVersion" class="k-badge k-badge--label">{{ cluster.head.namedVersion }}</span>
              </div>
              <div v-if="clusterSubtitle(cluster)" class="k-revision-list__subtitle">
                {{ clusterSubtitle(cluster) }}
              </div>
              <div class="k-revision-list__author">
                <span class="k-revision-list__dot" aria-hidden="true" />
                <span>{{ cluster.authors.join(', ') }}</span>
              </div>
              <div v-if="$slots['item-details']" class="k-revision-list__details">
                <slot name="item-details" :item="cluster.head" />
              </div>
            </div>

            <div v-if="hasItemActions(cluster.head)" class="k-revision-list__more-wrap" @click.stop>
              <button
                type="button"
                class="k-revision-list__more"
                aria-label="Version actions"
                title="Version actions"
                aria-haspopup="menu"
                :aria-expanded="openMenuFor === cluster.head.id ? 'true' : 'false'"
                @click="toggleMenu(cluster.head.id)"
              >
                <MoreHorizontal :size="15" :stroke-width="1.8" aria-hidden="true" />
              </button>
              <div v-if="openMenuFor === cluster.head.id" class="k-revision-list__menu" role="menu">
                <button
                  v-if="cluster.head.canPreview !== false"
                  type="button"
                  role="menuitem"
                  class="k-revision-list__menu-item"
                  @click="closeMenu(); emit('preview', cluster.head.id)"
                >
                  <Eye :size="13" aria-hidden="true" />
                  <span>Preview this version</span>
                </button>
                <button
                  v-if="cluster.head.canRestore !== false"
                  type="button"
                  role="menuitem"
                  class="k-revision-list__menu-item"
                  @click="closeMenu(); emit('restore', cluster.head.id)"
                >
                  <RotateCcw :size="13" aria-hidden="true" />
                  <span>Restore this version</span>
                </button>
              </div>
            </div>
          </div>

          <ul v-if="cluster.children.length > 0 && expandedClusters.has(cluster.id)" class="k-revision-list__children">
            <li
              v-for="child in cluster.children"
              :key="child.id"
              class="k-revision-list__entry k-revision-list__entry--child"
              :class="{
                'is-active': child.id === activePreviewId,
                'is-clickable': !child.current && child.canPreview !== false,
                'is-menu-open': openMenuFor === child.id,
              }"
              @click="activateItem(child)"
            >
              <div class="k-revision-list__main">
                <div class="k-revision-list__headline">
                  <span class="k-revision-list__time" :title="formatExactTime(child.timestamp)">
                    {{ formatHeadline(child) }}
                  </span>
                </div>
                <div v-if="child.title" class="k-revision-list__subtitle">{{ child.title }}</div>
                <div class="k-revision-list__author">
                  <span class="k-revision-list__dot" aria-hidden="true" />
                  <span>{{ child.authorName }}</span>
                </div>
              </div>

              <div v-if="hasItemActions(child)" class="k-revision-list__more-wrap" @click.stop>
                <button
                  type="button"
                  class="k-revision-list__more"
                  aria-label="Version actions"
                  title="Version actions"
                  aria-haspopup="menu"
                  :aria-expanded="openMenuFor === child.id ? 'true' : 'false'"
                  @click="toggleMenu(child.id)"
                >
                  <MoreHorizontal :size="15" :stroke-width="1.8" aria-hidden="true" />
                </button>
                <div v-if="openMenuFor === child.id" class="k-revision-list__menu" role="menu">
                  <button
                    v-if="child.canPreview !== false"
                    type="button"
                    role="menuitem"
                    class="k-revision-list__menu-item"
                    @click="closeMenu(); emit('preview', child.id)"
                  >
                    <Eye :size="13" aria-hidden="true" />
                    <span>Preview this version</span>
                  </button>
                  <button
                    v-if="child.canRestore !== false"
                    type="button"
                    role="menuitem"
                    class="k-revision-list__menu-item"
                    @click="closeMenu(); emit('restore', child.id)"
                  >
                    <RotateCcw :size="13" aria-hidden="true" />
                    <span>Restore this version</span>
                  </button>
                </div>
              </div>
            </li>
          </ul>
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
