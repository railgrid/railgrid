<script setup lang="ts">
import { Pencil } from 'lucide-vue-next'
import { nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { ensureAgentUIStyles } from './styles'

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
const dialog = ref<HTMLElement | null>(null)
const composing = ref(false)
const id = useId()
let previousFocus: HTMLElement | null = null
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
function activeWithin(root: HTMLElement): Element | null {
  const rootNode = root.getRootNode()
  return rootNode instanceof ShadowRoot ? rootNode.activeElement : document.activeElement
}
function onDocumentKeydown(event: KeyboardEvent): void {
  // Escape may dismiss an IME candidate rather than the dialog.
  if (composing.value || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
  } else if (event.key === 'Tab') {
    const root = dialog.value
    if (!root) return
    const items = Array.from(
      root.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), [tabindex]:not([tabindex="-1"])'),
    ).filter((el) => !el.closest('[inert], [hidden], [aria-hidden="true"]'))
    if (!items.length) {
      event.preventDefault()
      root.focus()
      return
    }
    const active = activeWithin(root)
    const first = items[0]
    const last = items[items.length - 1]
    if (event.shiftKey) {
      if (!active || !root.contains(active) || active === root || active === first) {
        event.preventDefault()
        last?.focus()
      }
    } else if (!active || !root.contains(active) || active === last) {
      event.preventDefault()
      first?.focus()
    }
  }
}
onMounted(() => {
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  document.addEventListener('keydown', onDocumentKeydown, true)
  void nextTick(() => { input.value?.focus(); input.value?.select() })
})
onBeforeUnmount(() => {
  document.removeEventListener('keydown', onDocumentKeydown, true)
  composing.value = false
  const target = previousFocus
  void nextTick(() => { if (target?.isConnected) target.focus() })
})
</script>

<template>
  <Teleport :to="overlayTarget">
    <div class="k-ai-dialog__overlay" @click.self="close">
      <form ref="dialog" class="k-ai-dialog" role="dialog" aria-modal="true" tabindex="-1" :aria-labelledby="`${id}-title`" :aria-busy="busy || undefined" @submit.prevent="save">
        <div class="k-ai-dialog__head"><span class="k-ai-dialog__icon" aria-hidden="true"><Pencil :size="18" :stroke-width="1.9" /></span><h2 :id="`${id}-title`" class="k-ai-dialog__title">{{ heading }}</h2></div>
        <div class="k-ai-dialog__body">
          <label :for="`${id}-input`" class="k-ai-dialog__label">{{ inputLabel }}</label>
          <input :id="`${id}-input`" ref="input" v-model="value" class="k-ai-dialog__input" maxlength="253" required :readonly="busy" :aria-invalid="error ? true : undefined" :aria-describedby="error ? `${id}-error` : undefined" @compositionstart="composing = true" @compositionend="composing = false" />
          <p v-if="error" :id="`${id}-error`" class="k-ai-dialog__error" role="alert">{{ error }}</p>
        </div>
        <div class="k-ai-dialog__foot">
          <button class="k-ai-dialog__btn" type="button" :disabled="busy" @click="close">Cancel</button>
          <button class="k-ai-dialog__btn k-ai-dialog__btn--confirm" type="submit" :disabled="busy || !value.trim()">{{ busy ? 'Saving…' : 'Save' }}</button>
        </div>
      </form>
    </div>
  </Teleport>
</template>
