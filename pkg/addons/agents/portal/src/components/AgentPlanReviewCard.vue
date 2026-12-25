<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { FileText, LoaderCircle } from 'lucide-vue-next'
import { extractPlanSummary } from '../plan-summary'

const props = withDefaults(defineProps<{
  title?: string
  summary?: string
  stepCount?: number
  active?: boolean
  busy?: boolean
  disabled?: boolean
  shortcutEnabled?: boolean
  headingLevel?: 3 | 4
}>(), {
  title: 'Implementation Plan',
  summary: '',
  stepCount: 0,
  active: true,
  busy: false,
  disabled: false,
  shortcutEnabled: true,
  headingLevel: 3,
})

const emit = defineEmits<{
  proceed: []
  exit: []
}>()

const id = useId()
const proceedBtnRef = ref<HTMLButtonElement | null>(null)
const isMac = typeof navigator !== 'undefined' && /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgent)
const shortcutLabel = isMac ? '⌘↵' : 'Ctrl↵'
const headingText = computed(() => extractPlanSummary(props.title, undefined, 80) || 'Implementation Plan')
const bodyText = computed(() => (
  extractPlanSummary(props.summary, undefined, 600)
  || 'Review the plan above, reply below to refine it, or click Proceed to begin execution.'
))

function onKeydown(event: KeyboardEvent): void {
  if (!props.active || !props.shortcutEnabled || props.busy || props.disabled) return
  if (event.defaultPrevented || event.isComposing || event.repeat) return
  if (!(event.metaKey || event.ctrlKey) || event.shiftKey || event.altKey || event.key !== 'Enter') return
  if (typeof document !== 'undefined' && document.querySelector('[role="dialog"], [aria-modal="true"], dialog[open]')) return
  const target = event.target instanceof Element ? event.target : null
  if (target && target !== proceedBtnRef.value) {
    if (
      (target instanceof HTMLElement && target.isContentEditable)
      || target.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"]), button, a, [role="button"], [role="textbox"]')
    ) return
  }
  event.preventDefault()
  emit('proceed')
}

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <section
    v-if="active"
    class="agents-plan-card k-card"
    role="region"
    :aria-labelledby="`${id}-title`"
    :aria-busy="busy || undefined"
  >
    <div class="agents-plan-card__header">
      <FileText :size="15" :stroke-width="1.75" class="agents-plan-card__icon" aria-hidden="true" />
      <component :is="`h${headingLevel}`" :id="`${id}-title`" class="agents-plan-card__title">{{ headingText }}</component>
      <span v-if="stepCount > 0" class="agents-plan-card__meta">· {{ stepCount }} {{ stepCount === 1 ? 'step' : 'steps' }}</span>
    </div>
    <p class="agents-plan-card__summary">{{ bodyText }}</p>
    <div class="agents-plan-card__actions" role="group" aria-label="Plan decision">
      <button
        ref="proceedBtnRef"
        type="button"
        class="k-btn k-btn--primary agents-plan-card__proceed"
        :disabled="disabled || busy"
        :aria-busy="busy || undefined"
        @click="emit('proceed')"
      >
        <LoaderCircle v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
        <span>{{ busy ? 'Starting…' : 'Proceed' }}</span>
        <kbd v-if="!busy" class="agents-plan-card__kbd" aria-hidden="true">{{ shortcutLabel }}</kbd>
      </button>
      <button
        type="button"
        class="k-btn k-btn--ghost agents-plan-card__exit"
        :disabled="disabled || busy"
        @click="emit('exit')"
      >
        Exit plan mode
      </button>
    </div>
  </section>
  <div v-else class="agents-plan-card-settled" role="note" :aria-label="`${headingText} (previous)`">
    <FileText :size="14" :stroke-width="1.75" class="agents-plan-card__icon" aria-hidden="true" />
    <span class="agents-plan-card-settled__title">{{ headingText }}</span>
    <span v-if="stepCount > 0" class="agents-plan-card__meta">· {{ stepCount }} {{ stepCount === 1 ? 'step' : 'steps' }}</span>
  </div>
</template>

<style scoped>
.agents-plan-card {
  display: grid;
  gap: 10px;
  min-width: 0;
  padding: 14px 16px;
  background: var(--color-surface-overlay, #171927);
}

.agents-plan-card-settled {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  width: fit-content;
  max-width: 100%;
  min-height: 30px;
  padding: 4px 10px;
  border: 1px solid var(--color-border-subtle, rgba(255, 255, 255, 0.07));
  border-radius: 6px;
  background: var(--color-surface-raised, #111320);
  color: var(--color-text-secondary, #a7a9c2);
  font-size: 13px;
}

.agents-plan-card-settled__title {
  color: var(--color-text-primary, #e9e9f2);
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.agents-plan-card__header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.agents-plan-card__icon {
  flex: none;
  color: var(--color-text-secondary, #a7a9c2);
}

.agents-plan-card__title {
  margin: 0;
  color: var(--color-text-primary, #e9e9f2);
  font-size: 14px;
  font-weight: 600;
  line-height: 1.35;
}

.agents-plan-card__meta {
  color: var(--color-text-muted, #8587a1);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.agents-plan-card__summary {
  display: -webkit-box;
  max-width: 72ch;
  margin: 0;
  overflow: hidden;
  color: var(--color-text-secondary, #a7a9c2);
  font-size: 13px;
  line-height: 1.5;
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 3;
}

.agents-plan-card__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-start;
  gap: 8px;
  padding-top: 2px;
}

.agents-plan-card__proceed {
  flex: 0 0 auto;
  width: fit-content;
  min-height: 34px;
  padding-inline: 12px;
  gap: 6px;
}

.agents-plan-card__proceed:disabled {
  box-shadow: none;
}

.agents-plan-card__kbd {
  display: inline-flex;
  align-items: center;
  padding: 2px 5px;
  border: 1px solid color-mix(in srgb, currentColor 24%, transparent);
  border-radius: 3px;
  background: color-mix(in srgb, currentColor 14%, transparent);
  font-family: var(--font-mono, "IBM Plex Mono", ui-monospace, "SF Mono", Menlo, monospace);
  font-size: 10px;
  font-weight: 600;
  line-height: 1;
}

@media (hover: none), (any-pointer: coarse) {
  .agents-plan-card__kbd {
    display: none;
  }
}

.agents-plan-card__exit {
  flex: 0 0 auto;
  width: fit-content;
  min-height: 34px;
  padding-inline: 12px;
}

@media (pointer: coarse) {
  .agents-plan-card__proceed,
  .agents-plan-card__exit {
    min-height: 44px;
  }
}
</style>
