<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { ref, type Component } from 'vue'
import { ensureRailgridUIStyles } from '../portalkit/styles'

export interface SegmentedOption {
  value: string
  label: string
  icon?: Component
  disabled?: boolean
}

const props = defineProps<{
  modelValue: string
  options: readonly SegmentedOption[]
  ariaLabel: string
}>()

const emit = defineEmits<{
  'update:modelValue': [value: string]
}>()

ensureRailgridUIStyles()

const rootRef = ref<HTMLElement | null>(null)

function select(option: SegmentedOption): void {
  if (option.disabled || option.value === props.modelValue) return
  emit('update:modelValue', option.value)
}

function handleKeydown(event: KeyboardEvent, index: number): void {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  const enabled = props.options.map((opt, idx) => ({ opt, idx })).filter(item => !item.opt.disabled)
  if (!enabled.length) return
  event.preventDefault()
  let targetIdx = enabled[0].idx
  if (event.key === 'End') targetIdx = enabled[enabled.length - 1].idx
  else if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') {
    const pos = enabled.findIndex(item => item.idx === index)
    const delta = event.key === 'ArrowRight' ? 1 : -1
    const nextPos = pos < 0 ? 0 : (pos + delta + enabled.length) % enabled.length
    targetIdx = enabled[nextPos].idx
  }
  const chosen = props.options[targetIdx]
  if (chosen) {
    emit('update:modelValue', chosen.value)
    const buttons = rootRef.value?.querySelectorAll<HTMLButtonElement>('[role="radio"]')
    buttons?.[targetIdx]?.focus()
  }
}
</script>

<template>
  <div ref="rootRef" class="k-segmented" role="radiogroup" :aria-label="ariaLabel">
    <button
      v-for="(option, index) in options"
      :key="option.value"
      type="button"
      class="k-segmented__btn"
      :class="{ 'is-active': modelValue === option.value }"
      role="radio"
      :aria-checked="modelValue === option.value"
      :disabled="option.disabled"
      :tabindex="modelValue === option.value ? 0 : -1"
      @click="select(option)"
      @keydown="handleKeydown($event, index)"
    >
      <component :is="option.icon" v-if="option.icon" :size="14" aria-hidden="true" />
      <span>{{ option.label }}</span>
    </button>
  </div>
</template>
