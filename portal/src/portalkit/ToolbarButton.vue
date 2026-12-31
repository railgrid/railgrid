<!--
  Shared workbench toolbar button: an icon, an accessible name, and optional
  visible text. `active` makes it a toggle (aria-pressed); `popup` and
  `expanded` describe a button that opens a menu or panel.
-->
<script setup lang="ts">
import { ref, type Component } from 'vue'

// Defaults of undefined keep Vue from turning an absent flag into false, so a
// plain button has no aria-pressed or aria-expanded at all.
const props = withDefaults(defineProps<{
  icon: Component
  /** Accessible name (the visible `text` is used instead when given); also the tooltip unless `title` is given. */
  label: string
  /** Tooltip text, e.g. the label with its keyboard shortcut. */
  title?: string
  /** Visible text beside the icon. */
  text?: string
  active?: boolean
  disabled?: boolean
  popup?: boolean | 'menu' | 'dialog'
  expanded?: boolean
}>(), { active: undefined, popup: undefined, expanded: undefined })

defineEmits<{ click: [event: MouseEvent] }>()

const button = ref<HTMLButtonElement | null>(null)
defineExpose({ button })

function popupKind(): 'menu' | 'dialog' | undefined {
  return props.popup === true ? 'menu' : props.popup || undefined
}
</script>

<template>
  <button
    ref="button"
    type="button"
    class="k-tool-btn"
    :class="{ 'is-active': active, 'k-tool-btn--text': !!text }"
    :aria-label="text ? undefined : label"
    :title="title || label"
    :disabled="disabled"
    :aria-pressed="active !== undefined ? active : undefined"
    :aria-haspopup="popupKind()"
    :aria-expanded="popup || expanded !== undefined ? !!expanded : undefined"
    @click="$emit('click', $event)"
  >
    <component :is="icon" :size="16" :stroke-width="1.75" aria-hidden="true" />
    <span v-if="text" class="k-tool-btn__text">{{ text }}</span>
  </button>
</template>
