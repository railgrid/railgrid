<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { ref } from 'vue'
import { ensureRailgridUIStyles } from '../portalkit/styles'

withDefaults(defineProps<{
  ariaLabel?: string
}>(), {
  ariaLabel: 'Editing toolbar',
})

ensureRailgridUIStyles()

const rootRef = ref<HTMLElement | null>(null)

function focusableItems(): HTMLElement[] {
  if (!rootRef.value) return []
  return [...rootRef.value.querySelectorAll<HTMLElement>('button:not(:disabled), [tabindex]:not([tabindex="-1"]):not(:disabled), input:not(:disabled), select:not(:disabled)')]
}

function handleKeydown(event: KeyboardEvent): void {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  const target = event.target as HTMLElement | null
  if (target && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA')) return
  const items = focusableItems()
  if (!items.length) return
  const currentIndex = target ? items.indexOf(target) : -1
  if (event.key === 'Home') {
    event.preventDefault()
    items[0]?.focus()
    return
  }
  if (event.key === 'End') {
    event.preventDefault()
    items[items.length - 1]?.focus()
    return
  }
  const delta = event.key === 'ArrowRight' ? 1 : -1
  const nextIndex = currentIndex < 0 ? 0 : (currentIndex + delta + items.length) % items.length
  event.preventDefault()
  items[nextIndex]?.focus()
}
</script>

<template>
  <div ref="rootRef" class="k-editor-toolbar" role="toolbar" :aria-label="ariaLabel" @keydown="handleKeydown">
    <slot />
  </div>
</template>
