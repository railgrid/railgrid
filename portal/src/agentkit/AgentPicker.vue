<script setup lang="ts">
// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, nextTick, onScopeDispose, ref, useId, watch } from 'vue'
import { Bot, Check, ChevronDown, Loader2, Search } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import { useAnchoredPopover, usePopupHosting } from '../portalkit/useAnchoredPopover'
import type { WorkspaceAgentInfo } from './thread'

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

const listboxId = useId()
const query = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const popover = useAnchoredPopover({ width: 280, gap: 6, align: props.align })
const { triggerRef, panelRef, panelStyle } = popover
const popupHosting = usePopupHosting(triggerRef)

const selectedAgent = computed(() => props.agents.find((item) => item.name === props.modelValue))
const displayLabel = computed(() => selectedAgent.value?.displayName || props.modelValue || props.placeholder)
const showSearch = computed(() => props.agents.length > 5)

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

function togglePopover(): void {
  if (props.disabled) return
  popover.toggle()
}

function selectAgent(name: string): void {
  if (name !== props.modelValue) {
    emit('update:modelValue', name)
  }
  popover.close({ restoreFocus: true })
}

let cleanupListeners: (() => void) | null = null

function detachListeners(): void {
  cleanupListeners?.()
  cleanupListeners = null
}

watch(
  popover.open,
  (isOpen) => {
    detachListeners()
    if (!isOpen) {
      query.value = ''
      return
    }
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null
      if (!target) return
      if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
      popover.close({ restoreFocus: false })
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        popover.close({ restoreFocus: true })
      }
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeyDown, true)
    cleanupListeners = () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('keydown', onKeyDown, true)
    }
    if (showSearch.value) {
      void nextTick(() => searchInputRef.value?.focus())
    }
  },
  { flush: 'post' },
)

onScopeDispose(() => {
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
      aria-haspopup="listbox"
      :aria-expanded="popover.open.value"
      :aria-controls="popover.open.value ? listboxId : undefined"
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
        :id="listboxId"
        ref="panelRef"
        class="k-ai-picker-popover"
        :style="panelStyle"
        role="listbox"
        :aria-label="label"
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

        <div class="k-ai-picker-popover__list">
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
