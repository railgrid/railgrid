<script setup lang="ts">
import { Pencil } from 'lucide-vue-next'
import { nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { ensureAgentUIStyles } from './styles'
import ModalDialog from '../portalkit/ModalDialog.vue'

const props = withDefaults(defineProps<{
  title: string
  busy: boolean
  error: string
  heading?: string
  inputLabel?: string
  overlayTarget?: string
}>(), { heading: 'Rename chat', inputLabel: 'Chat title', overlayTarget: 'body' })
const emit = defineEmits<{ save: [title: string]; close: [] }>()
ensureAgentUIStyles()
const value = ref(props.title)
const input = ref<HTMLInputElement | null>(null)
const composing = ref(false)
const id = useId()
watch(
  () => props.title,
  (nextTitle) => {
    if (!props.busy) value.value = nextTitle
  },
)
function close(): void {
  if (props.busy) return
  composing.value = false
  emit('close')
}
function save(): void {
  if (!composing.value && !props.busy && value.value.trim()) emit('save', value.value.trim())
}
onMounted(() => {
  void nextTick(() => { input.value?.focus(); input.value?.select() })
})
onBeforeUnmount(() => {
  composing.value = false
})
</script>

<template>
  <ModalDialog
    :open="true"
    size="sm"
    :busy="busy"
    :dismissible="!composing"
    :teleport-to="overlayTarget"
    :aria-labelledby="`${id}-title`"
    @close="close"
  >
    <template #header>
      <div class="k-modal__head-main">
        <span class="k-ai-dialog__icon" aria-hidden="true"><Pencil :size="18" :stroke-width="1.9" /></span>
        <h2 :id="`${id}-title`" class="k-ai-dialog__title">{{ heading }}</h2>
      </div>
    </template>
    <form class="k-ai-dialog__body" @submit.prevent="save">
      <label :for="`${id}-input`" class="k-ai-dialog__label">{{ inputLabel }}</label>
      <input :id="`${id}-input`" ref="input" v-model="value" class="k-input" maxlength="253" required :readonly="busy" :aria-invalid="error ? true : undefined" :aria-describedby="error ? `${id}-error` : undefined" @compositionstart="composing = true" @compositionend="composing = false" />
      <p v-if="error" :id="`${id}-error`" class="k-ai-dialog__error" role="alert">{{ error }}</p>
      <div class="k-modal__actions">
        <button class="k-btn k-btn--ghost" type="button" :disabled="busy" @click="close">Cancel</button>
        <button class="k-btn k-btn--primary" type="submit" :disabled="busy || !value.trim()">{{ busy ? 'Saving…' : 'Save' }}</button>
      </div>
    </form>
  </ModalDialog>
</template>
