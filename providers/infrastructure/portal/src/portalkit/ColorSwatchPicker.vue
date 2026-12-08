<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { Ban } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'

export interface ContentSwatch {
  id: string
  label: string
  cssVar?: string
}

const DEFAULT_TEXT_SWATCHES: readonly ContentSwatch[] = [
  { id: 'default', label: 'Default', cssVar: '--color-content-default-text' },
  { id: 'gray', label: 'Gray', cssVar: '--color-content-gray-text' },
  { id: 'brown', label: 'Brown', cssVar: '--color-content-brown-text' },
  { id: 'orange', label: 'Orange', cssVar: '--color-content-orange-text' },
  { id: 'yellow', label: 'Yellow', cssVar: '--color-content-yellow-text' },
  { id: 'green', label: 'Green', cssVar: '--color-content-green-text' },
  { id: 'blue', label: 'Blue', cssVar: '--color-content-blue-text' },
  { id: 'purple', label: 'Purple', cssVar: '--color-content-purple-text' },
  { id: 'pink', label: 'Pink', cssVar: '--color-content-pink-text' },
  { id: 'red', label: 'Red', cssVar: '--color-content-red-text' },
]

const DEFAULT_BG_SWATCHES: readonly ContentSwatch[] = [
  { id: 'default', label: 'Default' },
  { id: 'gray', label: 'Gray', cssVar: '--color-content-gray-bg' },
  { id: 'brown', label: 'Brown', cssVar: '--color-content-brown-bg' },
  { id: 'orange', label: 'Orange', cssVar: '--color-content-orange-bg' },
  { id: 'yellow', label: 'Yellow', cssVar: '--color-content-yellow-bg' },
  { id: 'green', label: 'Green', cssVar: '--color-content-green-bg' },
  { id: 'blue', label: 'Blue', cssVar: '--color-content-blue-bg' },
  { id: 'purple', label: 'Purple', cssVar: '--color-content-purple-bg' },
  { id: 'pink', label: 'Pink', cssVar: '--color-content-pink-bg' },
  { id: 'red', label: 'Red', cssVar: '--color-content-red-bg' },
]

const props = withDefaults(defineProps<{
  modelValue: string
  swatches?: readonly ContentSwatch[]
  mode?: 'text' | 'bg'
  ariaLabel?: string
  columns?: number
}>(), {
  mode: 'text',
  ariaLabel: 'Color swatches',
  columns: 5,
})

const emit = defineEmits<{
  'update:modelValue': [id: string]
}>()

ensureRailgridUIStyles()

const gridRef = ref<HTMLElement | null>(null)
const items = computed(() => props.swatches?.length
  ? props.swatches
  : (props.mode === 'bg' ? DEFAULT_BG_SWATCHES : DEFAULT_TEXT_SWATCHES))

function swatchStyle(swatch: ContentSwatch): Record<string, string> | undefined {
  if (!swatch.cssVar) return undefined
  if (props.mode === 'text') return { color: `var(${swatch.cssVar})` }
  return { backgroundColor: `var(${swatch.cssVar})` }
}

function handleKeydown(event: KeyboardEvent, index: number): void {
  const cols = Math.max(1, props.columns)
  let next = -1
  if (event.key === 'ArrowRight') next = (index + 1) % items.value.length
  else if (event.key === 'ArrowLeft') next = (index - 1 + items.value.length) % items.value.length
  else if (event.key === 'ArrowDown') next = Math.min(items.value.length - 1, index + cols)
  else if (event.key === 'ArrowUp') next = Math.max(0, index - cols)
  else if (event.key === 'Home') next = 0
  else if (event.key === 'End') next = items.value.length - 1
  if (next < 0) return
  event.preventDefault()
  const buttons = gridRef.value?.querySelectorAll<HTMLButtonElement>('[role="radio"]')
  buttons?.[next]?.focus()
}
</script>

<template>
  <div ref="gridRef" class="k-swatch-grid" role="radiogroup" :aria-label="ariaLabel">
    <button
      v-for="(swatch, index) in items"
      :key="swatch.id"
      type="button"
      class="k-swatch"
      :class="{ 'k-swatch--active': modelValue === swatch.id }"
      :style="swatchStyle(swatch)"
      role="radio"
      :aria-checked="modelValue === swatch.id"
      :aria-label="swatch.label"
      :title="swatch.label"
      :tabindex="modelValue === swatch.id || (!modelValue && index === 0) ? 0 : -1"
      @click="emit('update:modelValue', swatch.id)"
      @keydown="handleKeydown($event, index)"
    >
      {{ mode === 'text' ? 'A' : '' }}
      <Ban v-if="mode === 'bg' && swatch.id === 'default'" :size="12" aria-hidden="true" />
    </button>
  </div>
</template>
