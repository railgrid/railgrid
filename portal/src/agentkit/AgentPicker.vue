<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, nextTick, onScopeDispose, ref, useId, watch } from 'vue'
import { Bot, Check, ChevronDown, Loader2, Search } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import type { WorkspaceAgentInfo } from './thread'
import { useAnchoredPopover, usePopupHosting } from '../portalkit/useAnchoredPopover'

const props = withDefaults(defineProps<{
  agents: readonly WorkspaceAgentInfo[]
  modelValue: string
  loading?: boolean
  disabled?: boolean
  label?: string
  placeholder?: string
  align?: 'start' | 'end'
}>(), {
  loading: false,
  disabled: false,
  label: 'Agent',
  placeholder: 'Select agent',
  align: 'start',
})

const emit = defineEmits<{
  'update:modelValue': [name: string]
}>()

ensureAgentUIStyles()

const dialogId = useId()
const query = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const popover = useAnchoredPopover({ width: 280, gap: 6, align: () => props.align })
const { triggerRef, panelRef, panelStyle } = popover
const popupHosting = usePopupHosting(triggerRef)

const selectedAgent = computed(() => props.agents.find((item) => item.name === props.modelValue))
const displayLabel = computed(() => selectedAgent.value?.displayName || props.modelValue || props.placeholder)
const showSearch = computed(() => props.agents.length > 5)
let openSerial = 0

const filteredAgents = computed(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return props.agents
  return props.agents.filter(
    (item) =>
      item.displayName.toLowerCase().includes(q)
      || item.name.toLowerCase().includes(q)
      || item.description.toLowerCase().includes(q),
  )
})

function focusInitialOption(): void {
  if (showSearch.value && searchInputRef.value) {
    searchInputRef.value.focus()
    return
  }
  const panel = panelRef.value
  if (!panel) return
  const selected = panel.querySelector<HTMLElement>('button[role="option"][aria-selected="true"]')
  const first = panel.querySelector<HTMLElement>('button[role="option"]:not(:disabled)')
  ;(selected ?? first ?? panel).focus()
}

async function openPopover(): Promise<void> {
  if (props.disabled) return
  const serial = ++openSerial
  popupHosting.reset()
  popover.open.value = true
  await nextTick()
  if (serial !== openSerial || !popover.open.value) return
  if (!popupHosting.promote(panelRef.value)) {
    await nextTick()
  }
  if (serial !== openSerial || !popover.open.value) return
  popover.updatePosition()
  focusInitialOption()
}

function togglePopover(): void {
  if (props.disabled) return
  if (popover.open.value) {
    popover.close({ restoreFocus: true })
    return
  }
  void openPopover()
}

function selectAgent(name: string): void {
  if (props.disabled) return
  if (name !== props.modelValue) {
    emit('update:modelValue', name)
  }
  popover.close({ restoreFocus: true })
}

function onPanelKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  const panel = panelRef.value
  if (!panel) return
  const rootNode = panel.getRootNode()
  const active = rootNode instanceof ShadowRoot ? rootNode.activeElement : document.activeElement

  if (event.key === 'Tab') {
    const focusables = Array.from(
      panel.querySelectorAll<HTMLElement>('input:not(:disabled), button:not(:disabled), [tabindex]:not([tabindex="-1"])'),
    )
    if (
      !focusables.length
      || active === panel
      || active === (event.shiftKey ? focusables[0] : focusables[focusables.length - 1])
    ) {
      popover.close({ restoreFocus: false })
      triggerRef.value?.focus()
      if (event.shiftKey) {
        event.preventDefault()
      }
    }
    return
  }

  const options = Array.from(panel.querySelectorAll<HTMLElement>('button[role="option"]:not(:disabled)'))
  if (!options.length) return
  const inSearch = active === searchInputRef.value
  const currentIdx = options.indexOf(active as HTMLElement)

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    const nextIdx = inSearch || currentIdx < 0 ? 0 : (currentIdx + 1) % options.length
    options[nextIdx]?.focus()
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    const nextIdx = currentIdx <= 0 ? options.length - 1 : currentIdx - 1
    options[nextIdx]?.focus()
  } else if (!inSearch && event.key === 'Home') {
    event.preventDefault()
    options[0]?.focus()
  } else if (!inSearch && event.key === 'End') {
    event.preventDefault()
    options[options.length - 1]?.focus()
  }
}

let cleanupListeners: (() => void) | null = null

function detachListeners(): void {
  cleanupListeners?.()
  cleanupListeners = null
}

watch(
  () => props.disabled,
  (disabled) => {
    if (disabled && popover.open.value) {
      popover.close({ restoreFocus: false })
    }
  },
)

watch(
  popover.open,
  (isOpen) => {
    detachListeners()
    if (!isOpen) {
      openSerial++
      query.value = ''
      return
    }
    const onPointerDown = (event: PointerEvent) => {
      const path = typeof event.composedPath === 'function' ? event.composedPath() : []
      if (path.some((node) => node === triggerRef.value || node === panelRef.value)) return
      const target = event.target as Node | null
      if (target && (triggerRef.value?.contains(target) || panelRef.value?.contains(target))) return
      popover.close({ restoreFocus: false })
    }
    const onFocusIn = (event: FocusEvent) => {
      const path = typeof event.composedPath === 'function' ? event.composedPath() : []
      if (path.some((node) => node === triggerRef.value || node === panelRef.value)) return
      const target = event.target as Node | null
      if (!target) return
      if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
      popover.close({ restoreFocus: false })
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing || event.keyCode === 229) return
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        popover.close({ restoreFocus: true })
      }
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('focusin', onFocusIn, true)
    document.addEventListener('keydown', onKeyDown, true)
    cleanupListeners = () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('focusin', onFocusIn, true)
      document.removeEventListener('keydown', onKeyDown, true)
    }
  },
  { flush: 'post' },
)

onScopeDispose(() => {
  openSerial++
  detachListeners()
})
</script>

<template>
  <div class="k-ai-agent-picker">
    <button
      ref="triggerRef"
      type="button"
      class="k-ai-picker-trigger"
      :disabled="disabled"
      aria-haspopup="dialog"
      :aria-expanded="popover.open.value"
      :aria-controls="popover.open.value ? dialogId : undefined"
      :aria-label="label"
      @click="togglePopover"
    >
      <Loader2 v-if="loading && agents.length === 0" :size="14" class="k-ai-picker-trigger__icon k-ai-picker-trigger__icon--spin" aria-hidden="true" />
      <Bot v-else :size="14" class="k-ai-picker-trigger__icon" aria-hidden="true" />
      <span class="k-ai-picker-trigger__label">{{ displayLabel }}</span>
      <span
        v-if="selectedAgent && selectedAgent.ready === false"
        class="k-ai-agent-picker__dot is-pending"
        title="Agent is not Ready"
      />
      <ChevronDown :size="14" class="k-ai-picker-trigger__caret" aria-hidden="true" />
    </button>

    <Teleport :to="popupHosting.host.value">
      <div
        v-if="popover.open.value"
        :id="dialogId"
        ref="panelRef"
        class="k-ai-picker-popover k-ai-picker-popover--agent"
        :popover="popupHosting.modalPopover.value ? 'manual' : undefined"
        :style="[popupHosting.modalPopover.value ? { inset: 'auto', margin: '0' } : {}, panelStyle]"
        role="dialog"
        tabindex="-1"
        :aria-label="label"
        @keydown="onPanelKeydown"
      >
        <div v-if="showSearch" class="k-ai-picker-popover__search">
          <Search :size="13" class="k-ai-picker-popover__search-icon" aria-hidden="true" />
          <input
            ref="searchInputRef"
            v-model="query"
            type="search"
            class="k-ai-picker-popover__search-input"
            placeholder="Filter agents..."
            aria-label="Filter agents"
          />
        </div>

        <div class="k-ai-picker-popover__list" role="listbox" :aria-label="label">
          <div v-if="loading && agents.length === 0" class="k-ai-picker-popover__empty">
            Loading workspace agents…
          </div>
          <div v-else-if="filteredAgents.length === 0" class="k-ai-picker-popover__empty">
            {{ agents.length === 0 ? 'No workspace agents available.' : 'No matching agents.' }}
          </div>
          <button
            v-for="agent in filteredAgents"
            :key="agent.name"
            type="button"
            role="option"
            class="k-ai-picker-popover__option"
            :class="{ 'is-selected': agent.name === modelValue }"
            :aria-selected="agent.name === modelValue"
            @click="selectAgent(agent.name)"
          >
            <div class="k-ai-picker-popover__option-main">
              <div class="k-ai-picker-popover__option-title">
                <span>{{ agent.displayName }}</span>
                <span v-if="agent.ready === false" class="k-ai-agent-picker__badge">Not ready</span>
              </div>
              <p v-if="agent.description" class="k-ai-picker-popover__option-desc">{{ agent.description }}</p>
            </div>
            <Check v-if="agent.name === modelValue" :size="14" class="k-ai-picker-popover__check" aria-hidden="true" />
          </button>
        </div>
      </div>
    </Teleport>
  </div>
</template>
