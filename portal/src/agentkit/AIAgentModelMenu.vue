<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { ArrowLeft, Check, ChevronDown, ChevronRight, Gauge, Info, LoaderCircle, RefreshCw, SlidersHorizontal } from 'lucide-vue-next'
import AIProviderBrandIcon from './AIProviderBrandIcon.vue'
import type { AIProviderBrand } from './modelBrand'
import { reasoningEffortLabel, type EffortOption } from './modelReasoning'
import {
  presentProviderUsageGroups,
  summarizeUsageIndicator,
  worstUsageTone,
  type AIProviderUsageEntry,
} from './providerUsage'
import { ensureAgentUIStyles } from './styles'
import { formatFullTimestamp } from '../portalkit/timestamp'
import { useReactiveTimestampNow } from '../portalkit/timestampClock'
import { useAnchoredPopover } from '../portalkit/useAnchoredPopover'

export interface AIAgentMenuChoice {
  name: string
  displayName: string
  runtimeType?: 'Model' | 'Harness'
  defaultModelLabel?: string
  brand?: AIProviderBrand | null
}

export interface AIModelMenuChoice {
  id: string
  name: string
  model: string
  brand?: AIProviderBrand | null
  default?: boolean
  defaultEffortLabel?: string
  effort: string
  effortOptions: EffortOption[]
  resetRequired?: boolean
  ready?: boolean
  statusMessage?: string
}

const props = withDefaults(defineProps<{
  agents?: readonly AIAgentMenuChoice[]
  selectedAgent?: string
  agentLabel?: string
  canSwitchAgent?: boolean
  models: readonly AIModelMenuChoice[]
  selectedModelID?: string
  harnessLabel?: string
  configureLabel?: string
  disabled?: boolean
  saving?: boolean
  saveError?: string
  providerUsage?: readonly AIProviderUsageEntry[]
  activeProvider?: string
  usageRefreshing?: boolean
}>(), {
  agents: () => [],
  selectedAgent: '',
  agentLabel: '',
  canSwitchAgent: false,
  selectedModelID: '',
  harnessLabel: '',
  configureLabel: '',
  disabled: false,
  saving: false,
  saveError: '',
  providerUsage: () => [],
  activeProvider: '',
  usageRefreshing: false,
})

const emit = defineEmits<{
  'select-agent': [agentName: string]
  'select-model': [modelID: string]
  'select-model-effort': [detail: { modelID: string; effort: string }]
  configure: []
  retry: []
  'refresh-usage': []
}>()

ensureAgentUIStyles()

const menuID = `agent-model-menu-${useId().replace(/:/g, '')}`
const panelID = `${menuID}-panel`
const submenuID = `${menuID}-submenu`
const usageFlyoutID = `${menuID}-usage`
const { open, triggerRef, panelRef, panelStyle, close, toggle } = useAnchoredPopover({
  width: 280,
  gap: 6,
  align: 'end',
  placement: 'top',
})

const submenuRef = ref<HTMLElement | null>(null)
const usageFlyoutRef = ref<HTMLElement | null>(null)
const hoveredModelID = ref('')
const inlineEffortModelID = ref('')
const usageHovered = ref(false)
const inlineUsageOpen = ref(false)
const submenuVisible = ref(false)
const submenuStyle = ref<Record<string, string>>({})
const usageFlyoutVisible = ref(false)
const usageFlyoutStyle = ref<Record<string, string>>({})
const desktopViewport = ref(false)
let submenuCloseTimer: ReturnType<typeof setTimeout> | undefined
let viewportQuery: MediaQueryList | null = null

const USAGE_RING_RADIUS = 9
const USAGE_RING_CIRCUMFERENCE = 2 * Math.PI * USAGE_RING_RADIUS

function usageRingDashOffset(pct: number): string {
  const clamped = Math.max(0, Math.min(100, pct))
  return (USAGE_RING_CIRCUMFERENCE * (1 - clamped / 100)).toFixed(2)
}

const clock = useReactiveTimestampNow()
const now = computed(() => Math.floor(clock.value / 30_000) * 30_000)
const usageGroups = computed(() => presentProviderUsageGroups(props.providerUsage, now.value))
const hasUsage = computed(() => usageGroups.value.length > 0)
const triggerUsageIndicator = computed(() => summarizeUsageIndicator(props.providerUsage, props.activeProvider, now.value))
const menuUsageTone = computed(() => worstUsageTone(usageGroups.value))

const showAgentsSection = computed(() => props.canSwitchAgent && props.agents.length > 0)
const showModelsSection = computed(() => props.models.length > 0)
const canOpen = computed(() => !props.disabled && (showAgentsSection.value || showModelsSection.value || hasUsage.value || Boolean(props.configureLabel)))

const activeModel = computed(() =>
  props.models.find(m => m.id === props.selectedModelID) ?? props.models[0],
)
const activeAgentChoice = computed(() =>
  props.agents.find(a => a.name === props.selectedAgent),
)
const triggerBrand = computed<AIProviderBrand | null>(() =>
  activeModel.value?.brand ?? activeAgentChoice.value?.brand ?? null,
)
const triggerPrimaryText = computed(() => {
  if (props.agentLabel) return props.agentLabel
  return activeModel.value?.name || 'Model'
})
const triggerSecondaryText = computed(() => {
  const model = activeModel.value
  if (props.agentLabel) {
    if (!model) return props.harnessLabel || (activeAgentChoice.value?.runtimeType === 'Harness' ? 'Harness' : '')
    const effortText = model.effort ? reasoningEffortLabel(model.effort) : model.defaultEffortLabel || ''
    return effortText && effortText !== 'Model default' ? `${model.name} ${effortText}` : model.name
  }
  if (!model) return props.harnessLabel
  return model.effort ? reasoningEffortLabel(model.effort) : model.defaultEffortLabel || 'Default'
})

const flyoutModel = computed(() => {
  if (!open.value || !desktopViewport.value || inlineEffortModelID.value || inlineUsageOpen.value || usageHovered.value) return undefined
  if (!hoveredModelID.value) return undefined
  const m = props.models.find(candidate => candidate.id === hoveredModelID.value)
  return m && m.effortOptions.length > 0 ? m : undefined
})

const usageFlyoutOpen = computed(() =>
  open.value && desktopViewport.value && !inlineEffortModelID.value && !inlineUsageOpen.value && usageHovered.value && hasUsage.value,
)

const inlineEffortModel = computed(() => {
  if (!inlineEffortModelID.value) return undefined
  return props.models.find(candidate => candidate.id === inlineEffortModelID.value)
})

function cancelSubmenuClose(): void {
  if (submenuCloseTimer !== undefined) {
    clearTimeout(submenuCloseTimer)
    submenuCloseTimer = undefined
  }
}

function scheduleSubmenuClose(): void {
  cancelSubmenuClose()
  submenuCloseTimer = setTimeout(() => {
    submenuCloseTimer = undefined
    hoveredModelID.value = ''
    usageHovered.value = false
  }, 160)
}

function clearHoverFlyouts(): void {
  hoveredModelID.value = ''
  usageHovered.value = false
}

function modelEffortLabel(model: AIModelMenuChoice): string {
  if (model.effort) return reasoningEffortLabel(model.effort)
  return model.defaultEffortLabel || 'Default'
}

function updateSubmenuPosition(): void {
  const model = flyoutModel.value
  if (!open.value || !model || !desktopViewport.value) {
    submenuVisible.value = false
    return
  }
  const panelRect = panelRef.value?.getBoundingClientRect()
  if (!panelRect || panelRect.width === 0) {
    submenuVisible.value = false
    return
  }
  const SUBMENU_WIDTH = 168
  const GAP = 4
  const MARGIN = 12
  const ESTIMATED_HEIGHT = Math.max(128, (model.effortOptions.length + 2) * 26 + 20)
  const rightSpace = window.innerWidth - panelRect.right - GAP - MARGIN
  const leftSpace = panelRect.left - GAP - MARGIN
  let left: number | null = null
  if (rightSpace >= SUBMENU_WIDTH) left = panelRect.right + GAP
  else if (leftSpace >= SUBMENU_WIDTH) left = panelRect.left - GAP - SUBMENU_WIDTH
  if (left === null) {
    submenuVisible.value = false
    return
  }
  const rowEl = document.getElementById(`${menuID}-model-${model.id}`)
  const rowTop = rowEl?.getBoundingClientRect().top ?? panelRect.top
  const maxTop = Math.max(MARGIN, window.innerHeight - ESTIMATED_HEIGHT - MARGIN)
  const top = Math.max(MARGIN, Math.min(rowTop - 4, maxTop))
  submenuStyle.value = {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${SUBMENU_WIDTH}px`,
  }
  submenuVisible.value = true
}

function usageFlyoutHorizontalPlacement(): { left: number; width: number } | null {
  const panelRect = panelRef.value?.getBoundingClientRect()
  if (!panelRect || panelRect.width === 0) return null
  const USAGE_WIDTH = 312
  const GAP = 4
  const MARGIN = 12
  const rightSpace = window.innerWidth - panelRect.right - GAP - MARGIN
  const leftSpace = panelRect.left - GAP - MARGIN
  if (rightSpace >= USAGE_WIDTH) return { left: panelRect.right + GAP, width: USAGE_WIDTH }
  if (leftSpace >= USAGE_WIDTH) return { left: panelRect.left - GAP - USAGE_WIDTH, width: USAGE_WIDTH }
  return null
}

function updateUsageFlyoutPosition(): void {
  if (!usageFlyoutOpen.value) {
    usageFlyoutVisible.value = false
    return
  }
  const panelRect = panelRef.value?.getBoundingClientRect()
  const placement = usageFlyoutHorizontalPlacement()
  if (!panelRect || !placement) {
    usageFlyoutVisible.value = false
    return
  }
  const MARGIN = 12
  const bottom = Math.max(MARGIN, window.innerHeight - panelRect.bottom)
  const maxHeight = Math.max(120, Math.min(Math.round(window.innerHeight * 0.65), Math.round(panelRect.bottom - MARGIN)))
  usageFlyoutStyle.value = {
    bottom: `${Math.round(bottom)}px`,
    left: `${Math.round(placement.left)}px`,
    width: `${placement.width}px`,
    maxHeight: `${maxHeight}px`,
  }
  usageFlyoutVisible.value = true
}

watch(hasUsage, available => {
  if (!available) {
    usageHovered.value = false
    inlineUsageOpen.value = false
    usageFlyoutVisible.value = false
  }
})

watch(open, isOpen => {
  if (!isOpen) {
    cancelSubmenuClose()
    hoveredModelID.value = ''
    inlineEffortModelID.value = ''
    usageHovered.value = false
    inlineUsageOpen.value = false
    submenuVisible.value = false
    usageFlyoutVisible.value = false
    return
  }
  hoveredModelID.value = ''
  inlineEffortModelID.value = ''
  usageHovered.value = false
  inlineUsageOpen.value = false
  void nextTick(() => {
    updateSubmenuPosition()
    updateUsageFlyoutPosition()
  })
})

watch([flyoutModel, panelStyle, desktopViewport], () => {
  void nextTick(updateSubmenuPosition)
}, { flush: 'post' })

watch([usageFlyoutOpen, usageGroups, panelStyle, desktopViewport], () => {
  void nextTick(updateUsageFlyoutPosition)
}, { flush: 'post' })

function hoverModelRow(model: AIModelMenuChoice): void {
  cancelSubmenuClose()
  usageHovered.value = false
  hoveredModelID.value = model.effortOptions.length > 0 ? model.id : ''
}

function hoverUsageRow(): void {
  if (!hasUsage.value) return
  cancelSubmenuClose()
  hoveredModelID.value = ''
  usageHovered.value = true
}

function openUsageView(): void {
  if (!hasUsage.value) return
  if (desktopViewport.value && usageFlyoutHorizontalPlacement()) {
    hoveredModelID.value = ''
    usageHovered.value = true
    return
  }
  inlineUsageOpen.value = true
  clearHoverFlyouts()
}

function chooseAgent(agent: AIAgentMenuChoice): void {
  if (props.disabled) return
  clearHoverFlyouts()
  inlineEffortModelID.value = ''
  inlineUsageOpen.value = false
  emit('select-agent', agent.name)
}

function chooseModel(model: AIModelMenuChoice): void {
  if (props.disabled) return
  emit('select-model', model.id)
  close()
}

function openInlineEffort(model: AIModelMenuChoice): void {
  if (!model.effortOptions.length) return
  inlineEffortModelID.value = model.id
  inlineUsageOpen.value = false
  clearHoverFlyouts()
}

function chooseModelEffort(modelID: string, effort: string): void {
  if (props.disabled) return
  emit('select-model-effort', { modelID, effort })
  close()
}

function handleConfigure(): void {
  close()
  emit('configure')
}

function onViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
}

function handleGlobalPointerDown(event: PointerEvent): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (!target) return
  if (triggerRef.value?.contains(target)) return
  if (panelRef.value?.contains(target)) return
  if (submenuRef.value?.contains(target)) return
  if (usageFlyoutRef.value?.contains(target)) return
  close()
}

function handleKeydown(event: KeyboardEvent): void {
  if (!open.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    if (inlineUsageOpen.value) inlineUsageOpen.value = false
    else if (inlineEffortModelID.value) inlineEffortModelID.value = ''
    else if (usageHovered.value) usageHovered.value = false
    else if (hoveredModelID.value) hoveredModelID.value = ''
    else close()
  }
}

onMounted(() => {
  if (typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(min-width: 768px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  document.addEventListener('pointerdown', handleGlobalPointerDown, true)
  document.addEventListener('keydown', handleKeydown, true)
})

onBeforeUnmount(() => {
  cancelSubmenuClose()
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  document.removeEventListener('pointerdown', handleGlobalPointerDown, true)
  document.removeEventListener('keydown', handleKeydown, true)
})
</script>

<template>
  <div class="k-ai-model-menu">
    <button
      ref="triggerRef"
      type="button"
      class="k-ai-model-menu__trigger"
      :class="{ 'is-static': !canOpen }"
      :disabled="!canOpen"
      :aria-haspopup="canOpen ? 'dialog' : undefined"
      :aria-expanded="canOpen ? open : undefined"
      :aria-controls="canOpen && open ? panelID : undefined"
      data-testid="agent-model-menu-trigger"
      @click="canOpen && toggle()"
    >
      <AIProviderBrandIcon :brand="triggerBrand" :size="13" class="k-ai-model-menu__trigger-icon" />
      <span class="k-ai-model-menu__trigger-primary">{{ triggerPrimaryText }}</span>
      <span v-if="triggerSecondaryText" class="k-ai-model-menu__trigger-secondary">{{ triggerSecondaryText }}</span>
      <span
        v-if="activeModel?.ready === false"
        class="k-ai-model-menu__pill k-ai-model-menu__pill--warning"
        :title="activeModel.statusMessage || 'Selected model is not ready'"
      >
        Not ready
      </span>
      <span
        v-if="triggerUsageIndicator"
        class="k-ai-model-menu__usage-indicator"
        :class="`is-${triggerUsageIndicator.tone}`"
        :title="triggerUsageIndicator.tooltip"
        data-testid="agent-model-menu-usage-indicator"
      >
        <Gauge :size="13" :stroke-width="1.85" aria-hidden="true" />
      </span>
      <LoaderCircle v-if="saving && !open" class="k-ai-model-menu__spinner" aria-hidden="true" />
      <ChevronDown v-else-if="canOpen" class="k-ai-model-menu__chev" :class="{ 'is-open': open }" :stroke-width="1.8" aria-hidden="true" />
    </button>

    <div v-if="!open && saveError" class="k-ai-model-menu__error-line" role="alert">
      <span>{{ saveError }}</span>
      <button type="button" class="k-ai-model-menu__retry" :disabled="saving" @click="emit('retry')">Retry</button>
    </div>

    <Teleport to="body">
      <section
        v-if="open"
        :id="panelID"
        ref="panelRef"
        class="k-ai-model-menu__panel"
        :style="panelStyle"
        role="dialog"
        aria-label="Agent, model, and thinking effort"
        data-testid="agent-model-menu-panel"
        @mouseenter="cancelSubmenuClose"
        @mouseleave="scheduleSubmenuClose"
      >
        <template v-if="inlineEffortModel">
          <header class="k-ai-model-menu__subhead">
            <button
              type="button"
              class="k-ai-model-menu__back"
              aria-label="Back to model list"
              @click="inlineEffortModelID = ''"
            >
              <ArrowLeft :size="12" :stroke-width="1.8" aria-hidden="true" />
            </button>
            <span class="k-ai-model-menu__subhead-title">{{ inlineEffortModel.name }} · Thinking effort</span>
          </header>
          <div class="k-ai-model-menu__list" role="listbox" aria-label="Thinking effort">
            <button
              type="button"
              role="option"
              :aria-selected="!inlineEffortModel.effort"
              class="k-ai-model-menu__row"
              :class="{ 'is-selected': !inlineEffortModel.effort }"
              @click="chooseModelEffort(inlineEffortModel.id, '')"
            >
              <span class="k-ai-model-menu__row-label">Model default</span>
              <span v-if="inlineEffortModel.defaultEffortLabel" class="k-ai-model-menu__row-meta">{{ inlineEffortModel.defaultEffortLabel }}</span>
              <span class="k-ai-model-menu__row-tail">
                <Check v-if="!inlineEffortModel.effort" :size="12" :stroke-width="2" aria-hidden="true" />
              </span>
            </button>
            <button
              v-for="opt in inlineEffortModel.effortOptions"
              :key="opt.value"
              type="button"
              role="option"
              :aria-selected="inlineEffortModel.effort === opt.value"
              class="k-ai-model-menu__row"
              :class="{ 'is-selected': inlineEffortModel.effort === opt.value }"
              @click="chooseModelEffort(inlineEffortModel.id, opt.value)"
            >
              <span class="k-ai-model-menu__row-label">{{ opt.label }}</span>
              <span class="k-ai-model-menu__row-tail">
                <Check v-if="inlineEffortModel.effort === opt.value" :size="12" :stroke-width="2" aria-hidden="true" />
              </span>
            </button>
          </div>
        </template>

        <template v-else-if="inlineUsageOpen && hasUsage">
          <header class="k-ai-model-menu__subhead">
            <button
              type="button"
              class="k-ai-model-menu__back"
              aria-label="Back to model list"
              @click="inlineUsageOpen = false"
            >
              <ArrowLeft :size="12" :stroke-width="1.8" aria-hidden="true" />
            </button>
            <span class="k-ai-model-menu__subhead-title">Usage</span>
            <button
              type="button"
              class="k-ai-model-menu__refresh-btn k-ai-model-menu__subhead-refresh"
              aria-label="Refresh usage"
              title="Refresh usage"
              :disabled="usageRefreshing"
              :aria-busy="usageRefreshing || undefined"
              data-testid="agent-model-menu-inline-refresh-usage"
              @click.stop="emit('refresh-usage')"
            >
              <RefreshCw :size="12" :stroke-width="1.8" :class="{ 'k-ai-model-menu__spin': usageRefreshing }" aria-hidden="true" />
            </button>
          </header>
          <div class="k-ai-model-menu__usage-inline">
            <div v-for="group in usageGroups" :key="group.provider" class="k-ai-model-menu__usage-group">
              <div class="k-ai-model-menu__usage-group-title">{{ group.label }}</div>
              <div v-for="win in group.windows" :key="win.key" class="k-ai-model-menu__usage-row">
                <div class="k-ai-model-menu__usage-meta">
                  <div class="k-ai-model-menu__usage-label">{{ win.label }}</div>
                  <div
                    v-if="win.resetText"
                    class="k-ai-model-menu__usage-reset"
                    :class="{ 'is-danger': win.tone === 'danger' }"
                    :title="win.resetTime ? formatFullTimestamp(win.resetTime) : undefined"
                  >
                    {{ win.resetText }}
                  </div>
                </div>
                <div class="k-ai-model-menu__usage-right">
                  <span class="k-ai-model-menu__usage-pct" :class="`is-${win.tone}`">{{ win.percentText }}</span>
                  <svg
                    v-if="win.remainingPercent !== null"
                    class="k-ai-model-menu__usage-ring"
                    viewBox="0 0 20 20"
                    aria-hidden="true"
                  >
                    <circle class="k-ai-model-menu__usage-ring-track" cx="10" cy="10" :r="USAGE_RING_RADIUS" fill="none" stroke-width="2" />
                    <circle
                      class="k-ai-model-menu__usage-ring-arc"
                      :class="`is-${win.tone}`"
                      cx="10"
                      cy="10"
                      :r="USAGE_RING_RADIUS"
                      fill="none"
                      stroke-width="2"
                      stroke-linecap="round"
                      :stroke-dasharray="USAGE_RING_CIRCUMFERENCE.toFixed(2)"
                      :stroke-dashoffset="usageRingDashOffset(win.remainingPercent)"
                    />
                  </svg>
                </div>
              </div>
            </div>
          </div>
        </template>

        <template v-else>
          <div v-if="showAgentsSection" class="k-ai-model-menu__section">
            <div class="k-ai-model-menu__section-title">Agent</div>
            <div class="k-ai-model-menu__list" role="listbox" aria-label="Agents">
              <button
                v-for="ag in agents"
                :key="ag.name"
                type="button"
                role="option"
                :aria-selected="ag.name === selectedAgent"
                class="k-ai-model-menu__row"
                :class="{ 'is-selected': ag.name === selectedAgent }"
                data-testid="agent-menu-option"
                @mouseenter="clearHoverFlyouts"
                @click="chooseAgent(ag)"
              >
                <AIProviderBrandIcon :brand="ag.brand" :size="13" class="k-ai-model-menu__row-icon" />
                <span class="k-ai-model-menu__row-label">{{ ag.displayName }}</span>
                <span v-if="ag.defaultModelLabel || ag.runtimeType === 'Harness'" class="k-ai-model-menu__row-meta">
                  {{ ag.defaultModelLabel || 'Harness' }}
                </span>
                <span class="k-ai-model-menu__row-tail">
                  <Check v-if="ag.name === selectedAgent" :size="12" :stroke-width="2" aria-hidden="true" />
                </span>
              </button>
            </div>
          </div>

          <div v-if="showAgentsSection && showModelsSection" class="k-ai-model-menu__divider" />

          <div v-if="showModelsSection" class="k-ai-model-menu__section">
            <div class="k-ai-model-menu__section-title">
              <span>Model</span>
              <button
                v-if="hasUsage"
                type="button"
                class="k-ai-model-menu__refresh-btn"
                aria-label="Refresh usage"
                title="Refresh usage"
                :disabled="usageRefreshing"
                :aria-busy="usageRefreshing || undefined"
                data-testid="agent-model-menu-refresh-usage"
                @click.stop="emit('refresh-usage')"
              >
                <RefreshCw :size="12" :stroke-width="1.8" :class="{ 'k-ai-model-menu__spin': usageRefreshing }" aria-hidden="true" />
              </button>
            </div>
            <div class="k-ai-model-menu__list" role="listbox" aria-label="Models">
              <div
                v-for="m in models"
                :id="`${menuID}-model-${m.id}`"
                :key="m.id"
                class="k-ai-model-menu__model-wrap"
                :class="{ 'is-hovered': hoveredModelID === m.id }"
                @mouseenter="hoverModelRow(m)"
              >
                <button
                  type="button"
                  role="option"
                  :aria-selected="m.id === selectedModelID"
                  class="k-ai-model-menu__row k-ai-model-menu__row--model"
                  :class="{ 'is-selected': m.id === selectedModelID }"
                  data-testid="model-menu-option"
                  @click="chooseModel(m)"
                  @keydown.right.prevent="desktopViewport ? hoverModelRow(m) : openInlineEffort(m)"
                >
                  <AIProviderBrandIcon :brand="m.brand" :size="13" class="k-ai-model-menu__row-icon" />
                  <span class="k-ai-model-menu__row-label">{{ m.name }}</span>
                  <span class="k-ai-model-menu__row-meta">{{ modelEffortLabel(m) }}</span>
                  <span v-if="m.resetRequired" class="k-ai-model-menu__pill" title="Saved thinking effort is not supported by this model">
                    Reset
                  </span>
                  <span
                    v-if="m.ready === false"
                    class="k-ai-model-menu__pill k-ai-model-menu__pill--warning"
                    :title="m.statusMessage || 'Model is not ready'"
                  >
                    Not ready
                  </span>
                  <span class="k-ai-model-menu__row-tail">
                    <Check v-if="m.id === selectedModelID" :size="12" :stroke-width="2" aria-hidden="true" />
                  </span>
                </button>
                <button
                  v-if="m.effortOptions.length"
                  type="button"
                  class="k-ai-model-menu__effort-btn"
                  :aria-label="`Adjust thinking effort for ${m.name}`"
                  :title="`Thinking effort (${modelEffortLabel(m)})`"
                  data-testid="model-effort-submenu-trigger"
                  @mouseenter="hoverModelRow(m)"
                  @click.stop="desktopViewport ? hoverModelRow(m) : openInlineEffort(m)"
                >
                  <ChevronRight :size="12" :stroke-width="1.8" aria-hidden="true" />
                </button>
              </div>
            </div>
          </div>

          <div v-if="saveError" class="k-ai-model-menu__panel-error" role="alert">
            <span>{{ saveError }}</span>
            <button type="button" class="k-ai-model-menu__retry" :disabled="saving" @click="emit('retry')">Retry</button>
          </div>

          <template v-if="hasUsage">
            <div class="k-ai-model-menu__divider" />
            <button
              :id="`${menuID}-usage-trigger`"
              type="button"
              class="k-ai-model-menu__footer"
              :class="{ 'is-hovered': usageHovered && desktopViewport && usageFlyoutVisible }"
              aria-haspopup="true"
              :aria-expanded="desktopViewport ? (usageHovered && usageFlyoutVisible) : inlineUsageOpen"
              :aria-controls="desktopViewport && usageHovered && usageFlyoutVisible ? usageFlyoutID : undefined"
              data-testid="agent-model-menu-usage-trigger"
              @mouseenter="hoverUsageRow"
              @click="openUsageView"
              @keydown.right.prevent="openUsageView"
            >
              <Gauge
                :size="13"
                :stroke-width="1.8"
                class="k-ai-model-menu__row-icon"
                :class="menuUsageTone !== 'healthy' ? `is-${menuUsageTone}` : undefined"
                aria-hidden="true"
              />
              <span class="k-ai-model-menu__row-label">View Usage</span>
              <ChevronRight :size="12" :stroke-width="1.8" class="k-ai-model-menu__row-tail" aria-hidden="true" />
            </button>
          </template>

          <template v-if="configureLabel">
            <div class="k-ai-model-menu__divider" />
            <button
              type="button"
              class="k-ai-model-menu__footer"
              data-testid="agent-model-menu-configure"
              @mouseenter="clearHoverFlyouts"
              @click="handleConfigure"
            >
              <SlidersHorizontal :size="12" :stroke-width="1.75" class="k-ai-model-menu__row-icon" aria-hidden="true" />
              <span class="k-ai-model-menu__row-label">{{ configureLabel }}</span>
              <ChevronRight :size="12" :stroke-width="1.8" class="k-ai-model-menu__row-tail" aria-hidden="true" />
            </button>
          </template>
        </template>
      </section>

      <aside
        v-if="open && submenuVisible && flyoutModel"
        :id="submenuID"
        ref="submenuRef"
        class="k-ai-model-menu__submenu"
        :style="submenuStyle"
        role="listbox"
        :aria-label="`Thinking effort for ${flyoutModel.name}`"
        data-testid="thinking-effort-submenu"
        @mouseenter="cancelSubmenuClose"
        @mouseleave="scheduleSubmenuClose"
      >
        <div class="k-ai-model-menu__submenu-head">
          <span>Thinking effort</span>
          <span
            class="k-ai-model-menu__info"
            :title="flyoutModel.defaultEffortLabel ? `Model CR default: ${flyoutModel.defaultEffortLabel}` : 'Controls how deeply this model reasons before responding.'"
          >
            <Info :size="12" :stroke-width="1.75" aria-hidden="true" />
          </span>
        </div>
        <button
          type="button"
          role="option"
          :aria-selected="!flyoutModel.effort"
          class="k-ai-model-menu__row"
          :class="{ 'is-selected': !flyoutModel.effort }"
          data-testid="thinking-effort-option-default"
          @click="chooseModelEffort(flyoutModel.id, '')"
        >
          <span class="k-ai-model-menu__row-label">Model default</span>
          <span v-if="flyoutModel.defaultEffortLabel" class="k-ai-model-menu__row-meta">{{ flyoutModel.defaultEffortLabel }}</span>
          <span class="k-ai-model-menu__row-tail">
            <Check v-if="!flyoutModel.effort" :size="12" :stroke-width="2" aria-hidden="true" />
          </span>
        </button>
        <button
          v-for="opt in flyoutModel.effortOptions"
          :key="opt.value"
          type="button"
          role="option"
          :aria-selected="flyoutModel.effort === opt.value"
          class="k-ai-model-menu__row"
          :class="{ 'is-selected': flyoutModel.effort === opt.value }"
          :data-testid="`thinking-effort-option-${opt.value}`"
          @click="chooseModelEffort(flyoutModel.id, opt.value)"
        >
          <span class="k-ai-model-menu__row-label">{{ opt.label }}</span>
          <span class="k-ai-model-menu__row-tail">
            <Check v-if="flyoutModel.effort === opt.value" :size="12" :stroke-width="2" aria-hidden="true" />
          </span>
        </button>
      </aside>
      <aside
        v-if="open && usageFlyoutVisible && usageHovered && hasUsage && !inlineUsageOpen && !inlineEffortModel"
        :id="usageFlyoutID"
        ref="usageFlyoutRef"
        class="k-ai-model-menu__usage-panel"
        :style="usageFlyoutStyle"
        role="region"
        aria-label="Usage"
        data-testid="agent-model-menu-usage-panel"
        @mouseenter="cancelSubmenuClose"
        @mouseleave="scheduleSubmenuClose"
      >
        <div class="k-ai-model-menu__usage-title">Usage</div>
        <div v-for="group in usageGroups" :key="group.provider" class="k-ai-model-menu__usage-group">
          <div class="k-ai-model-menu__usage-group-title">{{ group.label }}</div>
          <div v-for="win in group.windows" :key="win.key" class="k-ai-model-menu__usage-row">
            <div class="k-ai-model-menu__usage-meta">
              <div class="k-ai-model-menu__usage-label">{{ win.label }}</div>
              <div
                v-if="win.resetText"
                class="k-ai-model-menu__usage-reset"
                :class="{ 'is-danger': win.tone === 'danger' }"
                :title="win.resetTime ? formatFullTimestamp(win.resetTime) : undefined"
              >
                {{ win.resetText }}
              </div>
            </div>
            <div class="k-ai-model-menu__usage-right">
              <span class="k-ai-model-menu__usage-pct" :class="`is-${win.tone}`">{{ win.percentText }}</span>
              <svg
                v-if="win.remainingPercent !== null"
                class="k-ai-model-menu__usage-ring"
                viewBox="0 0 20 20"
                aria-hidden="true"
              >
                <circle class="k-ai-model-menu__usage-ring-track" cx="10" cy="10" :r="USAGE_RING_RADIUS" fill="none" stroke-width="2" />
                <circle
                  class="k-ai-model-menu__usage-ring-arc"
                  :class="`is-${win.tone}`"
                  cx="10"
                  cy="10"
                  :r="USAGE_RING_RADIUS"
                  fill="none"
                  stroke-width="2"
                  stroke-linecap="round"
                  :stroke-dasharray="USAGE_RING_CIRCUMFERENCE.toFixed(2)"
                  :stroke-dashoffset="usageRingDashOffset(win.remainingPercent)"
                />
              </svg>
            </div>
          </div>
        </div>
      </aside>
    </Teleport>
  </div>
</template>
