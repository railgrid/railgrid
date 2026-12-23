<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { File as FileIcon, FileText, Image, Loader2, Maximize2 } from 'lucide-vue-next'
import type { AgentKitAttachmentReceipt } from './composer'
import { assistantAttachmentContentTypeKind, assistantAttachmentMetaLabel, assistantAttachmentSizeLabel } from './composerAttachments'

const props = withDefaults(defineProps<{
  attachments: AgentKitAttachmentReceipt[]
  loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  gallerySource?: 'user' | 'assistant'
  variant?: 'compact' | 'inline'
}>(), {
  gallerySource: 'user',
  variant: 'compact',
})

type ImagePreview = { status: 'loading' | 'ready' | 'error'; digest: string; url?: string; error?: string }
const previews = ref<Record<string, ImagePreview>>({})
const controllers = new Map<string, AbortController>()
const isImageReceipt = (attachment: AgentKitAttachmentReceipt) => assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'image'
const images = computed(() => props.attachments.filter(isImageReceipt))
const signature = computed(() => props.attachments.map((attachment) => `${attachment.id}:${attachment.sha256}`).join('\u0000'))

function release(id: string) {
  controllers.get(id)?.abort()
  controllers.delete(id)
  const preview = previews.value[id]
  if (preview?.url) URL.revokeObjectURL(preview.url)
  if (preview) {
    const next = { ...previews.value }
    delete next[id]
    previews.value = next
  }
}

function set(id: string, preview: ImagePreview) {
  previews.value = { ...previews.value, [id]: preview }
}

async function load(receipt: AgentKitAttachmentReceipt) {
  if (!props.loadAttachment) {
    set(receipt.id, { status: 'error', digest: receipt.sha256, error: 'Preview unavailable' })
    return
  }
  const controller = new AbortController()
  controllers.set(receipt.id, controller)
  set(receipt.id, { status: 'loading', digest: receipt.sha256 })
  try {
    const blob = await props.loadAttachment(receipt, controller.signal)
    const url = URL.createObjectURL(blob)
    if (controllers.get(receipt.id) !== controller) {
      URL.revokeObjectURL(url)
      return
    }
    controllers.delete(receipt.id)
    set(receipt.id, { status: 'ready', digest: receipt.sha256, url })
  } catch (error) {
    if (controller.signal.aborted || controllers.get(receipt.id) !== controller) return
    controllers.delete(receipt.id)
    set(receipt.id, { status: 'error', digest: receipt.sha256, error: error instanceof Error ? error.message : 'Preview unavailable' })
  }
}

function sync() {
  const ids = new Set(images.value.map((attachment) => attachment.id))
  for (const id of Object.keys(previews.value)) if (!ids.has(id)) release(id)
  for (const receipt of images.value) {
    const existing = previews.value[receipt.id]
    if (existing && existing.digest !== receipt.sha256) release(receipt.id)
    if (!previews.value[receipt.id] && !controllers.has(receipt.id)) void load(receipt)
  }
}

function retryPreview(receipt: AgentKitAttachmentReceipt) {
  release(receipt.id)
  void load(receipt)
}

function markPreviewError(receipt: AgentKitAttachmentReceipt) {
  const existing = previews.value[receipt.id]
  if (existing?.url) URL.revokeObjectURL(existing.url)
  set(receipt.id, { status: 'error', digest: receipt.sha256, error: 'Preview unavailable' })
}

watch(signature, sync, { immediate: true })
onBeforeUnmount(() => {
  for (const id of new Set([...controllers.keys(), ...Object.keys(previews.value)])) release(id)
})
</script>

<template>
  <div
    v-if="attachments.length"
    class="k-ai-attachment-receipts"
    :class="{ 'k-ai-attachment-receipts--inline': variant === 'inline' }"
    role="group"
    aria-label="Attachments"
  >
    <template v-for="attachment in attachments" :key="attachment.id">
      <div
        v-if="isImageReceipt(attachment)"
        class="k-ai-attachment-receipt"
        :class="{
          'k-ai-attachment-receipt--inline': variant === 'inline',
          'k-ai-attachment-receipt--interactive': previews[attachment.id]?.status === 'ready' && previews[attachment.id]?.url,
        }"
        :data-k-gallery-ready="previews[attachment.id]?.status === 'ready' && previews[attachment.id]?.url ? 'true' : undefined"
        :title="previews[attachment.id]?.status === 'ready' && previews[attachment.id]?.url
          ? `${attachment.filename} · ${attachment.contentType} · ${assistantAttachmentSizeLabel(attachment.sizeBytes)} · Double-click to view`
          : `${attachment.filename} · ${attachment.contentType} · ${assistantAttachmentSizeLabel(attachment.sizeBytes)}`"
        :aria-label="`${attachment.filename} image attachment`"
        role="group"
        :aria-busy="previews[attachment.id]?.status === 'loading'"
      >
        <template v-if="previews[attachment.id]?.status === 'ready' && previews[attachment.id]?.url">
          <img
            :src="previews[attachment.id]?.url"
            :alt="attachment.filename"
            class="k-ai-attachment-receipt__image"
            :data-k-gallery-image="gallerySource"
            :data-k-gallery-id="attachment.id"
            :data-k-gallery-filename="attachment.filename"
            :data-k-gallery-meta="assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)"
            @error="markPreviewError(attachment)"
          />
          <button
            type="button"
            class="k-ai-image-expand"
            :aria-label="`Open ${attachment.filename} in image viewer`"
            title="Expand image"
          >
            <Maximize2 :size="13" :stroke-width="2" aria-hidden="true" />
          </button>
        </template>
        <div v-else-if="previews[attachment.id]?.status === 'loading'" class="k-ai-attachment-receipt__loading" role="status">
          <Loader2 class="k-ai-attachment-receipt__spinner k-ai-spin" :stroke-width="1.75" aria-hidden="true" />
          <span class="k-ai-sr-only">Loading {{ attachment.filename }}</span>
        </div>
        <div v-else class="k-ai-attachment-receipt__failed">
          <div class="k-ai-attachment-receipt__failure-status" role="status">
            <Image :stroke-width="1.75" aria-hidden="true" />
            <span>{{ previews[attachment.id]?.error || 'Preview unavailable' }}</span>
          </div>
          <button
            v-if="loadAttachment"
            type="button"
            class="k-agentkit-touch-target k-ai-attachment-receipt__retry"
            :aria-label="`Retry image preview for ${attachment.filename}`"
            @click="retryPreview(attachment)"
          >
            Retry preview
          </button>
        </div>
      </div>
      <div
        v-else
        class="k-ai-attachment-receipt-file"
        :title="assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'file'
          ? `${attachment.filename} · ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)} · Stored file (metadata only)`
          : `${attachment.filename} · ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)}`"
        role="group"
        :aria-label="`${attachment.filename} file attachment`"
      >
        <div class="k-ai-attachment-receipt-file__row">
          <FileIcon v-if="assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'file'" class="k-ai-attachment-receipt-file__icon" :stroke-width="1.75" aria-hidden="true" />
          <FileText v-else class="k-ai-attachment-receipt-file__icon" :stroke-width="1.75" aria-hidden="true" />
          <span class="k-ai-attachment-receipt-file__name">{{ attachment.filename }}</span>
          <span v-if="assistantAttachmentSizeLabel(attachment.sizeBytes)" class="k-ai-attachment-receipt-file__size">{{ assistantAttachmentSizeLabel(attachment.sizeBytes) }}</span>
        </div>
      </div>
    </template>
  </div>
</template>
