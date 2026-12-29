<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { trapTabInContainer } from '@portal/portalkit/focusTrap'
import {
  AppWindow,
  ArrowUpRight,
  Check,
  Plus,
  Share2,
  SquareMenu,
  Unlink,
} from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { projectStatusTag, type ProjectSummary } from '../projectsApi'
import type { TrackedPullRequest } from '../types'
import ThreadPullRequestsSection from './ThreadPullRequestsSection.vue'

const props = defineProps<{
  projectName: string
  project?: ProjectSummary
  projects?: ReadonlyArray<{ name: string; project?: ProjectSummary }>
  pullRequests?: readonly TrackedPullRequest[]
  canDismissPullRequests?: boolean
  allowNewThread?: boolean
  canUnlink?: boolean
}>()

const emit = defineEmits<{
  'open-project': []
  'select-project': [projectName: string]
  share: []
  unlink: []
  'new-thread': []
  'dismiss-pull-request': [pr: TrackedPullRequest]
}>()

const open = ref(false)
const rootRef = ref<HTMLElement | null>(null)
const toggleRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const panelStyle = ref<Record<string, string>>({})

const displayTitle = computed(() => props.project?.displayName?.trim() || props.projectName)
const showSlug = computed(() => Boolean(props.project?.displayName?.trim() && props.project.displayName.trim() !== props.projectName))
const projectChoices = computed(() => {
  if (props.projects?.length) return props.projects
  return props.projectName ? [{ name: props.projectName, project: props.project }] : []
})
const hasMultipleProjects = computed(() => projectChoices.value.length > 1)
const statusTag = computed(() => projectStatusTag(props.project ?? {}))
const statusTone = computed<'success' | 'warning' | 'muted'>(() => statusTag.value.tone === 'neutral' ? 'muted' : statusTag.value.tone)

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

function onOpenProject(): void {
  close()
  emit('open-project')
}

function onSelectProject(name: string): void {
  close()
  if (name && name !== props.projectName) {
    emit('select-project', name)
  }
}

function onShare(): void {
  close()
  emit('share')
}

function onNewThread(): void {
  close()
  emit('new-thread')
}

function onUnlink(): void {
  close()
  emit('unlink')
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

watch(() => props.projectName, () => {
  close()
})

const desktopViewport = ref(typeof window === 'undefined' || typeof window.matchMedia !== 'function' ? true : window.matchMedia('(min-width: 768px)').matches)
let overviewViewportQuery: MediaQueryList | null = null
function onOverviewViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    overviewViewportQuery = window.matchMedia('(min-width: 768px)')
    desktopViewport.value = overviewViewportQuery.matches
    overviewViewportQuery.addEventListener?.('change', onOverviewViewportChange)
  }
  document.addEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.addEventListener('keydown', onDocKeydown, { capture: true })
  window.addEventListener('blur', onWindowBlur)
  window.addEventListener('resize', onViewportChange)
  window.addEventListener('scroll', onViewportChange, { capture: true })
})

onBeforeUnmount(() => {
  overviewViewportQuery?.removeEventListener?.('change', onOverviewViewportChange)
  document.removeEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.removeEventListener('keydown', onDocKeydown, { capture: true })
  window.removeEventListener('blur', onWindowBlur)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('scroll', onViewportChange, { capture: true })
})
</script>

<template>
  <div ref="rootRef" class="agents-overview-wrap" data-affinity-control>
    <button
      ref="toggleRef"
      type="button"
      class="agents-overview-toggle"
      :aria-expanded="open ? 'true' : 'false'"
      aria-haspopup="dialog"
      :title="`Project overview: ${displayTitle}`"
      aria-label="Toggle Project Overview"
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
          aria-label="Project overview"
        >
          <div class="agents-overview-panel__head">
            <div class="agents-overview-panel__eyebrow">
              <span>Overview</span>
              <StatusBadge :status="statusTag.label" :tone="statusTone" />
            </div>
            <div class="agents-overview-panel__title" :title="displayTitle">{{ displayTitle }}</div>
            <div v-if="showSlug" class="agents-overview-panel__slug">{{ projectName }}</div>
            <p v-if="project?.description" class="agents-overview-panel__desc">{{ project.description }}</p>

            <button
              type="button"
              class="agents-overview-panel__row agents-overview-panel__row--primary"
              @click="onOpenProject"
            >
              <AppWindow :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">Open full project</span>
              <ArrowUpRight :size="13" :stroke-width="1.75" class="agents-overview-panel__row-trail" aria-hidden="true" />
            </button>
          </div>

          <ThreadPullRequestsSection
            v-if="pullRequests?.length"
            :pull-requests="pullRequests"
            :can-dismiss="canDismissPullRequests"
            @select="close"
            @dismiss="emit('dismiss-pull-request', $event)"
          />

          <div v-if="hasMultipleProjects" class="agents-overview-panel__section">
            <div class="agents-overview-panel__section-label">Projects in this thread</div>
            <button
              v-for="item in projectChoices"
              :key="item.name"
              type="button"
              class="agents-overview-panel__row"
              :class="{ 'is-active': item.name === projectName }"
              @click="onSelectProject(item.name)"
            >
              <AppWindow :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">{{ item.project?.displayName?.trim() || item.name }}</span>
              <Check v-if="item.name === projectName" :size="13" :stroke-width="2" class="agents-overview-panel__row-trail" aria-hidden="true" />
            </button>
          </div>

          <div class="agents-overview-panel__section">
            <button type="button" class="agents-overview-panel__row" @click="onShare">
              <Share2 :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">Share project</span>
            </button>
            <button v-if="allowNewThread" type="button" class="agents-overview-panel__row" @click="onNewThread">
              <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">New thread in project</span>
            </button>
            <button v-if="canUnlink !== false" type="button" class="agents-overview-panel__row agents-overview-panel__row--danger" @click="onUnlink">
              <Unlink :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">Unlink from thread</span>
            </button>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
