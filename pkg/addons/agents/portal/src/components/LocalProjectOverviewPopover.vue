<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { trapTabInContainer } from '@portal/portalkit/focusTrap'
import {
  ArrowUpRight,
  Code2,
  FolderGit2,
  Plus,
  Server,
  SquareMenu,
} from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { TrackedPullRequest } from '../types'
import ThreadPullRequestsSection from './ThreadPullRequestsSection.vue'

const props = defineProps<{
  displayName: string
  edgeName: string
  edgeKind?: string
  mode: 'worktree' | 'direct' | 'external'
  branch?: string
  folders: ReadonlyArray<{ id: string; label: string; branch?: string }>
  pullRequests?: readonly TrackedPullRequest[]
  canDismissPullRequests?: boolean
  canOpenCode?: boolean
  allowNewThread?: boolean
  canManageOnEdge?: boolean
}>()

const emit = defineEmits<{
  'open-code': []
  'new-thread': []
  'manage-edge': [event: MouseEvent]
  'dismiss-pull-request': [pr: TrackedPullRequest]
}>()

const open = ref(false)
const rootRef = ref<HTMLElement | null>(null)
const toggleRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const panelStyle = ref<Record<string, string>>({})

const modeLabel = computed(() => {
  if (props.mode === 'external') return 'External'
  if (props.mode === 'direct') return 'Direct'
  return 'Worktree'
})
const modeTone = computed<'success' | 'warning' | 'muted'>(() => {
  if (props.mode === 'external') return 'muted'
  if (props.mode === 'direct') return 'warning'
  return 'success'
})
const metaLine = computed(() => {
  const parts = [props.edgeName]
  if (props.branch) parts.push(props.branch)
  else if (props.folders.length === 1 && props.folders[0]?.id) parts.push(props.folders[0].id)
  return parts.filter(Boolean).join(' · ')
})

function updatePanelPosition(): void {
  const trigger = toggleRef.value
  if (!trigger || typeof window === 'undefined') return
  const rect = trigger.getBoundingClientRect()
  const margin = 12
  const width = Math.min(props.pullRequests?.length ? 304 : 280, Math.max(200, window.innerWidth - margin * 2))
  const left = Math.max(margin, Math.min(rect.right - width, window.innerWidth - width - margin))
  const panelHeight = panelRef.value?.offsetHeight ?? 0
  const maxTop = panelHeight > 0 ? Math.max(margin, window.innerHeight - panelHeight - margin) : window.innerHeight - margin
  const top = Math.max(margin, Math.min(rect.bottom + 6, maxTop))
  panelStyle.value = {
    position: 'fixed',
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${Math.round(width)}px`,
  }
}

function close(): void {
  open.value = false
}

function toggle(): void {
  open.value = !open.value
}

function onOpenCode(): void {
  close()
  emit('open-code')
}

function onNewThread(): void {
  close()
  emit('new-thread')
}

function onManageEdge(event: MouseEvent): void {
  close()
  emit('manage-edge', event)
}

function onDocPointerDown(event: PointerEvent): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (rootRef.value?.contains(target) || panelRef.value?.contains(target))) return
  close()
}

function onDocKeydown(event: KeyboardEvent): void {
  if (!open.value) return
  if (event.key === 'Tab' && !desktopViewport.value) {
    trapTabInContainer(event, panelRef.value)
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
    toggleRef.value?.focus()
  }
}

function onWindowBlur(): void {
  if (open.value) close()
}

function onViewportChange(): void {
  if (open.value) updatePanelPosition()
}

watch(open, async isOpen => {
  if (!isOpen) return
  updatePanelPosition()
  await nextTick()
  if (open.value) updatePanelPosition()
})

watch(() => `${props.edgeName}:${props.displayName}`, () => {
  close()
})

const desktopViewport = ref(typeof window === 'undefined' || typeof window.matchMedia !== 'function' ? true : window.matchMedia('(min-width: 768px)').matches)
let localOverviewViewportQuery: MediaQueryList | null = null
function onLocalOverviewViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    localOverviewViewportQuery = window.matchMedia('(min-width: 768px)')
    desktopViewport.value = localOverviewViewportQuery.matches
    localOverviewViewportQuery.addEventListener?.('change', onLocalOverviewViewportChange)
  }
  document.addEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.addEventListener('keydown', onDocKeydown, { capture: true })
  window.addEventListener('blur', onWindowBlur)
  window.addEventListener('resize', onViewportChange)
  window.addEventListener('scroll', onViewportChange, { capture: true })
})

onBeforeUnmount(() => {
  localOverviewViewportQuery?.removeEventListener?.('change', onLocalOverviewViewportChange)
  document.removeEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.removeEventListener('keydown', onDocKeydown, { capture: true })
  window.removeEventListener('blur', onWindowBlur)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('scroll', onViewportChange, { capture: true })
})
</script>

<template>
  <div ref="rootRef" class="agents-overview-wrap" data-affinity-control data-local-project-overview>
    <button
      ref="toggleRef"
      type="button"
      class="agents-overview-toggle"
      :aria-expanded="open ? 'true' : 'false'"
      aria-haspopup="dialog"
      :title="`Local project overview: ${displayName}`"
      aria-label="Toggle Local Project Overview"
      @click="toggle"
    >
      <SquareMenu :size="15" :stroke-width="1.75" aria-hidden="true" />
    </button>

    <Teleport to="body">
      <div
        v-if="open && !desktopViewport"
        class="k-ai-mobile-sheet-backdrop"
        aria-hidden="true"
        @click="close"
      />
      <Transition name="agents-overview-pop">
        <div
          v-if="open"
          ref="panelRef"
          class="agents-overview-panel"
          :class="{ 'k-ai-mobile-sheet': !desktopViewport }"
          :style="desktopViewport ? panelStyle : undefined"
          role="dialog"
          :aria-modal="!desktopViewport ? 'true' : undefined"
          aria-label="Local project overview"
        >
          <div class="agents-overview-panel__head">
            <div class="agents-overview-panel__eyebrow">
              <span>Overview</span>
              <StatusBadge :status="modeLabel" :tone="modeTone" />
            </div>
            <div class="agents-overview-panel__title" :title="displayName">{{ displayName }}</div>
            <div v-if="metaLine" class="agents-overview-panel__slug">{{ metaLine }}</div>

            <button
              v-if="canOpenCode !== false"
              type="button"
              class="agents-overview-panel__row agents-overview-panel__row--primary"
              @click="onOpenCode"
            >
              <Code2 :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">Open code &amp; changes</span>
            </button>
          </div>

          <ThreadPullRequestsSection
            v-if="pullRequests?.length"
            :pull-requests="pullRequests"
            :can-dismiss="canDismissPullRequests"
            @select="close"
            @dismiss="emit('dismiss-pull-request', $event)"
          />

          <div v-if="folders.length > 1" class="agents-overview-panel__section">
            <div class="agents-overview-panel__section-label">Folders ({{ folders.length }})</div>
            <div
              v-for="folder in folders"
              :key="folder.id"
              class="agents-overview-panel__row agents-overview-panel__row--static"
            >
              <FolderGit2 :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">{{ folder.label }}</span>
              <span v-if="folder.branch" class="agents-overview-panel__row-trail agents-overview-panel__row-branch mono">{{ folder.branch }}</span>
            </div>
          </div>

          <div v-if="allowNewThread !== false || canManageOnEdge !== false" class="agents-overview-panel__section">
            <button v-if="allowNewThread !== false" type="button" class="agents-overview-panel__row" @click="onNewThread">
              <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">New thread in project</span>
            </button>
            <button v-if="canManageOnEdge !== false" type="button" class="agents-overview-panel__row" @click="onManageEdge">
              <Server :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">Manage on {{ edgeName }}</span>
              <ArrowUpRight :size="13" :stroke-width="1.75" class="agents-overview-panel__row-trail" aria-hidden="true" />
            </button>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
