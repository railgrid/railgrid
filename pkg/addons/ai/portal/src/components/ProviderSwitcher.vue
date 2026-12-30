<!-- Accessible Railgrid .k-menu popover switcher for saved model providers on
     the Add models workbench (replaces the native <select> overlay). -->
<script setup lang="ts">
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import { useAnchoredPopover, usePopupHosting } from '@portal/portalkit/useAnchoredPopover'
import { Check, ChevronDown, Server } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { presetFor } from '../conn-defs'
import { brandForPreset, providerReadinessLabel } from '../model-picker'
import type { ModelProvider } from '../types'

const props = withDefaults(defineProps<{
  modelValue: string
  connections: readonly ModelProvider[]
  disabled?: boolean
}>(), {
  disabled: false,
})

const emit = defineEmits<{
  'update:modelValue': [name: string]
}>()

const instanceID = useId()
const labelID = `ai-provider-switcher-label-${instanceID}`
const valueID = `ai-provider-switcher-value-${instanceID}`
const listboxID = `ai-provider-switcher-listbox-${instanceID}`
const optionID = (index: number) => `${listboxID}-option-${index}`

const { open, triggerRef, panelRef, panelStyle, close, toggle } = useAnchoredPopover({
  width: 260,
  gap: 6,
  align: 'start',
})
const { host: popupHost, modalPopover, reset: resetPopupHost, promote: promotePopup } = usePopupHosting(triggerRef)

const activeIndex = ref(-1)
const active = computed(() => props.connections.find(c => c.name === props.modelValue))
const activeDescendant = computed(() => open.value && activeIndex.value >= 0 ? optionID(activeIndex.value) : undefined)

const statusLabel = (conn: ModelProvider) => providerReadinessLabel(conn.ready)

function setInitialActive() {
  const idx = props.connections.findIndex(c => c.name === props.modelValue)
  activeIndex.value = idx >= 0 ? idx : props.connections.length ? 0 : -1
}

function openMenu() {
  if (props.disabled || !props.connections.length) return
  setInitialActive()
  if (!open.value) {
    resetPopupHost()
    toggle()
    void nextTick(() => {
      promotePopup(panelRef.value)
    })
  }
}

function closeMenu(restoreFocus = false) {
  if (!open.value) return
  close({ restoreFocus })
  activeIndex.value = -1
}

function onTriggerClick() {
  if (props.disabled) return
  if (open.value) closeMenu()
  else openMenu()
}

function selectConnection(name: string) {
  if (props.disabled) return
  emit('update:modelValue', name)
  closeMenu(true)
}

function scrollActive() {
  if (activeIndex.value < 0 || typeof document === 'undefined') return
  void nextTick(() => {
    document.getElementById(optionID(activeIndex.value))?.scrollIntoView?.({ block: 'nearest' })
  })
}

function moveActive(delta: 1 | -1) {
  const count = props.connections.length
  if (!count) return
  const base = activeIndex.value < 0 ? 0 : activeIndex.value
  activeIndex.value = (base + delta + count) % count
  scrollActive()
}

function onKeydown(event: KeyboardEvent) {
  if (event.isComposing || event.keyCode === 229) return
  if (event.key === 'Tab') {
    if (open.value) closeMenu()
    return
  }
  if (event.key === 'Escape') {
    if (!open.value) return
    event.preventDefault()
    event.stopPropagation()
    closeMenu(true)
    return
  }
  if (!open.value) {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp' || event.key === 'Enter' || event.key === ' ') {
      event.preventDefault()
      openMenu()
    }
    return
  }
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveActive(1)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveActive(-1)
  } else if (event.key === 'Home') {
    event.preventDefault()
    activeIndex.value = props.connections.length ? 0 : -1
    scrollActive()
  } else if (event.key === 'End') {
    event.preventDefault()
    activeIndex.value = props.connections.length - 1
    scrollActive()
  } else if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    const target = props.connections[activeIndex.value]
    if (target) selectConnection(target.name)
  }
}

function onPointerDown(event: PointerEvent) {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (triggerRef.value?.contains(target) || panelRef.value?.contains(target))) return
  closeMenu()
}

function onFocusIn(event: FocusEvent) {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (triggerRef.value?.contains(target) || panelRef.value?.contains(target))) return
  closeMenu()
}

watch(() => props.disabled, disabled => {
  if (disabled && open.value) closeMenu()
})

watch(() => props.modelValue, () => {
  if (open.value) setInitialActive()
})

onMounted(() => {
  if (typeof document === 'undefined') return
  document.addEventListener('pointerdown', onPointerDown, true)
  document.addEventListener('focusin', onFocusIn)
})

onBeforeUnmount(() => {
  if (typeof document === 'undefined') return
  document.removeEventListener('pointerdown', onPointerDown, true)
  document.removeEventListener('focusin', onFocusIn)
})
</script>

<template>
  <button
    ref="triggerRef"
    type="button"
    class="ai-provider-switcher ai-provider-switcher--btn"
    :class="{ 'is-open': open }"
    role="combobox"
    :aria-labelledby="`${labelID} ${valueID}`"
    :aria-controls="listboxID"
    :aria-expanded="open ? 'true' : 'false'"
    aria-haspopup="listbox"
    :aria-activedescendant="activeDescendant"
    :disabled="disabled"
    @click="onTriggerClick"
    @keydown="onKeydown"
  >
    <span :id="labelID" class="k-sr-only">Provider connection</span>
    <AIProviderBrandIcon v-if="active && brandForPreset(presetFor(active).id)" :brand="brandForPreset(presetFor(active).id)" :size="14" />
    <Server v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
    <span :id="valueID" class="ai-provider-switcher__name">{{ active?.name || 'Select provider' }}</span>
    <ChevronDown class="ai-provider-switcher__chevron" :size="13" :stroke-width="2" aria-hidden="true" />
  </button>

  <Teleport v-if="open" :to="popupHost">
    <div
      :id="listboxID"
      ref="panelRef"
      class="k-menu ai-provider-menu"
      :style="panelStyle"
      :popover="modalPopover ? 'manual' : undefined"
      role="listbox"
      aria-label="Saved provider connections"
      @keydown="onKeydown"
    >
      <button
        v-for="(conn, index) in connections"
        :id="optionID(index)"
        :key="conn.name"
        type="button"
        role="option"
        class="k-menu-item ai-provider-menu__item"
        :class="{ 'is-selected': conn.name === modelValue, 'is-active': index === activeIndex }"
        :aria-selected="conn.name === modelValue ? 'true' : 'false'"
        tabindex="-1"
        @mouseenter="activeIndex = index"
        @mousedown.prevent
        @click="selectConnection(conn.name)"
      >
        <AIProviderBrandIcon v-if="brandForPreset(presetFor(conn).id)" :brand="brandForPreset(presetFor(conn).id)" :size="14" />
        <Server v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span class="ai-provider-menu__main">
          <span class="ai-provider-menu__name">{{ conn.name }}</span>
          <span class="ai-provider-menu__sub">{{ presetFor(conn).label }} · {{ statusLabel(conn) }}</span>
        </span>
        <Check v-if="conn.name === modelValue" class="ai-provider-menu__check" :size="14" :stroke-width="2" aria-hidden="true" />
      </button>
    </div>
  </Teleport>
</template>
