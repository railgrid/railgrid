<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { CameraOff, Layers, Loader2, MessageSquare, X } from 'lucide-vue-next'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { PreviewAnnotation as ThreadPreviewAnnotation } from '@portal/agentkit/thread/types'
import {
  acquireShellMainInert,
  focusFirstInContainer,
  isEscapeDismissEvent,
  restoreFocusTarget,
  trapTabInContainer,
} from '@portal/portalkit/focusTrap'
import {
  annotationSelectorLabel,
  commentCountLabel,
  groupAnnotationsByProject,
  type DraftAnnotation,
} from '../annotations'

const props = defineProps<{
  drafts?: readonly DraftAnnotation[]
  annotations?: readonly ThreadPreviewAnnotation[]
  attachmentReceipts?: readonly AgentKitAttachmentReceipt[]
  loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  loadAttachmentByID?: (id: string, signal: AbortSignal) => Promise<Blob>
}>()

const emit = defineEmits<{
  remove: [id: string]
}>()

const isDraftMode = computed(() => Boolean(props.drafts))
const itemCount = computed(() => props.drafts ? props.drafts.length : (props.annotations?.length ?? 0))
const countLabel = computed(() => commentCountLabel(itemCount.value))
const anyCapturePending = computed(() =>
  Boolean(props.drafts?.some(draft => draft.capture.state === 'pending')),
)

const draftGroups = computed(() =>
  groupAnnotationsByProject(
    (props.drafts ?? []).map(draft => ({ ...draft, projectName: draft.annotation.projectName })),
  ),
)
const sentGroups = computed(() => groupAnnotationsByProject(props.annotations ?? []))

// Composer hover/click popover state.
const rootRef = ref<HTMLElement | null>(null)
const hovered = ref(false)
const pinned = ref(false)
let closeTimer: ReturnType<typeof setTimeout> | null = null

const popoverOpen = computed(() => isDraftMode.value && itemCount.value > 0 && (pinned.value || hovered.value))

function clearCloseTimer(): void {
  if (closeTimer) {
    clearTimeout(closeTimer)
    closeTimer = null
  }
}

function onPointerEnter(): void {
  clearCloseTimer()
  if (!popoverOpen.value) clearFailedThumbnails()
  hovered.value = true
}

function onPointerLeave(): void {
  clearCloseTimer()
  closeTimer = setTimeout(() => {
    hovered.value = false
  }, 150)
}

function clearFailedThumbnails(): void {
  for (const id of activeAttachmentIDs.value) {
    delete thumbFailed[id]
  }
}

function togglePopover(): void {
  pinned.value = !pinned.value
  if (pinned.value) clearFailedThumbnails()
  else hovered.value = false
}

function closePopover(): void {
  clearCloseTimer()
  pinned.value = false
  hovered.value = false
}

// Sent-message Comments modal state.
const modalOpen = ref(false)
const pillTriggerRef = ref<HTMLButtonElement | null>(null)
const modalRef = ref<HTMLElement | null>(null)
const modalCloseRef = ref<HTMLButtonElement | null>(null)
let releaseModalInert: (() => void) | null = null

function clearModalInert(): void {
  releaseModalInert?.()
  releaseModalInert = null
}

function openModal(): void {
  clearFailedThumbnails()
  clearModalInert()
  modalOpen.value = true
  releaseModalInert = acquireShellMainInert()
  void nextTick(() => {
    if (modalCloseRef.value) modalCloseRef.value.focus()
    else focusFirstInContainer(modalRef.value)
  })
}

function closeModal(): void {
  modalOpen.value = false
  clearModalInert()
  void nextTick(() => restoreFocusTarget(pillTriggerRef.value))
}

function onDocumentPointerDown(event: PointerEvent): void {
  if (!pinned.value || !rootRef.value) return
  if (event.target instanceof Node && !rootRef.value.contains(event.target)) {
    closePopover()
  }
}

function onDocumentKeyDown(event: KeyboardEvent): void {
  if (modalOpen.value && event.key === 'Tab') {
    trapTabInContainer(event, modalRef.value)
    return
  }
  if (!isEscapeDismissEvent(event)) return
  if (modalOpen.value) {
    event.stopPropagation()
    closeModal()
  } else if (popoverOpen.value) {
    event.stopPropagation()
    closePopover()
  }
}

watch(itemCount, (count) => {
  if (count === 0) closePopover()
})

watch(pinned, (open) => {
  if (typeof document === 'undefined') return
  if (open) {
    document.addEventListener('pointerdown', onDocumentPointerDown)
  } else {
    document.removeEventListener('pointerdown', onDocumentPointerDown)
  }
})

watch([popoverOpen, modalOpen], ([pOpen, mOpen]) => {
  if (typeof document === 'undefined') return
  if (pOpen || mOpen) {
    document.addEventListener('keydown', onDocumentKeyDown, true)
  } else {
    document.removeEventListener('keydown', onDocumentKeyDown, true)
  }
})

// Lazy thumbnail loader (fetches PNG blobs only when popover or modal is open).
const thumbURLs = reactive<Record<string, string>>({})
const thumbLoading = reactive<Record<string, boolean>>({})
const thumbFailed = reactive<Record<string, boolean>>({})
const thumbForbidden = reactive<Record<string, boolean>>({})
const controllers = new Map<string, AbortController>()

function receiptForAttachment(attID: string): AgentKitAttachmentReceipt | undefined {
  if (props.drafts) {
    for (const draft of props.drafts) {
      if (draft.capture.state === 'ready' && draft.capture.attachmentID === attID) {
        return draft.capture.receipt
      }
    }
  }
  return props.attachmentReceipts?.find(receipt => receipt.id === attID)
}

function isForbiddenError(err: unknown): boolean {
  return Boolean(err && typeof err === 'object' && 'status' in err && (err as { status?: unknown }).status === 403)
}

function ensureThumbnail(attID: string): void {
  if (!attID || thumbURLs[attID] || thumbFailed[attID] || thumbForbidden[attID] || controllers.has(attID)) return
  const receipt = receiptForAttachment(attID)
  const fetchBlob = props.loadAttachment && receipt
    ? (signal: AbortSignal) => props.loadAttachment!(receipt, signal)
    : props.loadAttachmentByID
      ? (signal: AbortSignal) => props.loadAttachmentByID!(attID, signal)
      : null
  if (!fetchBlob) return
  const controller = new AbortController()
  controllers.set(attID, controller)
  thumbLoading[attID] = true
  void fetchBlob(controller.signal)
    .then((blob) => {
      if (controller.signal.aborted) return
      thumbURLs[attID] = URL.createObjectURL(blob)
    })
    .catch((err) => {
      if (controller.signal.aborted) return
      if (isForbiddenError(err)) thumbForbidden[attID] = true
      else thumbFailed[attID] = true
    })
    .finally(() => {
      if (controllers.get(attID) === controller) controllers.delete(attID)
      thumbLoading[attID] = false
    })
}

const activeAttachmentIDs = computed(() => {
  const ids = new Set<string>()
  if (props.drafts) {
    for (const draft of props.drafts) {
      if (draft.capture.state === 'ready' && draft.capture.attachmentID) {
        ids.add(draft.capture.attachmentID)
      }
    }
  } else if (props.annotations) {
    for (const ann of props.annotations) {
      if (ann.attachmentID) ids.add(ann.attachmentID)
    }
  }
  return Array.from(ids)
})

// Prune object URLs and abort fetches for attachments that were removed.
watch(activeAttachmentIDs, (ids) => {
  const keep = new Set(ids)
  for (const [id, controller] of controllers.entries()) {
    if (!keep.has(id)) {
      controller.abort()
      controllers.delete(id)
    }
  }
  for (const id of Object.keys(thumbURLs)) {
    if (!keep.has(id)) {
      URL.revokeObjectURL(thumbURLs[id])
      delete thumbURLs[id]
    }
  }
  for (const id of Object.keys(thumbLoading)) {
    if (!keep.has(id)) delete thumbLoading[id]
  }
  for (const id of Object.keys(thumbFailed)) {
    if (!keep.has(id)) delete thumbFailed[id]
  }
  for (const id of Object.keys(thumbForbidden)) {
    if (!keep.has(id)) delete thumbForbidden[id]
  }
})

// Clear transient failures on reopen so thumbnails retry automatically.
watch([popoverOpen, modalOpen], ([pOpen, mOpen], [prevP, prevM]) => {
  if ((pOpen && !prevP) || (mOpen && !prevM)) {
    for (const id of activeAttachmentIDs.value) {
      delete thumbFailed[id]
    }
  }
})

watch([popoverOpen, modalOpen, activeAttachmentIDs], ([pOpen, mOpen, ids]) => {
  if (!pOpen && !mOpen) return
  for (const id of ids) ensureThumbnail(id)
}, { immediate: true })

onBeforeUnmount(() => {
  clearCloseTimer()
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', onDocumentPointerDown)
    document.removeEventListener('keydown', onDocumentKeyDown, true)
  }
  clearModalInert()
  for (const controller of controllers.values()) controller.abort()
  controllers.clear()
  for (const url of Object.values(thumbURLs)) URL.revokeObjectURL(url)
})
</script>

<template>
  <!-- Composer tray mode: compact trigger + hover/click popover grouped by project -->
  <div
    v-if="isDraftMode && itemCount"
    ref="rootRef"
    class="agents-comments-composer"
    @pointerenter="onPointerEnter"
    @pointerleave="onPointerLeave"
  >
    <button
      type="button"
      class="agents-comments-trigger"
      :class="{ 'is-open': popoverOpen }"
      :aria-expanded="popoverOpen"
      aria-haspopup="dialog"
      @click="togglePopover"
    >
      <Loader2 v-if="anyCapturePending" class="k-spin" :size="13" :stroke-width="1.75" aria-hidden="true" />
      <MessageSquare v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
      <span>{{ countLabel }}</span>
    </button>

    <div
      v-if="popoverOpen"
      class="agents-comments-popover"
      role="dialog"
      aria-label="Preview comments to send"
      @pointerenter="onPointerEnter"
      @pointerleave="onPointerLeave"
    >
      <section
        v-for="group in draftGroups"
        :key="group.projectName"
        class="agents-comments-group"
      >
        <header class="agents-comments-group__header">
          <Layers :size="12" :stroke-width="1.75" aria-hidden="true" />
          <span class="agents-comments-group__name">{{ group.projectName }}</span>
          <span class="agents-comments-group__count">{{ group.items.length }}</span>
        </header>
        <ul class="agents-comments-cards">
          <li
            v-for="draft in group.items"
            :key="draft.annotation.id"
            class="agents-comment-card"
            :data-annotation-id="draft.annotation.id"
          >
            <div class="agents-comment-card__top">
              <span class="agents-comment-card__selector" :title="annotationSelectorLabel(draft.annotation)">
                {{ annotationSelectorLabel(draft.annotation) }}
              </span>
              <button
                type="button"
                class="k-icon-action k-icon-action--quiet agents-comment-card__remove"
                aria-label="Remove comment"
                @click="emit('remove', draft.annotation.id)"
              >
                <X :size="13" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
            <div v-if="draft.capture.state === 'ready' && thumbURLs[draft.capture.attachmentID]" class="agents-comment-card__media">
              <img
                class="agents-comment-card__thumb"
                :src="thumbURLs[draft.capture.attachmentID]"
                :alt="`Preview crop for ${annotationSelectorLabel(draft.annotation)}`"
              />
            </div>
            <div v-else-if="draft.capture.state === 'pending' || (draft.capture.state === 'ready' && thumbLoading[draft.capture.attachmentID])" class="agents-comment-card__status">
              <Loader2 class="k-spin" :size="12" :stroke-width="1.75" aria-hidden="true" />
              <span>Capturing picture…</span>
            </div>
            <div v-else-if="draft.capture.state === 'failed'" class="agents-comment-card__status" :title="draft.capture.error">
              <CameraOff :size="12" :stroke-width="1.75" aria-hidden="true" />
              <span>No picture</span>
            </div>
            <p class="agents-comment-card__text">{{ draft.annotation.comment }}</p>
          </li>
        </ul>
      </section>
    </div>
  </div>

  <!-- Sent-message mode: compact pill opening the Comments modal -->
  <div v-else-if="itemCount" class="agents-comments-sent">
    <button
      ref="pillTriggerRef"
      type="button"
      class="agents-comments-pill"
      :aria-expanded="modalOpen"
      aria-haspopup="dialog"
      @click="openModal"
    >
      <MessageSquare :size="13" :stroke-width="1.75" aria-hidden="true" />
      <span>{{ countLabel }}</span>
    </button>

    <Teleport to="body">
      <div
        v-if="modalOpen"
        class="k-modal-overlay"
        @click.self="closeModal"
      >
        <div
          ref="modalRef"
          class="k-modal k-modal--md k-modal--framed agents-comments-modal"
          role="dialog"
          aria-modal="true"
          aria-label="Comments"
          tabindex="-1"
        >
          <header class="k-modal__head agents-comments-modal__head">
            <div class="k-modal__head-main">
              <div class="k-modal__icon" aria-hidden="true">
                <MessageSquare :size="16" :stroke-width="1.75" />
              </div>
              <div>
                <h2 class="k-modal__title agents-comments-modal__title">Comments</h2>
                <p class="k-modal__subtitle">Preview comments attached to this message</p>
              </div>
            </div>
            <button
              ref="modalCloseRef"
              type="button"
              class="k-icon-action k-icon-action--quiet"
              aria-label="Close comments"
              @click="closeModal"
            >
              <X :size="16" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </header>
          <div class="k-modal__body agents-comments-modal__body">
            <section
              v-for="group in sentGroups"
              :key="group.projectName"
              class="agents-comments-group"
            >
              <header class="agents-comments-group__header">
                <Layers :size="12" :stroke-width="1.75" aria-hidden="true" />
                <span class="agents-comments-group__name">{{ group.projectName }}</span>
                <span class="agents-comments-group__count">{{ group.items.length }}</span>
              </header>
              <ul class="agents-comments-cards">
                <li
                  v-for="ann in group.items"
                  :key="ann.id"
                  class="agents-comment-modal-card"
                  :data-annotation-id="ann.id"
                >
                  <div class="agents-comment-modal-card__selector-row">
                    <span class="agents-comment-card__selector" :title="annotationSelectorLabel(ann)">
                      {{ annotationSelectorLabel(ann) }}
                    </span>
                    <span v-if="ann.target.locator && ann.pagePath" class="agents-comment-modal-card__path">
                      {{ ann.pagePath }}
                    </span>
                  </div>
                  <div v-if="ann.attachmentID" class="agents-comment-modal-card__frame">
                    <img
                      v-if="thumbURLs[ann.attachmentID]"
                      class="agents-comment-modal-card__img"
                      :src="thumbURLs[ann.attachmentID]"
                      :alt="`Preview crop for ${annotationSelectorLabel(ann)}`"
                    />
                    <div v-else-if="thumbForbidden[ann.attachmentID]" class="agents-comment-card__status">
                      <CameraOff :size="14" :stroke-width="1.75" aria-hidden="true" />
                      <span>Picture only visible to its author</span>
                    </div>
                    <div v-else-if="thumbFailed[ann.attachmentID]" class="agents-comment-card__status">
                      <CameraOff :size="14" :stroke-width="1.75" aria-hidden="true" />
                      <span>Picture unavailable</span>
                    </div>
                    <div v-else class="agents-comment-card__status">
                      <Loader2 class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
                      <span>Loading picture…</span>
                    </div>
                  </div>
                  <p v-else class="agents-comment-card__status">
                    <CameraOff :size="12" :stroke-width="1.75" aria-hidden="true" />
                    <span>No picture: sent as a description</span>
                  </p>
                  <p class="agents-comment-modal-card__text">{{ ann.comment }}</p>
                </li>
              </ul>
            </section>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>
