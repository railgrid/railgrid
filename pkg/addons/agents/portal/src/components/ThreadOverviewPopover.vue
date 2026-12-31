<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { AppWindow, SquareMenu } from 'lucide-vue-next'
import type { ProjectSummary } from '../projectsApi'
import type { TrackedPullRequest } from '../types'
import ThreadPullRequestsSection from './ThreadPullRequestsSection.vue'

const props = defineProps<{
  pullRequests: readonly TrackedPullRequest[]
  projects?: ReadonlyArray<{ name: string; project?: ProjectSummary }>
  canDismissPullRequests?: boolean
  threadTitle?: string
  sessionKey?: string
}>()

const emit = defineEmits<{
  'dismiss-pull-request': [pr: TrackedPullRequest]
  'select-project': [projectName: string]
}>()

const open = ref(false)
const rootRef = ref<HTMLElement | null>(null)
const toggleRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const panelStyle = ref<Record<string, string>>({})

function updatePanelPosition(): void {
  const trigger = toggleRef.value
  if (!trigger || typeof window === 'undefined') return
  const rect = trigger.getBoundingClientRect()
  const margin = 12
  const width = Math.min(304, Math.max(200, window.innerWidth - margin * 2))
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

function onDocPointerDown(event: PointerEvent): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (rootRef.value?.contains(target) || panelRef.value?.contains(target))) return
  close()
}

function onDocKeydown(event: KeyboardEvent): void {
  if (!open.value) return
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

watch(() => props.sessionKey, () => {
  close()
})

onMounted(() => {
  document.addEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.addEventListener('keydown', onDocKeydown, { capture: true })
  window.addEventListener('blur', onWindowBlur)
  window.addEventListener('resize', onViewportChange)
  window.addEventListener('scroll', onViewportChange, { capture: true })
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.removeEventListener('keydown', onDocKeydown, { capture: true })
  window.removeEventListener('blur', onWindowBlur)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('scroll', onViewportChange, { capture: true })
})
</script>

<template>
  <div ref="rootRef" class="agents-overview-wrap" data-affinity-control data-thread-overview>
    <button
      ref="toggleRef"
      type="button"
      class="agents-overview-toggle"
      :aria-expanded="open ? 'true' : 'false'"
      aria-haspopup="dialog"
      :title="threadTitle ? `Thread overview: ${threadTitle}` : 'Thread overview'"
      aria-label="Toggle Thread Overview"
      @click="toggle"
    >
      <SquareMenu :size="15" :stroke-width="1.75" aria-hidden="true" />
    </button>

    <Teleport to="body">
      <Transition name="agents-overview-pop">
        <div
          v-if="open"
          ref="panelRef"
          class="agents-overview-panel"
          :style="panelStyle"
          role="dialog"
          aria-label="Thread overview"
        >
          <div class="agents-overview-panel__head">
            <div class="agents-overview-panel__eyebrow">
              <span>Overview</span>
            </div>
          </div>

          <ThreadPullRequestsSection
            v-if="pullRequests.length"
            :pull-requests="pullRequests"
            :can-dismiss="canDismissPullRequests"
            @select="close"
            @dismiss="emit('dismiss-pull-request', $event)"
          />

          <div v-if="projects?.length" class="agents-overview-panel__section">
            <div class="agents-overview-panel__section-label">Projects in this thread</div>
            <button
              v-for="item in projects"
              :key="item.name"
              type="button"
              class="agents-overview-panel__row"
              @click="close(); emit('select-project', item.name)"
            >
              <AppWindow :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-overview-panel__row-label">{{ item.project?.displayName?.trim() || item.name }}</span>
            </button>
          </div>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
