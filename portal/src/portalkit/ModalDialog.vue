<!--
  Shared accessible modal dialog primitive built on native <dialog> top-layer
  semantics and Violet Circuit light/dark shadow & blur tokens.
  Uses relative imports only so exported add-on scaffolds stay self-contained.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { containModalTab } from './modal-focus'
import { resolveModalPanelClasses, useInjectedModalPanelClass } from './modal-scope'

defineOptions({ inheritAttrs: false })

const props = withDefaults(defineProps<{
  open: boolean
  title?: string
  description?: string
  role?: 'dialog' | 'alertdialog'
  size?: 'sm' | 'md' | 'lg'
  panelClass?: string
  busy?: boolean
  dismissible?: boolean
  danger?: boolean
  ariaLabel?: string
  ariaLabelledby?: string
  ariaDescribedby?: string
  teleportTo?: string | false
  restoreFocusOnClose?: boolean
}>(), {
  title: '',
  description: '',
  role: 'dialog',
  size: 'md',
  panelClass: '',
  busy: false,
  dismissible: true,
  danger: false,
  ariaLabel: undefined,
  ariaLabelledby: undefined,
  ariaDescribedby: undefined,
  teleportTo: 'body',
  restoreFocusOnClose: true,
})

const emit = defineEmits<{
  close: []
  'update:open': [value: boolean]
}>()

const instanceID = useId()
const generatedTitleID = `k-modal-title-${instanceID}`
const generatedDescID = `k-modal-desc-${instanceID}`

const dialogRef = ref<HTMLDialogElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
let previousFocus: HTMLElement | null = null
let composing = false

const injectedPanelClass = useInjectedModalPanelClass()
const effectivePanelClasses = computed(() => resolveModalPanelClasses(injectedPanelClass, props.panelClass))
const effectiveTitleID = computed(() => props.ariaLabelledby || (props.title ? generatedTitleID : undefined))
const effectiveDescID = computed(() => props.ariaDescribedby || (props.description ? generatedDescID : undefined))
const sizeClass = computed(() => {
  if (props.size === 'sm') return 'k-modal--sm'
  if (props.size === 'lg') return 'k-modal--lg'
  return 'k-modal--md'
})

function requestClose(): void {
  if (props.busy || !props.dismissible) return
  emit('update:open', false)
  emit('close')
}

function onCancel(event: Event): void {
  event.preventDefault()
  if (composing) return
  requestClose()
}

function onKeydown(event: KeyboardEvent): void {
  if (event.defaultPrevented) return
  if (event.key === 'Escape') {
    if (composing || event.isComposing || event.keyCode === 229) return
    event.preventDefault()
    event.stopPropagation()
    requestClose()
  }
}

function restoreFocus(): void {
  if (!props.restoreFocusOnClose) {
    previousFocus = null
    return
  }
  const target = previousFocus
  previousFocus = null
  if (target && target.isConnected) {
    target.focus()
  }
}

watch(() => props.open, async (isOpen, wasOpen) => {
  if (isOpen && !wasOpen) {
    previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null
    await nextTick()
    if (!props.open) return
    if (dialogRef.value && !dialogRef.value.open && typeof dialogRef.value.showModal === 'function') {
      dialogRef.value.showModal()
    }
  } else if (!isOpen && wasOpen) {
    composing = false
    if (dialogRef.value?.open && typeof dialogRef.value.close === 'function') {
      dialogRef.value.close()
    }
    restoreFocus()
  }
}, { immediate: true })

onBeforeUnmount(() => {
  composing = false
  if (dialogRef.value?.open && typeof dialogRef.value.close === 'function') {
    dialogRef.value.close()
  }
  if (props.open) restoreFocus()
})

defineExpose({
  dialogRef,
  panelRef,
})
</script>

<template>
  <Teleport :to="teleportTo || 'body'" :disabled="teleportTo === false">
    <dialog
      v-if="open"
      ref="dialogRef"
      v-bind="$attrs"
      class="k-modal-overlay"
      :role="role"
      aria-modal="true"
      :aria-busy="busy || undefined"
      :aria-label="ariaLabel"
      :aria-labelledby="effectiveTitleID"
      :aria-describedby="effectiveDescID"
      @compositionstart="composing = true"
      @compositionend="composing = false"
      @cancel="onCancel"
      @keydown="containModalTab"
      @click.self="requestClose"
    >
      <div
        ref="panelRef"
        class="k-modal k-modal--framed"
        :class="[sizeClass, ...effectivePanelClasses, { 'k-modal--danger': danger }]"
        @keydown="onKeydown"
      >
        <header v-if="$slots.header || title || description" class="k-modal__head">
          <slot name="header" :title-id="effectiveTitleID" :desc-id="effectiveDescID">
            <div class="k-modal__head-main">
              <span v-if="$slots.icon" class="k-modal__icon" aria-hidden="true">
                <slot name="icon" />
              </span>
              <div>
                <h2 v-if="title" :id="effectiveTitleID" class="k-modal__title">{{ title }}</h2>
                <p v-if="description" :id="effectiveDescID" class="k-modal__subtitle">{{ description }}</p>
              </div>
            </div>
            <slot name="header-extra" />
          </slot>
        </header>
        <div class="k-modal__body">
          <slot />
        </div>
        <footer v-if="$slots.footer" class="k-modal__foot">
          <slot name="footer" />
        </footer>
      </div>
    </dialog>
  </Teleport>
</template>
