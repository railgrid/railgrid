<script setup lang="ts">
import { FolderPlus } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'

const props = withDefaults(defineProps<{
  open: boolean
  existingFolders?: readonly string[]
  overlayTarget?: string
}>(), {
  existingFolders: () => [],
  overlayTarget: 'body',
})

const emit = defineEmits<{
  create: [name: string]
  close: []
}>()

const draft = ref('')
const composing = ref(false)
const inputRef = ref<HTMLInputElement | null>(null)
const dialogRef = ref<HTMLElement | null>(null)
const id = useId()
let previousFocus: HTMLElement | null = null

const trimmed = computed(() => draft.value.trim())
const duplicate = computed(() =>
  Boolean(trimmed.value) && props.existingFolders.some(f => f.trim().toLowerCase() === trimmed.value.toLowerCase()),
)
const canSubmit = computed(() => Boolean(trimmed.value) && !duplicate.value)
const errorMessage = computed(() => (duplicate.value ? 'A folder with this name already exists.' : ''))

function restoreFocus(): void {
  const target = previousFocus
  previousFocus = null
  void nextTick(() => {
    if (target?.isConnected) target.focus()
  })
}

function close(): void {
  composing.value = false
  emit('close')
}

function submit(): void {
  if (composing.value || !canSubmit.value) return
  emit('create', trimmed.value)
}

function onDocKeydown(event: KeyboardEvent): void {
  if (!props.open || event.key !== 'Escape') return
  if (composing.value || event.isComposing || event.keyCode === 229) return
  event.preventDefault()
  event.stopPropagation()
  close()
}

function onKeydown(event: KeyboardEvent): void {
  if (composing.value || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
  } else if (event.key === 'Tab') {
    const items = [...(dialogRef.value?.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled)') ?? [])]
    if (!items.length) return
    const first = items[0]
    const last = items[items.length - 1]
    if (event.shiftKey && document.activeElement === first) {
      event.preventDefault()
      last?.focus()
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault()
      first?.focus()
    }
  }
}

watch(() => props.open, (open, prev) => {
  if (typeof document !== 'undefined') {
    document.removeEventListener('keydown', onDocKeydown, { capture: true })
    if (open) document.addEventListener('keydown', onDocKeydown, { capture: true })
  }
  if (open && !prev) {
    draft.value = ''
    composing.value = false
    previousFocus = typeof document !== 'undefined'
      && typeof HTMLElement !== 'undefined'
      && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null
    void nextTick(() => {
      inputRef.value?.focus()
    })
  } else if (!open && prev) {
    composing.value = false
    restoreFocus()
  }
}, { immediate: true })

onBeforeUnmount(() => {
  if (typeof document !== 'undefined') {
    document.removeEventListener('keydown', onDocKeydown, { capture: true })
  }
  composing.value = false
  restoreFocus()
})
</script>

<template>
  <Teleport :to="overlayTarget">
    <div v-if="open" class="k-modal-overlay" data-testid="threads-new-folder-modal" @click.self="close">
      <form
        ref="dialogRef"
        class="k-modal k-modal--confirm agents-new-folder-modal"
        role="dialog"
        aria-modal="true"
        :aria-labelledby="`${id}-title`"
        :aria-describedby="errorMessage ? `${id}-error` : `${id}-hint`"
        @keydown="onKeydown"
        @submit.prevent="submit"
      >
        <div class="k-modal__head">
          <span class="k-modal__icon" aria-hidden="true">
            <FolderPlus :stroke-width="1.9" />
          </span>
          <h2 :id="`${id}-title`" class="k-modal__title">New folder</h2>
        </div>
        <div class="k-modal__body">
          <label :for="`${id}-input`" class="agents-new-folder-modal__label">Folder name</label>
          <input
            :id="`${id}-input`"
            ref="inputRef"
            v-model="draft"
            type="text"
            class="k-input"
            maxlength="80"
            placeholder="e.g. Research, Sprint planning"
            autocomplete="off"
            data-testid="threads-new-folder-input"
            :aria-invalid="errorMessage ? 'true' : undefined"
            :aria-describedby="errorMessage ? `${id}-error` : `${id}-hint`"
            @compositionstart="composing = true"
            @compositionend="composing = false"
          />
          <p v-if="errorMessage" :id="`${id}-error`" class="agents-new-folder-modal__error" role="alert">
            {{ errorMessage }}
          </p>
          <p v-else :id="`${id}-hint`" class="agents-new-folder-modal__hint">
            Organize related threads in the sidebar.
          </p>
        </div>
        <div class="k-modal__foot">
          <button type="button" class="k-modal-btn k-modal-btn--cancel" @click="close">Cancel</button>
          <button
            type="submit"
            class="k-modal-btn k-modal-btn--confirm"
            data-testid="threads-new-folder-submit"
            :disabled="!canSubmit"
          >
            Create folder
          </button>
        </div>
      </form>
    </div>
  </Teleport>
</template>
