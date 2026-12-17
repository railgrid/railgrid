<script setup lang="ts">
// The modal a metering form is edited in. Closing it with unsaved changes
// asks first; the form stays mounted behind the question.
import ModalDialog from '@/portalkit/ModalDialog.vue'
import { nextTick, onMounted, ref, useId } from 'vue'
import { TriangleAlert, X } from 'lucide-vue-next'

const props = defineProps<{ title: string; busy: boolean; dirty: boolean }>()
const emit = defineEmits<{ close: [] }>()

const discard = ref(false)
const titleId = useId()
const discardTitleId = useId()
const discardMessageId = useId()
const bodyEl = ref<HTMLElement | null>(null)
const keepEditingButton = ref<HTMLButtonElement | null>(null)
let dismissalTrigger: HTMLElement | null = null

function focusInitialControl(): void {
  const root = bodyEl.value
  if (!root) return
  const target = root.querySelector<HTMLElement>('[data-initial-focus]')
    ?? root.querySelector<HTMLElement>('input:not([disabled]), textarea:not([disabled]), select:not([disabled]), button:not([disabled])')
  target?.focus({ preventScroll: true })
}

onMounted(() => {
  void nextTick(() => focusInitialControl())
})

function requestClose(): void {
  if (props.busy) return
  if (discard.value) { keepEditing(); return }
  if (props.dirty) {
    dismissalTrigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
    discard.value = true
    void nextTick(() => keepEditingButton.value?.focus())
  } else emit('close')
}

function keepEditing(): void {
  discard.value = false
  void nextTick(() => { if (dismissalTrigger?.isConnected) dismissalTrigger.focus() })
}
</script>

<template>
  <ModalDialog
    :open="true"
    :size="discard ? 'md' : 'lg'"
    :panel-class="discard ? 'k-modal--confirm metering-dialog metering-dialog--confirm' : 'metering-dialog'"
    :danger="discard"
    :role="discard ? 'alertdialog' : 'dialog'"
    :aria-labelledby="discard ? discardTitleId : titleId"
    :aria-describedby="discard ? discardMessageId : undefined"
    :busy="busy"
    @close="requestClose"
  >
    <template #header>
      <div v-show="discard" class="k-modal__head-main">
        <span class="k-modal__icon" aria-hidden="true"><TriangleAlert :stroke-width="1.9" /></span>
        <h2 :id="discardTitleId" class="k-modal__title">Discard unsaved changes?</h2>
      </div>
      <div v-show="!discard" class="min-w-0">
        <h2 :id="titleId" class="text-lg font-semibold text-text-primary">{{ title }}</h2>
        <slot name="context" />
      </div>
      <button v-show="!discard" type="button" class="k-btn k-btn--text shrink-0 p-2" aria-label="Close editor" :disabled="busy" @click="requestClose"><X class="h-4 w-4" /></button>
    </template>

    <div v-if="discard" :id="discardMessageId" class="text-sm text-text-secondary">
      Your changes to “{{ title }}” haven’t been saved. Discarding them cannot be undone.
    </div>
    <!-- Keep the form mounted so dismissing confirmation retains fields and scroll. -->
    <div ref="bodyEl" v-show="!discard" class="metering-dialog__body"><slot /></div>

    <template #footer>
      <button v-show="discard" ref="keepEditingButton" type="button" class="k-btn k-btn--ghost metering-dialog__confirm-button" @click="keepEditing">Keep editing</button>
      <button v-show="discard" type="button" class="k-btn k-btn--danger-solid metering-dialog__confirm-button" @click="emit('close')">Discard changes</button>
      <button v-show="!discard" type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="requestClose">Cancel</button>
      <span v-show="!discard" class="contents"><slot name="submit" /></span>
    </template>
  </ModalDialog>
</template>

<style scoped>
.metering-dialog__body { min-height: 0; }
@media (max-width: 640px) {
  :deep(.metering-dialog__confirm-button) { min-height: 44px; }
}
</style>
