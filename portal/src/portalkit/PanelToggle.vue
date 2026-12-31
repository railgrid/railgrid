<!--
  Header button that opens and closes one of a workbench's side panels
  (inspector, comments, history, layers). Shared so every full-bleed
  workbench announces and counts panel state consistently.
-->
<script setup lang="ts">
import { computed, ref, type Component } from 'vue'

const props = withDefaults(defineProps<{
  /** Lucide icon component. */
  icon: Component
  /** Accessible name and tooltip, e.g. "Comments". */
  label: string
  /** Whether the panel this button controls is open. */
  active?: boolean
  /** Badge count, such as open comment threads. Hidden when zero or unset. */
  count?: number
  /** Id of the panel element, when the panel is in the DOM. */
  controls?: string
  disabled?: boolean
}>(), {
  active: false,
  count: undefined,
  controls: undefined,
  disabled: false,
})

const emit = defineEmits<{
  click: [event: MouseEvent]
}>()

const button = ref<HTMLButtonElement | null>(null)
const showCount = computed(() => typeof props.count === 'number' && props.count > 0)

defineExpose({ button })
</script>

<template>
  <button
    ref="button"
    type="button"
    class="k-panel-toggle"
    :class="{ 'is-active': active, 'k-panel-toggle--icon': !showCount }"
    :aria-label="label"
    :aria-description="showCount ? String(count) : undefined"
    :title="showCount ? `${label} (${count})` : label"
    :aria-expanded="active ? 'true' : 'false'"
    :aria-controls="controls"
    :disabled="disabled"
    @click="emit('click', $event)"
  >
    <component :is="icon" :size="16" :stroke-width="1.75" aria-hidden="true" />
    <span v-if="showCount" class="k-panel-toggle__count">{{ count }}</span>
  </button>
</template>
