<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Image, Loader2, RotateCcw, X } from 'lucide-vue-next'
import { assistantAttachmentIsImage, type AssistantAttachmentStatus } from './composerAttachments'

const props = withDefaults(defineProps<{
  file: File
  label: string
  status: AssistantAttachmentStatus
  error?: string
  errorId?: string
  retryable?: boolean
  retryAction?: 'upload' | 'delete'
}>(), {
  error: '',
  errorId: '',
  retryable: false,
  retryAction: undefined,
})

const emit = defineEmits<{
  remove: []
  retry: []
  open: []
}>()

const previewURL = ref('')
const previewLoadError = ref(false)
let previewFile: File | null = null
const canOpenGallery = computed(() => props.status === 'ready' && Boolean(previewURL.value) && !previewLoadError.value)

function isCoarsePointer(): boolean {
  return typeof window !== 'undefined'
    && typeof window.matchMedia === 'function'
    && window.matchMedia('(hover: none), (any-pointer: coarse)').matches
}

function onDblClick(event: MouseEvent): void {
  if (!canOpenGallery.value) return
  event.preventDefault()
  emit('open')
}

function onClick(): void {
  if (!canOpenGallery.value || !isCoarsePointer()) return
  emit('open')
}

function onKeydown(event: KeyboardEvent): void {
  if (!canOpenGallery.value || event.target !== event.currentTarget) return
  if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    emit('open')
  }
}

function revokePreview() {
  if (previewURL.value && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(previewURL.value)
  }
  previewURL.value = ''
  previewLoadError.value = false
  previewFile = null
}

function syncPreview(file: File) {
  if (previewFile === file && previewURL.value) return
  revokePreview()
  if (!assistantAttachmentIsImage(file) || typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') return
  previewFile = file
  previewURL.value = URL.createObjectURL(file)
}

function statusLabel(): string {
  if (props.status === 'uploading') return 'Uploading…'
  if (props.status === 'deleting') return 'Removing…'
  if (props.status === 'error') return props.retryAction === 'delete' ? 'Removal failed' : props.retryAction === 'upload' ? 'Upload failed' : 'Cannot attach'
  return ''
}

watch(() => props.file, syncPreview, { immediate: true })

onBeforeUnmount(revokePreview)
</script>

<template>
  <div
    class="k-agentkit-attachment-preview"
    :class="{
      'k-agentkit-attachment-preview--error': status === 'error',
      'k-agentkit-attachment-preview--interactive': canOpenGallery,
    }"
    role="group"
    :aria-label="statusLabel() ? `${label}, ${statusLabel()}` : label"
    :aria-describedby="status === 'error' && error && errorId ? errorId : undefined"
    :title="error || label"
  >
    <div
      class="k-agentkit-attachment-preview__frame"
      :class="{ 'k-agentkit-attachment-preview__frame--interactive': canOpenGallery }"
      :role="canOpenGallery ? 'button' : undefined"
      :tabindex="canOpenGallery ? 0 : undefined"
      :aria-label="canOpenGallery ? `Open ${label} in image viewer` : undefined"
      :title="canOpenGallery ? `${label} · Double-click to view` : undefined"
      @dblclick="onDblClick"
      @click="onClick"
      @keydown="onKeydown"
    >
      <img
        v-if="previewURL"
        :src="previewURL"
        :alt="label"
        class="k-agentkit-attachment-preview__image"
        @error="previewLoadError = true"
      />
      <div v-else class="k-agentkit-attachment-preview__placeholder" aria-hidden="true">
        <Image class="k-agentkit-attachment-preview__placeholder-icon" :stroke-width="1.6" />
      </div>
      <div
        v-if="status === 'uploading' || status === 'deleting' || status === 'error'"
        class="k-agentkit-attachment-preview__overlay"
        :class="{ 'k-agentkit-attachment-preview__overlay--error': status === 'error' }"
        aria-hidden="true"
      />
      <Loader2
        v-if="status === 'uploading' || status === 'deleting'"
        class="k-agentkit-attachment-preview__spinner k-ai-spin"
        :stroke-width="2"
        aria-hidden="true"
      />
      <button
        v-if="status === 'error' && retryable"
        type="button"
        class="k-agentkit-attachment-preview__retry"
        :aria-label="retryAction === 'delete' ? `Retry attachment removal ${label}` : `Retry attachment upload ${label}`"
        :title="retryAction === 'delete' ? 'Retry removal' : 'Retry upload'"
        @click.stop="emit('retry')"
      >
        <RotateCcw class="k-agentkit-attachment-preview__retry-icon" :stroke-width="2" aria-hidden="true" />
      </button>
      <span v-if="statusLabel()" class="k-ai-sr-only" aria-live="polite">{{ statusLabel() }}</span>
    </div>
    <button
      type="button"
      class="k-ai-attachment-dismiss"
      :disabled="status === 'deleting'"
      :aria-label="`Remove attachment ${label}`"
      title="Remove attachment"
      @click.stop="emit('remove')"
    >
      <X class="k-ai-attachment-dismiss__icon" :stroke-width="2" aria-hidden="true" />
    </button>
  </div>
</template>
