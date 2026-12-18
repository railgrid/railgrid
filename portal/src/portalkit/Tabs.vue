<!--
  Tabs owns presentation and selection notification only. It deliberately does
  not know about routes: callers map `select` to their own navigation state.
-->
<script setup lang="ts">
import type { Component } from 'vue'
import { computed, useId } from 'vue'

export interface PortalTabItem {
  id: string
  label: string
  icon?: Component
  count?: number | string
  countTone?: 'default' | 'attention'
  controls?: string
  active?: boolean
  disabled?: boolean
  href?: string
}

const props = withDefaults(defineProps<{
  tabs: readonly PortalTabItem[]
  /** Optional active id for callers that keep selection outside tab objects. */
  active?: string
  modelValue?: string
  ariaLabel?: string
  variant?: 'primary' | 'secondary'
  mode?: 'navigation' | 'tablist'
}>(), {
  active: undefined,
  modelValue: undefined,
  ariaLabel: undefined,
  variant: 'primary',
  mode: 'navigation',
})

const emit = defineEmits<{
  select: [id: string]
  'update:modelValue': [id: string]
}>()

const instanceID = useId()
const isTablist = computed(() => props.mode === 'tablist')

function isActive(tab: PortalTabItem): boolean {
  if (tab.active !== undefined) return tab.active
  if (props.modelValue !== undefined) return props.modelValue === tab.id
  return props.active === tab.id
}

function emitSelection(id: string): void {
  emit('select', id)
  emit('update:modelValue', id)
}

function select(tab: PortalTabItem, event: MouseEvent): void {
  if (tab.disabled) return
  if (tab.href && !isTablist.value) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
  }
  emitSelection(tab.id)
}

function onKeydown(index: number, event: KeyboardEvent): void {
  if (!isTablist.value) return
  if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
  const enabledIndices = props.tabs
    .map((tab, idx) => (!tab.disabled ? idx : -1))
    .filter((idx) => idx >= 0)
  if (!enabledIndices.length) return

  let nextIdx = -1
  if (event.key === 'ArrowRight') {
    const pos = enabledIndices.indexOf(index)
    nextIdx = enabledIndices[(pos + 1) % enabledIndices.length]
  } else if (event.key === 'ArrowLeft') {
    const pos = enabledIndices.indexOf(index)
    nextIdx = enabledIndices[(pos - 1 + enabledIndices.length) % enabledIndices.length]
  } else if (event.key === 'Home') {
    nextIdx = enabledIndices[0]
  } else if (event.key === 'End') {
    nextIdx = enabledIndices[enabledIndices.length - 1]
  }
  if (nextIdx < 0) return

  event.preventDefault()
  const targetTab = props.tabs[nextIdx]
  if (!targetTab) return
  emitSelection(targetTab.id)
  if (typeof document !== 'undefined') {
    const el = document.getElementById(`${instanceID}-tab-${targetTab.id}`)
    el?.focus()
  }
}

const rovingTabIndex = computed(() => {
  const activeIdx = props.tabs.findIndex((tab) => !tab.disabled && isActive(tab))
  if (activeIdx >= 0) return activeIdx
  return props.tabs.findIndex((tab) => !tab.disabled)
})
</script>

<template>
  <component
    :is="isTablist ? 'div' : 'nav'"
    class="k-tabs"
    :class="{ 'k-tabs--secondary': variant === 'secondary' }"
    :role="isTablist ? 'tablist' : undefined"
    :aria-label="ariaLabel || (isTablist ? 'Tabs' : 'Sections')"
  >
    <component
      v-for="(tab, index) in tabs"
      :is="!isTablist && tab.href && !tab.disabled ? 'a' : 'button'"
      :id="`${instanceID}-tab-${tab.id}`"
      :key="tab.id"
      class="k-tab"
      :class="{ 'k-tab--active': isActive(tab) }"
      :type="isTablist || !tab.href || tab.disabled ? 'button' : undefined"
      :href="!isTablist && !tab.disabled ? tab.href : undefined"
      :data-k-tab-id="tab.id"
      :role="isTablist ? 'tab' : undefined"
      :aria-current="!isTablist && isActive(tab) ? 'page' : undefined"
      :aria-selected="isTablist ? (isActive(tab) ? 'true' : 'false') : undefined"
      :aria-controls="isTablist ? tab.controls : undefined"
      :tabindex="isTablist ? (index === rovingTabIndex ? 0 : -1) : undefined"
      :disabled="tab.disabled || undefined"
      @click="select(tab, $event)"
      @keydown="onKeydown(index, $event)"
    >
      <span v-if="$slots.icon || tab.icon" class="k-tab__icon">
        <slot name="icon" :tab="tab">
          <component :is="tab.icon" aria-hidden="true" />
        </slot>
      </span>
      <span class="k-tab__label">{{ tab.label }}</span>
      <slot name="badge" :tab="tab" :active="isActive(tab)">
        <span
          v-if="tab.count !== undefined"
          class="k-tab__count"
          :class="{ 'k-tab__count--attention': tab.countTone === 'attention' }"
        >{{ tab.count }}</span>
      </slot>
    </component>
  </component>
</template>
