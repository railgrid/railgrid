<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import {
  assistantAttachmentKind,
  assistantAttachmentIsText,
  readAssistantAttachmentTextPreview,
  type AssistantAttachmentTextPreview as AssistantAttachmentTextPreviewValue,
} from './composerAttachments'

const props = defineProps<{
  file: File
  label: string
}>()

const preview = ref<AssistantAttachmentTextPreviewValue | null>(null)
const loading = ref(false)
const failed = ref(false)
let loadSerial = 0

async function loadPreview(file: File) {
  const serial = ++loadSerial
  preview.value = null
  failed.value = false
  if (!assistantAttachmentIsText(file)) {
    loading.value = false
    return
  }
  loading.value = true
  try {
    const next = await readAssistantAttachmentTextPreview(file)
    if (serial !== loadSerial) return
    preview.value = next
  } catch {
    if (serial !== loadSerial) return
    failed.value = true
  } finally {
    if (serial === loadSerial) loading.value = false
  }
}

watch(() => props.file, (file) => { void loadPreview(file) }, { immediate: true })

onBeforeUnmount(() => { loadSerial += 1 })
</script>

<template>
  <div
    v-if="assistantAttachmentKind(file) === 'file'"
    class="k-agentkit-attachment-note"
    role="note"
  >
    Stored file; contents unavailable for analysis
  </div>
  <div
    v-else-if="assistantAttachmentIsText(file)"
    class="k-agentkit-attachment-text-preview"
    :aria-label="`${label} text preview`"
    :aria-busy="loading ? 'true' : undefined"
  >
    <div class="k-agentkit-attachment-text-preview__label">Preview</div>
    <p class="k-agentkit-attachment-text-preview__body">
      <span v-if="loading">Reading preview…</span>
      <span v-else-if="failed">Preview unavailable</span>
      <template v-else-if="preview"><span>{{ preview.text }}</span><span v-if="preview.truncated" aria-hidden="true">…</span></template>
    </p>
  </div>
</template>
