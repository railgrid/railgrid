<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { ensureRailgridUIStyles } from '../portalkit/styles'

const props = withDefaults(defineProps<{
  pressed: boolean
  label: string
  disabled?: boolean
  iconOnly?: boolean
}>(), {
  disabled: false,
  iconOnly: false,
})

const emit = defineEmits<{
  toggle: [next: boolean]
  'update:pressed': [next: boolean]
}>()

ensureRailgridUIStyles()

function onClick(): void {
  if (props.disabled) return
  const next = !props.pressed
  emit('update:pressed', next)
  emit('toggle', next)
}
</script>

<template>
  <button
    type="button"
    class="k-toggle-btn"
    :class="{ 'k-toggle-btn--icon': iconOnly }"
    :aria-pressed="pressed"
    :aria-label="iconOnly ? label : undefined"
    :data-k-tip="iconOnly ? label : undefined"
    :disabled="disabled"
    @click="onClick"
  >
    <slot />
    <span v-if="!iconOnly">{{ label }}</span>
  </button>
</template>
