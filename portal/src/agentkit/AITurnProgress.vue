<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AITurnProgress owns the compact worked-state disclosure and its ARIA
  relationship. The provider supplies an already-formatted duration and the
  ordered trace details through a slot; this component never starts a clock.
-->
<script setup lang="ts">
import { Comment, Fragment, Text, computed, useSlots, type VNode } from 'vue'
import { ChevronRight, TriangleAlert } from 'lucide-vue-next'
import { useDisclosureScroll } from './useDisclosureScroll'
import { ensureAgentUIStyles } from '../agentkit/styles'
import type { AITurnProgressStatus } from './conversation'
import { aiTurnProgressLabel, isAITurnProgressFocusActive, isAITurnProgressRunning, safeConversationID } from './conversation'

const props = withDefaults(defineProps<{
  turnId?: string
  messageId?: string
  /** Optional explicit region identity for callers that need stable linking. */
  regionId?: string
  status?: AITurnProgressStatus
  /** A provider-formatted duration. No client-side elapsed time is inferred. */
  duration?: string | null
  /** Explicitly show the interruption badge alongside the label. */
  interrupted?: boolean
  /** Expansion is controlled by the provider; this component emits `toggle`. */
  expanded?: boolean
  /** Optional fast-path hint so collapsed turns skip invoking the details slot. */
  hasDetails?: boolean
  /** Provider-owned outcome wording, including interruption when applicable. */
  label?: string
  /** Optional calm intent line rendered beneath the header row. */
  focus?: string
  /** Quiets the header shimmer when a trailing focus line owns the active sweep. */
  quiet?: boolean
  /** Polite screen-reader status announcement for discrete lifecycle transitions. */
  statusAnnouncement?: string
  announce?: boolean
  ariaLabel?: string
}>(), {
  turnId: '',
  messageId: '',
  regionId: '',
  status: 'pending',
  duration: '',
  interrupted: false,
  expanded: false,
  hasDetails: undefined,
  focus: '',
  quiet: false,
  statusAnnouncement: '',
  ariaLabel: '',
})

const emit = defineEmits<{
  toggle: [expanded: boolean]
}>()

const slots = useSlots()

/**
 * Vue keeps a declared conditional slot as a comment vnode while its
 * condition is false. Match AIConversationTurn's render-time inspection so
 * an empty details slot does not expose a disclosure or an empty region.
 */
function hasRenderableNodes(nodes: readonly unknown[]): boolean {
  return nodes.some((node) => {
    if (node === null || node === undefined || typeof node === 'boolean') return false
    if (typeof node === 'string') return node.trim().length > 0
    if (typeof node !== 'object') return true

    const vnode = node as VNode
    if (vnode.type === Comment) return false
    if (vnode.type === Fragment) {
      return Array.isArray(vnode.children) && hasRenderableNodes(vnode.children)
    }
    if (vnode.type === Text) {
      return hasRenderableNodes(Array.isArray(vnode.children) ? vnode.children : [vnode.children])
    }
    return true
  })
}

function hasRenderableSlot(name: string): boolean {
  const slot = slots[name]
  return Boolean(slot && hasRenderableNodes(slot()))
}

interface DetailsSlotState {
  hasDetails: boolean
  slotName: 'details' | 'default' | undefined
}

function resolveDetailsSlotState(): DetailsSlotState {
  if (typeof props.hasDetails === 'boolean') {
    if (!props.hasDetails) return { hasDetails: false, slotName: undefined }
    if (!props.expanded) return { hasDetails: true, slotName: undefined }
    const slotName = slots.details ? 'details' : slots.default ? 'default' : undefined
    return { hasDetails: slotName !== undefined, slotName }
  }
  const slotName = hasRenderableSlot('details')
    ? 'details'
    : hasRenderableSlot('default')
      ? 'default'
      : undefined
  return { hasDetails: slotName !== undefined, slotName }
}
const generatedProgressRegionID = safeConversationID('k-ai-turn-progress')
const progressRegionID = computed(() => {
  if (props.regionId.trim()) return props.regionId.trim()
  const value = props.turnId || props.messageId
  return value ? safeConversationID('k-ai-turn-progress', value) : generatedProgressRegionID
})
const statusClass = computed(() => sanitizeStatusClass(props.status))
const isRunning = computed(() => isAITurnProgressRunning(props.status))
const isLabelActive = computed(() => !props.quiet && (isRunning.value || props.status === 'stopping'))
const isFocusActive = computed(() => isAITurnProgressFocusActive(props.status))
const showInterrupted = computed(() => props.interrupted || (props.status === 'interrupted' && !props.label))
const progressLabel = computed(() => props.label || aiTurnProgressLabel(props.status, props.duration))
function accessibleLabel(hasDetails: boolean): string {
  if (props.ariaLabel.trim()) return props.ariaLabel.trim()
  const prefix = `${progressLabel.value}${showInterrupted.value ? '. Interrupted' : ''}`
  return hasDetails ? `${prefix}. ${props.expanded ? 'Hide' : 'Show'} task details.` : prefix
}

function toggle(): void {
  emit('toggle', !props.expanded)
}

function sanitizeStatusClass(status: AITurnProgressStatus): string {
  return status.toLowerCase().replace(/[^a-z0-9_-]+/g, '-') || 'pending'
}

const compensateDisclosure = useDisclosureScroll()

ensureAgentUIStyles()
</script>

<template>
  <section
    class="k-ai-turn-progress"
    @click.capture="compensateDisclosure"
    :class="[`k-ai-turn-progress--${statusClass}`, { 'k-ai-turn-progress--interrupted': showInterrupted }]"
    :data-status="status"
  >
    <template v-for="slotState in [resolveDetailsSlotState()]" :key="0">
      <span v-if="statusAnnouncement" class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true">{{ statusAnnouncement }}</span>
      <span v-else-if="announce" class="k-ai-sr-only" role="status">{{ progressLabel }}</span>
      <div class="k-ai-turn-progress__header">
        <button
          v-if="slotState.hasDetails"
          type="button"
          class="k-ai-turn-progress__trigger"
          :aria-expanded="expanded"
          :aria-controls="progressRegionID"
          :aria-label="accessibleLabel(slotState.hasDetails)"
          @click="toggle"
        >
          <span class="k-ai-turn-progress__label" :class="{ 'k-ai-shimmer-text': isLabelActive }">{{ progressLabel }}</span>
          <span v-if="showInterrupted" class="k-ai-turn-progress__interrupted">
            <span aria-hidden="true">·</span>
            <TriangleAlert :stroke-width="2" aria-hidden="true" />
            <span>Interrupted</span>
          </span>
          <ChevronRight
            class="k-ai-turn-progress__chevron"
            :class="{ 'is-expanded': expanded }"
            :stroke-width="1.75"
            aria-hidden="true"
          />
        </button>
        <span v-else class="k-ai-turn-progress__status" :aria-label="accessibleLabel(slotState.hasDetails)">
          <span class="k-ai-turn-progress__label" :class="{ 'k-ai-shimmer-text': isLabelActive }">{{ progressLabel }}</span>
          <span v-if="showInterrupted" class="k-ai-turn-progress__interrupted">
            <span aria-hidden="true">·</span>
            <TriangleAlert :stroke-width="2" aria-hidden="true" />
            <span>Interrupted</span>
          </span>
        </span>
        <slot name="actions" />
      </div>

      <p
        v-if="focus || hasRenderableSlot('focus')"
        class="k-ai-turn-progress__focus"
        :class="{ 'is-running': isFocusActive, 'k-ai-shimmer-text': isFocusActive }"
      >
        <slot name="focus">{{ focus }}</slot>
      </p>

      <Transition name="k-ai-disclosure">
        <div
          v-if="expanded && slotState.hasDetails"
          :id="progressRegionID"
          class="k-ai-turn-progress__details k-ai-disclosure"
          :role="isRunning ? 'log' : undefined"
          :aria-live="isRunning ? 'polite' : undefined"
          :aria-relevant="isRunning ? 'additions' : undefined"
          aria-atomic="false"
        >
          <div class="k-ai-disclosure__inner">
            <div class="k-ai-turn-progress__content">
              <slot v-if="slotState.slotName === 'details'" name="details" />
              <slot v-else />
            </div>
          </div>
        </div>
      </Transition>
    </template>
  </section>
</template>
