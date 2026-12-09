<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { Loader2, UsersRound } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import { useAnchoredPopover } from './useAnchoredPopover'

export interface PresenceViewer {
  id: string
  name: string
  initials?: string
  isSelf?: boolean
  location?: string
}

export type PresenceState = 'ready' | 'connecting' | 'unavailable'

const props = withDefaults(defineProps<{
  viewers: readonly PresenceViewer[]
  state?: PresenceState
  maxVisible?: number
  label?: string
  compact?: boolean
}>(), {
  state: 'ready',
  maxVisible: 3,
  label: 'Active viewers',
  compact: false,
})

ensureRailgridUIStyles()

const popoverId = `k-presence-pop-${useId()}`
const rootRef = ref<HTMLElement | null>(null)
const { open, triggerRef, panelRef, panelStyle, toggle, close } = useAnchoredPopover({
  width: 248,
  gap: 6,
  align: 'end',
})

const visibleViewers = computed(() => props.viewers.slice(0, props.maxVisible))
const overflowCount = computed(() => Math.max(0, props.viewers.length - props.maxVisible))

function viewerInitials(viewer: PresenceViewer): string {
  if (viewer.initials?.trim()) return viewer.initials.trim().slice(0, 2).toUpperCase()
  const parts = viewer.name.trim().split(/\s+/).filter(Boolean)
  if (!parts.length) return '?'
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase()
  return `${parts[0][0]}${parts[parts.length - 1][0]}`.toUpperCase()
}

const triggerText = computed(() => {
  if (props.state === 'connecting') return 'Checking'
  if (props.state === 'unavailable') return 'Presence unavailable'
  return props.viewers.length > 1 ? `Viewing (${props.viewers.length})` : 'Viewing now'
})

function onOutsidePointer(event: PointerEvent): void {
  const target = event.target as Node | null
  if (!open.value || !target) return
  if (rootRef.value?.contains(target) || panelRef.value?.contains(target)) return
  close()
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && open.value) {
    event.preventDefault()
    close()
    triggerRef.value?.focus()
  }
}

onMounted(() => {
  document.addEventListener('pointerdown', onOutsidePointer, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onOutsidePointer, true)
})
</script>

<template>
  <div ref="rootRef" class="k-presence" @keydown="onKeydown">
    <button
      ref="triggerRef"
      type="button"
      class="k-presence__trigger"
      :aria-label="label"
      :aria-expanded="open"
      :aria-controls="popoverId"
      aria-haspopup="dialog"
      @click="toggle"
    >
      <Loader2 v-if="state === 'connecting'" class="k-spin" :size="14" aria-hidden="true" />
      <span v-else-if="viewers.length" class="k-presence__avatars" aria-hidden="true">
        <span
          v-for="viewer in visibleViewers"
          :key="viewer.id"
          class="k-presence__avatar"
          :class="{ 'k-presence__avatar--self': viewer.isSelf }"
        >
          {{ viewerInitials(viewer) }}
        </span>
        <span v-if="overflowCount > 0" class="k-presence__overflow">+{{ overflowCount }}</span>
      </span>
      <UsersRound v-else :size="14" aria-hidden="true" />
      <span v-if="!compact">{{ triggerText }}</span>
    </button>

    <Teleport to="body">
      <div
        v-if="open"
        :id="popoverId"
        ref="panelRef"
        class="k-popover k-presence__popover"
        :style="panelStyle"
        role="dialog"
        :aria-label="label"
      >
        <p v-if="state === 'connecting'" class="k-presence__meta">Checking who is currently viewing…</p>
        <p v-else-if="state === 'unavailable'" class="k-presence__meta">Live viewer presence is currently unavailable.</p>
        <p v-else-if="!viewers.length" class="k-presence__meta">Only you are viewing right now.</p>
        <ul v-else class="k-presence__list">
          <li v-for="viewer in viewers" :key="viewer.id" class="k-presence__row">
            <span>{{ viewer.name }}</span>
            <span v-if="viewer.isSelf && viewer.name.trim().toLowerCase() !== 'you'" class="k-badge k-badge--label">You</span>
            <span v-else-if="viewer.location" class="k-presence__meta">{{ viewer.location }}</span>
          </li>
        </ul>
      </div>
    </Teleport>
  </div>
</template>
