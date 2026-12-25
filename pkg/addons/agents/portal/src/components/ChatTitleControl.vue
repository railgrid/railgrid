<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'

const props = withDefaults(defineProps<{
  title: string
  disabled: boolean
  busy: boolean
  editing?: boolean
}>(), {
  editing: false,
})

const emit = defineEmits<{
  start: []
  save: [title: string]
  cancel: []
}>()

const buttonRef = ref<HTMLButtonElement | null>(null)
const inputRef = ref<HTMLInputElement | null>(null)
const draft = ref('')
const composing = ref(false)
const isCoarsePointer = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches
let settled = false

watch(() => props.editing, async active => {
  composing.value = false
  if (!active) return
  settled = false
  draft.value = props.title
  await nextTick()
  inputRef.value?.focus()
  inputRef.value?.select()
}, { flush: 'post', immediate: true })

function startEditing(): void {
  if (props.disabled || props.busy || props.editing) return
  emit('start')
}

function commit(restoreFocus = false): void {
  if (!props.editing || settled) return
  settled = true
  const trimmed = draft.value.trim()
  if (!trimmed || trimmed === props.title.trim()) {
    emit('cancel')
  } else {
    emit('save', trimmed)
  }
  if (restoreFocus) {
    void nextTick(() => buttonRef.value?.focus())
  }
}

function cancel(restoreFocus = false): void {
  if (!props.editing || settled) return
  settled = true
  emit('cancel')
  if (restoreFocus) {
    void nextTick(() => buttonRef.value?.focus())
  }
}

function onInputKeydown(event: KeyboardEvent): void {
  if (composing.value || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Enter') {
    event.preventDefault()
    commit(true)
  } else if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    cancel(true)
  }
}

function onButtonKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter' || event.key === ' ' || event.key === 'F2') {
    event.preventDefault()
    startEditing()
  }
}
</script>

<template>
  <div v-if="editing" class="agents-chat-title-rename" @click.stop @dblclick.stop>
    <input
      ref="inputRef"
      v-model="draft"
      type="text"
      class="agents-chat-title-rename__input"
      aria-label="Rename chat"
      maxlength="253"
      @compositionstart="composing = true"
      @compositionend="composing = false"
      @keydown="onInputKeydown"
      @blur="commit(false)"
    />
  </div>
  <button
    v-else
    ref="buttonRef"
    type="button"
    class="k-ai-conversation-title"
    :disabled="disabled"
    :aria-disabled="busy || undefined"
    :title="disabled ? 'Send a message before renaming this chat' : (isCoarsePointer ? title : `Double-click to rename: ${title}`)"
    :aria-label="disabled ? title : `${title} — Rename chat`"
    @dblclick.stop.prevent="startEditing"
    @keydown="onButtonKeydown"
  ><span>{{ title }}</span></button>
</template>
