<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  AlertCircle,
  Check,
  ClipboardType,
  Copy,
  Download,
  File as FileIcon,
  FileCode2,
  FileText,
  Image,
  Loader2,
  Maximize2,
  RotateCcw,
} from 'lucide-vue-next'
import type { AgentKitAttachmentReceipt } from './composer'
import {
  assistantAttachmentContentTypeKind,
  assistantAttachmentMetaLabel,
  assistantAttachmentSizeLabel,
  assistantAttachmentTypeLabel,
} from './composerAttachments'
import AIHoverDetailCard from './AIHoverDetailCard.vue'
import { useHoverDetailCard } from './useHoverDetailCard'
import { ensureAgentUIStyles } from './styles'
import { copyTextToClipboard } from '../portalkit/clipboard'
import {
  attachmentDisplayLabel,
  formatLineCountLabel,
  isMonospaceTextAttachment,
  isPastedTextAttachment,
  MAX_TEXT_ATTACHMENT_HOVER_BYTES,
  MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES,
  saveBlobAsDownload,
  summarizeTextAttachment,
} from './textAttachment'

const props = withDefaults(defineProps<{
  attachments: AgentKitAttachmentReceipt[]
  loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  gallerySource?: 'user' | 'assistant'
  variant?: 'compact' | 'inline'
  canOpenText?: boolean
  downloadable?: boolean
}>(), {
  gallerySource: 'user',
  variant: 'compact',
  canOpenText: true,
  downloadable: true,
})

ensureAgentUIStyles()

const emit = defineEmits<{
  'open-text': [receipt: AgentKitAttachmentReceipt]
}>()

type ImagePreview = { status: 'loading' | 'ready' | 'error'; digest: string; url?: string; error?: string }
type HoverTextPreview =
  | { status: 'loading'; digest: string }
  | { status: 'ready'; digest: string; excerpt: string; lineCount?: number; truncated: boolean }
  | { status: 'error'; digest: string }

const previews = ref<Record<string, ImagePreview>>({})
const hoverPreviews = ref<Record<string, HoverTextPreview>>({})
const controllers = new Map<string, AbortController>()
const hoverControllers = new Map<string, AbortController>()
const hoverBlobs = new Map<string, { digest: string; blob: Blob }>()
const copyingId = ref('')
const copiedId = ref('')
const downloadingId = ref('')
const downloadedId = ref('')
const actionError = ref<{ receipt: AgentKitAttachmentReceipt; action: 'copy' | 'download'; message: string } | null>(null)
let copyResetTimer: ReturnType<typeof setTimeout> | undefined
let downloadResetTimer: ReturnType<typeof setTimeout> | undefined
let copyController: AbortController | null = null
let downloadController: AbortController | null = null
let unmounted = false

const isImageReceipt = (attachment: AgentKitAttachmentReceipt) =>
  assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'image'
const isTextReceipt = (attachment: AgentKitAttachmentReceipt) =>
  assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'text'
const canOpenReceipt = (attachment: AgentKitAttachmentReceipt) =>
  isTextReceipt(attachment) && Boolean(props.loadAttachment) && props.canOpenText

function fileIconComponent(attachment: AgentKitAttachmentReceipt) {
  if (assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'file') return FileIcon
  if (isPastedTextAttachment(attachment)) return ClipboardType
  if (isMonospaceTextAttachment(attachment.filename, attachment.contentType)) return FileCode2
  return FileText
}

const images = computed(() => props.attachments.filter(isImageReceipt))
const signature = computed(() => props.attachments.map((attachment) => `${attachment.id}:${attachment.sha256}`).join('\u0000'))

const hover = useHoverDetailCard<AgentKitAttachmentReceipt>({ openDelayMs: 180, closeDelayMs: 120 })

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

function releaseHover(id: string) {
  hoverControllers.get(id)?.abort()
  hoverControllers.delete(id)
  hoverBlobs.delete(id)
  if (hoverPreviews.value[id]) {
    const next = { ...hoverPreviews.value }
    delete next[id]
    hoverPreviews.value = next
  }
}

function set(id: string, preview: ImagePreview) {
  previews.value = { ...previews.value, [id]: preview }
}

function setHover(id: string, preview: HoverTextPreview) {
  hoverPreviews.value = { ...hoverPreviews.value, [id]: preview }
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

async function ensureHoverPreview(receipt: AgentKitAttachmentReceipt) {
  if (!isTextReceipt(receipt) || !props.loadAttachment) return
  if (receipt.sizeBytes > MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES) return
  const existing = hoverPreviews.value[receipt.id]
  if (existing && existing.digest === receipt.sha256 && (existing.status === 'ready' || existing.status === 'loading')) return
  if (hoverControllers.has(receipt.id)) return
  const controller = new AbortController()
  hoverControllers.set(receipt.id, controller)
  setHover(receipt.id, { status: 'loading', digest: receipt.sha256 })
  try {
    const blob = await props.loadAttachment(receipt, controller.signal)
    if (unmounted || hoverControllers.get(receipt.id) !== controller || controller.signal.aborted) return
    const canCountLines = blob.size <= MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES
    if (canCountLines) {
      hoverBlobs.set(receipt.id, { digest: receipt.sha256, blob })
    }
    const text = canCountLines
      ? await blob.text()
      : await blob.slice(0, MAX_TEXT_ATTACHMENT_HOVER_BYTES).text()
    if (unmounted || hoverControllers.get(receipt.id) !== controller || controller.signal.aborted) return
    const summary = summarizeTextAttachment(text, 4, 280)
    hoverControllers.delete(receipt.id)
    setHover(receipt.id, {
      status: 'ready',
      digest: receipt.sha256,
      excerpt: summary.truncated ? `${summary.excerpt}…` : summary.excerpt,
      ...(canCountLines ? { lineCount: summary.lineCount } : {}),
      truncated: summary.truncated || !canCountLines,
    })
  } catch {
    if (unmounted || hoverControllers.get(receipt.id) !== controller || controller.signal.aborted) return
    hoverControllers.delete(receipt.id)
    setHover(receipt.id, { status: 'error', digest: receipt.sha256 })
  }
}

function handleFileHoverEnter(receipt: AgentKitAttachmentReceipt, event: MouseEvent) {
  void ensureHoverPreview(receipt)
  hover.scheduleOpen(receipt, event.currentTarget as HTMLElement | null)
}

function handleFileFocus(receipt: AgentKitAttachmentReceipt, event: FocusEvent) {
  void ensureHoverPreview(receipt)
  hover.openNow(receipt, event.currentTarget as HTMLElement | null)
}

function openTextReceipt(receipt: AgentKitAttachmentReceipt) {
  hover.close()
  if (!canOpenReceipt(receipt)) return
  emit('open-text', receipt)
}

async function copyReceipt(receipt: AgentKitAttachmentReceipt) {
  hover.close()
  if (!props.loadAttachment || copyingId.value) return
  copyController?.abort()
  const controller = new AbortController()
  copyController = controller
  copyingId.value = receipt.id
  actionError.value = null
  try {
    const cached = hoverBlobs.get(receipt.id)
    const blob = cached && cached.digest === receipt.sha256
      ? cached.blob
      : await props.loadAttachment(receipt, controller.signal)
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    const text = await blob.text()
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    const ok = await copyTextToClipboard(text)
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    if (!ok) throw new Error('Clipboard unavailable')
    copiedId.value = receipt.id
    if (copyResetTimer) clearTimeout(copyResetTimer)
    copyResetTimer = setTimeout(() => {
      if (copiedId.value === receipt.id) copiedId.value = ''
    }, 1800)
  } catch (error) {
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    actionError.value = {
      receipt,
      action: 'copy',
      message: `Could not copy ${receipt.filename}: ${error instanceof Error ? error.message : 'Copy failed'}`,
    }
  } finally {
    if (copyController === controller) {
      copyController = null
      if (!unmounted && copyingId.value === receipt.id) copyingId.value = ''
    }
  }
}

async function downloadReceipt(receipt: AgentKitAttachmentReceipt) {
  hover.close()
  if (!props.loadAttachment || downloadingId.value) return
  downloadController?.abort()
  const controller = new AbortController()
  downloadController = controller
  downloadingId.value = receipt.id
  actionError.value = null
  try {
    const cached = hoverBlobs.get(receipt.id)
    const blob = cached && cached.digest === receipt.sha256
      ? cached.blob
      : await props.loadAttachment(receipt, controller.signal)
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    saveBlobAsDownload(blob, receipt.filename)
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    downloadedId.value = receipt.id
    if (downloadResetTimer) clearTimeout(downloadResetTimer)
    downloadResetTimer = setTimeout(() => {
      if (downloadedId.value === receipt.id) downloadedId.value = ''
    }, 1800)
  } catch (error) {
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    actionError.value = {
      receipt,
      action: 'download',
      message: `Could not download ${receipt.filename}: ${error instanceof Error ? error.message : 'Download failed'}`,
    }
  } finally {
    if (downloadController === controller) {
      downloadController = null
      if (!unmounted && downloadingId.value === receipt.id) downloadingId.value = ''
    }
  }
}

function retryFailedAction() {
  const current = actionError.value
  if (!current) return
  if (current.action === 'copy') void copyReceipt(current.receipt)
  else void downloadReceipt(current.receipt)
}

const hoveredFileCard = computed(() => {
  const current = hover.state.value
  if (!current) return null
  const receipt = current.payload
  const title = attachmentDisplayLabel(receipt)
  const baseMeta = assistantAttachmentMetaLabel(receipt.filename, receipt.contentType, receipt.sizeBytes)
  if (!isTextReceipt(receipt)) {
    return {
      rect: current.rect,
      title,
      subtitle: `${assistantAttachmentTypeLabel(receipt.filename, receipt.contentType)}${assistantAttachmentSizeLabel(receipt.sizeBytes) ? ` · ${assistantAttachmentSizeLabel(receipt.sizeBytes)}` : ''}`,
      description: 'Stored file — only filename, type, and size are shared with the model.',
      tabular: false,
      mono: false,
      actionLabel: undefined as string | undefined,
    }
  }
  const tooLargeForHover = receipt.sizeBytes > MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES
  const preview = hoverPreviews.value[receipt.id]
  const linePart = !tooLargeForHover && preview?.status === 'ready' && typeof preview.lineCount === 'number'
    ? ` · ${formatLineCountLabel(preview.lineCount)}`
    : ''
  const description = !props.loadAttachment
    ? 'Preview unavailable'
    : tooLargeForHover
      ? 'Large text file — open in reader or download to inspect.'
      : !preview || preview.status === 'loading'
        ? 'Reading preview…'
        : preview.status === 'error'
          ? 'Preview unavailable — download to inspect the file.'
          : preview.excerpt
  const isTsv = /\.tsv$/iu.test(receipt.filename) || receipt.contentType.trim().toLowerCase() === 'text/tab-separated-values'
  return {
    rect: current.rect,
    title,
    subtitle: `${baseMeta}${linePart}`,
    description,
    tabular: !tooLargeForHover && isTsv,
    mono: !tooLargeForHover && !isTsv && isMonospaceTextAttachment(receipt.filename, receipt.contentType),
    actionLabel: canOpenReceipt(receipt) ? 'Open attachment' : undefined,
  }
})

function sync() {
  const imageIDs = new Set(images.value.map((attachment) => attachment.id))
  for (const id of Object.keys(previews.value)) if (!imageIDs.has(id)) release(id)
  for (const receipt of images.value) {
    const existing = previews.value[receipt.id]
    if (existing && existing.digest !== receipt.sha256) release(receipt.id)
    if (!previews.value[receipt.id] && !controllers.has(receipt.id)) void load(receipt)
  }
  const allIDs = new Set(props.attachments.map((attachment) => attachment.id))
  for (const id of new Set([...Object.keys(hoverPreviews.value), ...hoverBlobs.keys()])) {
    if (!allIDs.has(id)) releaseHover(id)
  }
  for (const receipt of props.attachments) {
    const existing = hoverPreviews.value[receipt.id]
    const cachedBlob = hoverBlobs.get(receipt.id)
    if ((existing && existing.digest !== receipt.sha256) || (cachedBlob && cachedBlob.digest !== receipt.sha256)) {
      releaseHover(receipt.id)
    }
  }
  if (actionError.value && !allIDs.has(actionError.value.receipt.id)) {
    actionError.value = null
  }
  if (hover.state.value && !allIDs.has(hover.state.value.payload.id)) {
    hover.close()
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
  unmounted = true
  copyController?.abort()
  copyController = null
  downloadController?.abort()
  downloadController = null
  if (copyResetTimer) clearTimeout(copyResetTimer)
  if (downloadResetTimer) clearTimeout(downloadResetTimer)
  for (const id of new Set([...controllers.keys(), ...Object.keys(previews.value)])) release(id)
  for (const id of new Set([...hoverControllers.keys(), ...Object.keys(hoverPreviews.value), ...hoverBlobs.keys()])) releaseHover(id)
  hoverBlobs.clear()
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
          ? `${attachment.filename} · ${attachment.contentType} · ${assistantAttachmentSizeLabel(attachment.sizeBytes)} · Click to view`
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
        :class="{
          'k-ai-attachment-receipt-file--interactive': canOpenReceipt(attachment),
          'k-ai-attachment-receipt-file--has-actions': Boolean(loadAttachment && downloadable),
          'k-ai-attachment-receipt-file--error': actionError?.receipt.id === attachment.id,
        }"
        role="group"
        :aria-label="`${attachmentDisplayLabel(attachment)} attachment`"
      >
        <button
          v-if="canOpenReceipt(attachment)"
          type="button"
          class="k-ai-attachment-receipt-file__trigger"
          :aria-label="`Open ${attachmentDisplayLabel(attachment)}, ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)}`"
          :title="`${attachment.filename} · ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)}`"
          @click="openTextReceipt(attachment)"
          @mouseenter="handleFileHoverEnter(attachment, $event)"
          @mouseleave="hover.scheduleClose"
          @focus="handleFileFocus(attachment, $event)"
          @blur="hover.scheduleClose"
          @keydown.esc="hover.close"
        >
          <component :is="fileIconComponent(attachment)" class="k-ai-attachment-receipt-file__icon" :stroke-width="1.75" aria-hidden="true" />
          <span class="k-ai-attachment-receipt-file__name">{{ attachmentDisplayLabel(attachment) }}</span>
          <template v-if="assistantAttachmentSizeLabel(attachment.sizeBytes)">
            <span class="k-ai-attachment-receipt-file__sep" aria-hidden="true">·</span>
            <span class="k-ai-attachment-receipt-file__size">{{ assistantAttachmentSizeLabel(attachment.sizeBytes) }}</span>
          </template>
        </button>
        <div
          v-else
          class="k-ai-attachment-receipt-file__main"
          tabindex="0"
          :title="assistantAttachmentContentTypeKind(attachment.contentType, attachment.sizeBytes) === 'file'
            ? `${attachment.filename} · ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)} · Stored file (metadata only)`
            : `${attachment.filename} · ${assistantAttachmentMetaLabel(attachment.filename, attachment.contentType, attachment.sizeBytes)}`"
          @mouseenter="handleFileHoverEnter(attachment, $event)"
          @mouseleave="hover.scheduleClose"
          @focus="handleFileFocus(attachment, $event)"
          @blur="hover.scheduleClose"
          @keydown.esc="hover.close"
        >
          <component :is="fileIconComponent(attachment)" class="k-ai-attachment-receipt-file__icon" :stroke-width="1.75" aria-hidden="true" />
          <span class="k-ai-attachment-receipt-file__name">{{ attachmentDisplayLabel(attachment) }}</span>
          <template v-if="assistantAttachmentSizeLabel(attachment.sizeBytes)">
            <span class="k-ai-attachment-receipt-file__sep" aria-hidden="true">·</span>
            <span class="k-ai-attachment-receipt-file__size">{{ assistantAttachmentSizeLabel(attachment.sizeBytes) }}</span>
          </template>
        </div>

        <template v-if="loadAttachment && downloadable">
          <span class="k-ai-attachment-receipt-file__divider" aria-hidden="true" />
          <div class="k-ai-attachment-receipt-file__actions">
            <button
              v-if="isTextReceipt(attachment)"
              type="button"
              class="k-ai-attachment-receipt-file__action"
              :class="{ 'is-done': copiedId === attachment.id }"
              :disabled="!!copyingId"
              :aria-busy="copyingId === attachment.id || undefined"
              :aria-label="copiedId === attachment.id ? `Copied ${attachmentDisplayLabel(attachment)}` : `Copy ${attachmentDisplayLabel(attachment)}`"
              :title="copiedId === attachment.id ? 'Copied' : 'Copy text'"
              @click.stop="copyReceipt(attachment)"
            >
              <Loader2 v-if="copyingId === attachment.id" class="k-ai-spin" :size="13" :stroke-width="1.75" aria-hidden="true" />
              <Check v-else-if="copiedId === attachment.id" :size="13" :stroke-width="2" aria-hidden="true" />
              <Copy v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="k-ai-attachment-receipt-file__action"
              :class="{ 'is-done': downloadedId === attachment.id }"
              :disabled="!!downloadingId"
              :aria-busy="downloadingId === attachment.id || undefined"
              :aria-label="downloadedId === attachment.id ? `Downloaded ${attachment.filename}` : `Download ${attachment.filename}`"
              :title="downloadingId === attachment.id ? 'Downloading…' : downloadedId === attachment.id ? 'Saved' : `Download ${attachment.filename}`"
              @click.stop="downloadReceipt(attachment)"
            >
              <Loader2 v-if="downloadingId === attachment.id" class="k-ai-spin" :size="13" :stroke-width="1.75" aria-hidden="true" />
              <Check v-else-if="downloadedId === attachment.id" :size="13" :stroke-width="2" aria-hidden="true" />
              <Download v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
        </template>
      </div>
    </template>

    <div v-if="actionError" class="k-ai-attachment-receipts__error" role="alert">
      <AlertCircle :size="13" :stroke-width="1.75" aria-hidden="true" />
      <span>{{ actionError.message }}</span>
      <button type="button" class="k-ai-attachment-receipts__retry" @click="retryFailedAction">
        <RotateCcw :size="12" :stroke-width="1.75" aria-hidden="true" />
        <span>Retry</span>
      </button>
    </div>

    <AIHoverDetailCard
      :open="Boolean(hoveredFileCard)"
      :anchor-rect="hoveredFileCard?.rect ?? null"
      :title="hoveredFileCard?.title ?? ''"
      :subtitle="hoveredFileCard?.subtitle"
      :description="hoveredFileCard?.description"
      :tabular="Boolean(hoveredFileCard?.tabular)"
      :mono="Boolean(hoveredFileCard?.mono)"
      :action-label="hoveredFileCard?.actionLabel"
      test-id="attachment-hover-card"
      @mouseenter="hover.cancelClose"
      @mouseleave="hover.scheduleClose"
      @focusin="hover.cancelClose"
      @focusout="hover.scheduleClose"
      @action="hoveredFileCard && hover.state.value && openTextReceipt(hover.state.value.payload)"
      @close="hover.close"
    />
  </div>
</template>
