<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { nextTick, ref, useId, watch } from 'vue'
import { ArrowLeft, X } from 'lucide-vue-next'
import { containModalTab } from '../portalkit/modal-focus'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import CopyValue from './CopyValue.vue'

const props = withDefaults(defineProps<{
  open: boolean
  title?: string
  url: string
  copyLabel?: string
  accessNotice?: string
  activeView?: 'main' | 'subview'
  subviewTitle?: string
}>(), {
  title: 'Share',
  copyLabel: 'Copy link',
  accessNotice: 'Workspace membership decides access. Sharing this link does not grant access to people outside this workspace.',
  activeView: 'main',
  subviewTitle: 'Preview',
})

const emit = defineEmits<{
  close: []
  back: []
}>()

ensureRailgridUIStyles()

const dialogRef = ref<HTMLDialogElement | null>(null)
const closeBtnRef = ref<HTMLButtonElement | null>(null)
const titleId = `k-share-title-${useId()}`
let previousFocus: HTMLElement | null = null

watch(() => props.open, async isOpen => {
  await nextTick()
  const dialog = dialogRef.value
  if (!dialog) return
  if (isOpen) {
    previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
    if (!dialog.open && typeof dialog.showModal === 'function') dialog.showModal()
    closeBtnRef.value?.focus()
  } else {
    if (dialog.open && typeof dialog.close === 'function') dialog.close()
    previousFocus?.focus()
    previousFocus = null
  }
}, { immediate: true })

function handleCancel(event: Event): void {
  event.preventDefault()
  if (props.activeView === 'subview') emit('back')
  else emit('close')
}

function onBackdropClick(event: MouseEvent): void {
  if (event.target === dialogRef.value) emit('close')
}
</script>

<template>
  <dialog
    ref="dialogRef"
    class="k-modal-overlay"
    :aria-labelledby="titleId"
    aria-modal="true"
    @cancel="handleCancel"
    @click="onBackdropClick"
    @keydown="containModalTab"
  >
    <div v-if="open" class="k-modal k-share-dialog">
      <div class="k-share-dialog__header">
        <div class="k-share-dialog__title-row">
          <button
            v-if="activeView === 'subview'"
            type="button"
            class="k-icon-action"
            aria-label="Back to share settings"
            @click="emit('back')"
          >
            <ArrowLeft :size="16" :stroke-width="2" aria-hidden="true" />
          </button>
          <h2 :id="titleId" class="k-modal__title">{{ activeView === 'subview' ? subviewTitle : title }}</h2>
        </div>
        <button
          ref="closeBtnRef"
          type="button"
          class="k-icon-action"
          aria-label="Close share dialog"
          @click="emit('close')"
        >
          <X :size="16" :stroke-width="2" aria-hidden="true" />
        </button>
      </div>

      <template v-if="activeView === 'subview'">
        <slot name="subview" />
      </template>
      <template v-else>
        <p class="k-share-dialog__notice">{{ accessNotice }}</p>
        <div class="k-share-dialog__link-row">
          <span class="k-eyebrow">Link</span>
          <CopyValue :value="url" :label="copyLabel" select-all />
        </div>
        <slot />
      </template>
    </div>
  </dialog>
</template>
