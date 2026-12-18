<!--
  FormSelect owns its accessible combobox behavior and composes the shared
  k-input/k-menu recipes. Its teleported panel carries a generic PortalKit
  scope class because it is rendered outside the component root.
-->
<script setup lang="ts">
import { usePopupHosting } from './useAnchoredPopover'
import { Check, ChevronDown } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, onDeactivated, onMounted, ref, useId, watch } from 'vue'

export interface FormSelectOption {
  value: string
  label: string
  disabled?: boolean
}

const props = withDefaults(defineProps<{
  modelValue: string
  options: readonly FormSelectOption[]
  placeholder?: string
  disabled?: boolean
  required?: boolean
  invalid?: boolean
  errorMessage?: string
  describedby?: string
  labelledby?: string
  ariaLabel?: string
  compact?: boolean
  name?: string
  id?: string
  size?: 'md' | 'sm'
  /** Force elevated stacking above fullscreen surfaces when teleported to body. */
  overFullscreen?: boolean
}>(), {
  placeholder: 'Select an option',
  disabled: false,
  required: false,
  invalid: false,
  errorMessage: '',
  describedby: undefined,
  labelledby: undefined,
  ariaLabel: undefined,
  compact: false,
  name: undefined,
  id: undefined,
  size: 'md',
  overFullscreen: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
}>()


const instanceID = useId()
const triggerID = computed(() => props.id || `form-select-${instanceID}`)
const listboxID = computed(() => `${triggerID.value}-listbox`)
const valueID = computed(() => `${triggerID.value}-value`)
const errorID = computed(() => `${triggerID.value}-error`)
const ariaLabelID = computed(() => `${triggerID.value}-aria-label`)
const accessibleDescribedby = computed(() => [props.describedby, props.invalid && props.errorMessage ? errorID.value : ''].filter(Boolean).join(' '))
const accessibleLabelledby = computed(() => {
  if (props.ariaLabel) return `${ariaLabelID.value} ${valueID.value}`
  return props.labelledby ? `${props.labelledby} ${valueID.value}` : undefined
})
const optionID = (index: number): string => `${listboxID.value}-option-${index}`

const root = ref<HTMLElement | null>(null)
const trigger = ref<HTMLButtonElement | null>(null)
const { host: popupHost, modalPopover, reset: resetPopupHost, promote: promotePopup } = usePopupHosting(trigger)
const nativeLabelID = ref('')
const OVER_FULLSCREEN_SELECTOR = '.k-fullscreen, :fullscreen, [data-k-portal-layer="fullscreen"]'
const panel = ref<HTMLElement | null>(null)
const open = ref(false)
const isOverFullscreen = ref(false)
const activeIndex = ref(-1)
const panelStyle = ref<Record<string, string>>({})

const selectedOption = computed(() => props.options.find(option => option.value === props.modelValue))
const selectedLabel = computed(() => selectedOption.value?.label || props.modelValue || props.placeholder)
const activeDescendant = computed(() => open.value && activeIndex.value >= 0
  ? optionID(activeIndex.value)
  : undefined)

function isSelectable(index: number): boolean {
  const option = props.options[index]
  return !!option && !option.disabled
}

function firstSelectableIndex(): number {
  return props.options.findIndex(option => !option.disabled)
}

function lastSelectableIndex(): number {
  for (let index = props.options.length - 1; index >= 0; index -= 1) {
    if (isSelectable(index)) return index
  }
  return -1
}

function setInitialActive(): void {
  const selectedIndex = props.options.findIndex(option => option.value === props.modelValue)
  activeIndex.value = selectedIndex >= 0 && isSelectable(selectedIndex)
    ? selectedIndex
    : firstSelectableIndex()
}

function updatePanelPosition(): void {
  const anchor = trigger.value
  if (!anchor || typeof window === 'undefined') return

  const rect = anchor.getBoundingClientRect()
  const documentElement = typeof document !== 'undefined' ? document.documentElement : undefined
  const viewportWidth = window.innerWidth || documentElement?.clientWidth || 0
  const viewportHeight = window.innerHeight || documentElement?.clientHeight || 0
  const gap = 6
  const edge = 8
  const width = Math.min(
    Math.max(rect.width, props.compact ? 84 : 200),
    Math.max(viewportWidth - edge * 2, 0),
  )
  const left = Math.min(
    Math.max(rect.left, edge),
    Math.max(viewportWidth - width - edge, edge),
  )
  const roomBelow = viewportHeight - rect.bottom - gap - edge
  const roomAbove = rect.top - gap - edge
  const opensAbove = roomBelow < 220 && roomAbove > roomBelow
  const availableHeight = Math.min(320, Math.max(opensAbove ? roomAbove : roomBelow, 0))

  panelStyle.value = opensAbove
    ? {
        position: 'fixed',
        bottom: `${Math.max(viewportHeight - rect.top + gap, edge)}px`,
        left: `${left}px`,
        width: `${width}px`,
        maxHeight: `${availableHeight}px`,
      }
    : {
        position: 'fixed',
        top: `${Math.max(rect.bottom + gap, edge)}px`,
        left: `${left}px`,
        width: `${width}px`,
        maxHeight: `${availableHeight}px`,
      }
}

function scrollActiveOption(): void {
  if (activeIndex.value < 0 || typeof document === 'undefined') return
  nextTick(() => {
    document.getElementById(optionID(activeIndex.value))?.scrollIntoView?.({ block: 'nearest' })
  })
}

async function openSelect(): Promise<void> {
  if (open.value || props.disabled) return
  const label = !props.labelledby ? trigger.value?.labels?.[0] : undefined
  if (label && !label.id) label.id = `${triggerID.value}-native-label`
  nativeLabelID.value = label?.id || ''
  isOverFullscreen.value = props.overFullscreen || !!trigger.value?.closest(OVER_FULLSCREEN_SELECTOR)
  setInitialActive()
  resetPopupHost()
  open.value = true
  await nextTick()
  if (!open.value) return
  if (!promotePopup(panel.value)) await nextTick()
  if (!open.value) return
  updatePanelPosition()
  scrollActiveOption()
}

function closeSelect(restoreFocus = false): void {
  if (!open.value) return
  open.value = false
  if (restoreFocus) nextTick(() => trigger.value?.focus())
}

function toggleSelect(): void {
  if (open.value) closeSelect()
  else void openSelect()
}

function selectOption(option: FormSelectOption): void {
  if (props.disabled || option.disabled) return
  emit('update:modelValue', option.value)
  closeSelect(true)
}

function moveActive(delta: 1 | -1): void {
  const count = props.options.length
  if (count === 0) return

  let index = activeIndex.value
  for (let attempts = 0; attempts < count; attempts += 1) {
    index = (index + delta + count) % count
    if (isSelectable(index)) {
      activeIndex.value = index
      scrollActiveOption()
      return
    }
  }
}

function selectActive(): void {
  if (activeIndex.value < 0) return
  const option = props.options[activeIndex.value]
  if (option) selectOption(option)
}

function onKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.key === 'Tab') {
    if (open.value) closeSelect()
    return
  }
  if (event.altKey && !event.shiftKey && !event.ctrlKey && !event.metaKey) {
    if (event.key === 'ArrowDown' && !open.value) {
      event.preventDefault()
      void openSelect()
    } else if (event.key === 'ArrowUp' && open.value) {
      event.preventDefault()
      closeSelect(true)
    }
    return
  }
  if (event.shiftKey || event.ctrlKey || event.altKey || event.metaKey) return
  if (event.key === 'Escape') {
    if (!open.value) return
    event.preventDefault()
    event.stopPropagation()
    closeSelect(true)
    return
  }
  if (!open.value) {
    if (event.key !== 'Enter' && event.key !== ' ' && event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
    event.preventDefault()
    void openSelect()
    return
  }

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveActive(1)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveActive(-1)
  } else if (event.key === 'Home') {
    event.preventDefault()
    event.stopPropagation()
    activeIndex.value = firstSelectableIndex()
    scrollActiveOption()
  } else if (event.key === 'End') {
    event.preventDefault()
    event.stopPropagation()
    activeIndex.value = lastSelectableIndex()
    scrollActiveOption()
  } else if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    selectActive()
  }
}

function onDocumentPointerDown(event: Event): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (root.value?.contains(target) || panel.value?.contains(target))) return
  closeSelect()
}

function onDocumentFocusIn(event: FocusEvent): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (root.value?.contains(target) || panel.value?.contains(target))) return
  closeSelect()
}

function onViewportChange(): void {
  if (open.value) updatePanelPosition()
}

function focus(): void {
  trigger.value?.focus()
}

defineExpose({ focus })

watch(() => props.options.map(option => ({ value: option.value, disabled: option.disabled })), (options, previous) => {
  if (!open.value) return
  const activeValue = previous[activeIndex.value]?.value
  const retained = activeValue === undefined ? -1 : options.findIndex(option => option.value === activeValue && !option.disabled)
  if (retained < 0) setInitialActive()
  else activeIndex.value = retained
  scrollActiveOption()
})

watch(() => props.modelValue, () => {
  if (open.value) setInitialActive()
})

watch(() => props.disabled, disabled => {
  if (disabled && open.value) closeSelect()
})

onMounted(() => {
  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('pointerdown', onDocumentPointerDown, true)
    document.addEventListener('focusin', onDocumentFocusIn)
  }
  if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
    window.addEventListener('resize', onViewportChange)
    window.addEventListener('scroll', onViewportChange, true)
  }
})

onDeactivated(() => closeSelect())

onBeforeUnmount(() => {
  if (typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
    document.removeEventListener('pointerdown', onDocumentPointerDown, true)
    document.removeEventListener('focusin', onDocumentFocusIn)
  }
  if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
    window.removeEventListener('resize', onViewportChange)
    window.removeEventListener('scroll', onViewportChange, true)
  }
})
</script>

<template>
  <div
    ref="root"
    class="k-form-select"
    :class="{ 'is-open': open, 'is-disabled': disabled, 'is-invalid': invalid, 'k-form-select--sm': size === 'sm', 'k-form-select--compact': compact }"
    data-form-select
  >
    <span
      v-if="ariaLabel"
      :id="ariaLabelID"
      style="position:absolute;block-size:1px;inline-size:1px;overflow:hidden;clip:rect(0 0 0 0);clip-path:inset(50%);white-space:nowrap;"
    >{{ ariaLabel }}</span>
    <button
      :id="triggerID"
      ref="trigger"
      class="k-input k-form-select__trigger"
      type="button"
      role="combobox"
      data-form-select-trigger
      :disabled="disabled"
      :aria-controls="listboxID"
      :aria-expanded="open ? 'true' : 'false'"
      aria-haspopup="listbox"
      :aria-activedescendant="activeDescendant"
      :aria-describedby="accessibleDescribedby || undefined"
      :aria-labelledby="accessibleLabelledby"
      :aria-required="required ? 'true' : undefined"
      :aria-invalid="invalid ? 'true' : undefined"
      @click="toggleSelect"
      @keydown="onKeydown"
    >
      <span :id="valueID" class="k-form-select__value" :class="{ 'is-placeholder': !modelValue }">{{ selectedLabel }}</span>
      <ChevronDown class="k-form-select__chevron" :size="size === 'sm' ? 13 : 15" :stroke-width="1.75" aria-hidden="true" />
    </button>
    <p v-if="invalid && errorMessage" :id="errorID" class="k-form-select__error">
      <span>{{ errorMessage }}</span>
    </p>
    <input
      v-if="name"
      class="k-form-select__value-input"
      type="hidden"
      :name="name"
      :value="modelValue"
      :required="required || undefined"
      :disabled="disabled || undefined"
    >

    <!-- Open the enclosing dialog before opening the select. A native modal
         makes content outside the dialog inert. -->
    <Teleport v-if="open" :to="popupHost">
      <div
        ref="panel"
        class="k-menu k-form-select__panel k-form-select__portal"
        :class="{ 'k-portal--over-fullscreen': isOverFullscreen, 'k-form-select__panel--compact': compact }"
        :style="[modalPopover ? { inset: 'auto', margin: '0' } : {}, panelStyle]"
        :popover="modalPopover ? 'manual' : undefined"
        role="listbox"
        :id="listboxID"
        :aria-label="ariaLabel || undefined"
        :aria-labelledby="!ariaLabel ? (accessibleLabelledby || nativeLabelID || valueID) : undefined"
        @keydown="onKeydown"
      >
        <button
          v-for="(option, index) in options"
          :id="optionID(index)"
          :key="option.value"
          class="k-menu-item k-form-select__option"
          :class="{ 'is-selected': option.value === modelValue, 'is-active': index === activeIndex }"
          type="button"
          role="option"
          :aria-selected="option.value === modelValue ? 'true' : 'false'"
          :aria-disabled="option.disabled ? 'true' : undefined"
          :disabled="option.disabled"
          tabindex="-1"
          @mouseenter="!option.disabled && (activeIndex = index)"
          @mousedown.prevent
          @click="selectOption(option)"
        >
          <span class="k-form-select__option-label">{{ option.label }}</span>
          <Check v-if="option.value === modelValue" class="k-form-select__check" :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <p v-if="!options.length" class="k-form-select__empty" role="status">{{ placeholder }}</p>
      </div>
    </Teleport>
  </div>
</template>
