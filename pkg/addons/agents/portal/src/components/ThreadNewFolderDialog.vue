<script setup lang="ts">
import { FolderPlus } from 'lucide-vue-next'
import { computed, nextTick, ref, useId, watch } from 'vue'
import ModalDialog from '@portal/portalkit/ModalDialog.vue'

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
const id = useId()

const trimmed = computed(() => draft.value.trim())
const duplicate = computed(() =>
  Boolean(trimmed.value) && props.existingFolders.some(f => f.trim().toLowerCase() === trimmed.value.toLowerCase()),
)
const canSubmit = computed(() => Boolean(trimmed.value) && !duplicate.value)
const errorMessage = computed(() => (duplicate.value ? 'A folder with this name already exists.' : ''))

function close(): void {
  if (composing.value) return
  emit('close')
}

function submit(): void {
  if (composing.value || !canSubmit.value) return
  emit('create', trimmed.value)
}

watch(() => props.open, (open, prev) => {
  if (open && !prev) {
    draft.value = ''
    composing.value = false
    void nextTick(() => {
      inputRef.value?.focus()
    })
  } else if (!open && prev) {
    composing.value = false
  }
}, { immediate: true })
</script>

<template>
  <ModalDialog
    :open="open"
    title="New folder"
    size="sm"
    panel-class="agents-new-folder-modal"
    :teleport-to="overlayTarget"
    :aria-describedby="errorMessage ? `${id}-error` : `${id}-hint`"
    data-testid="threads-new-folder-modal"
    @close="close"
  >
    <template #icon>
      <FolderPlus :stroke-width="1.9" />
    </template>
    <form :id="`${id}-form`" class="agents-new-folder-modal__form" @submit.prevent="submit">
      <label :for="`${id}-input`" class="agents-new-folder-modal__label">Folder name</label>
      <input
        :id="`${id}-input`"
        ref="inputRef"
        v-model="draft"
        type="text"
        class="k-input"
        autofocus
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
    </form>
    <template #footer>
      <button type="button" class="k-btn k-btn--ghost" @click="close">Cancel</button>
      <button
        type="submit"
        :form="`${id}-form`"
        class="k-btn k-btn--primary"
        data-testid="threads-new-folder-submit"
        :disabled="!canSubmit"
      >
        Create folder
      </button>
    </template>
  </ModalDialog>
</template>
