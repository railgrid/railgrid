<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink } from 'lucide-vue-next'
import { computeHoverDetailCardStyle, parseHoverDetailTable } from './hoverDetailCard'
import { ensureAgentUIStyles } from './styles'
import { isEscapeDismissEvent } from '../portalkit/focusTrap'

ensureAgentUIStyles()

const props = withDefaults(defineProps<{
  open: boolean
  anchorRect: DOMRect | null
  title: string
  subtitle?: string
  description?: string
  tabular?: boolean
  mono?: boolean
  actionLabel?: string
  testId?: string
  preferredPlacement?: 'top' | 'bottom'
  width?: number
}>(), {
  subtitle: '',
  description: '',
  tabular: false,
  mono: false,
  actionLabel: '',
  testId: 'ai-hover-detail-card',
  preferredPlacement: 'top',
  width: 340,
})

const tableRows = computed(() => (props.tabular && props.description ? parseHoverDetailTable(props.description) : null))

const emit = defineEmits<{
  action: []
  mouseenter: []
  mouseleave: []
  focusin: []
  focusout: []
  close: []
}>()

const panelRef = ref<HTMLElement | null>(null)

const cardStyle = computed<Record<string, string> | null>(() => {
  if (!props.open || !props.anchorRect || typeof window === 'undefined') return null
  if (typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches) {
    return null
  }
  return computeHoverDetailCardStyle(
    props.anchorRect,
    { width: window.innerWidth, height: window.innerHeight },
    { width: props.width, preferredPlacement: props.preferredPlacement },
  )
})

function onWindowKeydown(event: KeyboardEvent): void {
  if (!props.open || !isEscapeDismissEvent(event)) return
  emit('close')
}

function onWindowScroll(event: Event): void {
  if (!props.open) return
  if (event.target instanceof Node && panelRef.value?.contains(event.target)) return
  emit('close')
}

function onWindowResize(): void {
  if (!props.open) return
  emit('close')
}

function onPanelFocusOut(event: FocusEvent): void {
  if (typeof Node !== 'undefined' && event.relatedTarget instanceof Node && panelRef.value?.contains(event.relatedTarget)) {
    return
  }
  emit('focusout')
}

function syncListeners(active: boolean): void {
  if (typeof window === 'undefined') return
  if (active) {
    window.addEventListener('keydown', onWindowKeydown)
    window.addEventListener('scroll', onWindowScroll, true)
    window.addEventListener('resize', onWindowResize)
  } else {
    window.removeEventListener('keydown', onWindowKeydown)
    window.removeEventListener('scroll', onWindowScroll, true)
    window.removeEventListener('resize', onWindowResize)
  }
}

watch(() => Boolean(cardStyle.value), (active) => {
  syncListeners(active)
}, { immediate: true })

onBeforeUnmount(() => {
  syncListeners(false)
})
</script>

<template>
  <Teleport to="body">
    <aside
      v-if="cardStyle"
      ref="panelRef"
      class="k-ai-hover-detail-card"
      :style="cardStyle"
      role="region"
      :aria-label="`${title} details`"
      :data-testid="testId"
      @mouseenter="emit('mouseenter')"
      @mouseleave="emit('mouseleave')"
      @focusin="emit('focusin')"
      @focusout="onPanelFocusOut"
    >
      <div class="k-ai-hover-detail-card__head">
        <span class="k-ai-hover-detail-card__title">{{ title }}</span>
        <button
          v-if="actionLabel"
          type="button"
          class="k-ai-hover-detail-card__action"
          :aria-label="actionLabel"
          :title="actionLabel"
          data-testid="hover-detail-action"
          @click.stop="emit('action')"
        >
          <ExternalLink :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
      <div v-if="subtitle" class="k-ai-hover-detail-card__meta">{{ subtitle }}</div>
      <div v-if="tableRows" class="k-ai-hover-detail-card__table-wrap" data-testid="hover-detail-table">
        <table class="k-ai-hover-detail-card__table">
          <tbody>
            <tr v-for="(row, rIdx) in tableRows" :key="rIdx">
              <td v-for="(cell, cIdx) in row" :key="cIdx">{{ cell }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p
        v-else-if="description"
        class="k-ai-hover-detail-card__desc"
        :class="{ 'k-ai-hover-detail-card__desc--mono': mono }"
      >{{ description }}</p>
    </aside>
  </Teleport>
</template>
