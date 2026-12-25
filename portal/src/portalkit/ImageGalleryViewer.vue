<!--
  Shared read-only fullscreen image gallery lightbox built on native <dialog>
  semantics and Violet Circuit tokens (.k-image-gallery* in railgrid-ui.css).
  Uses relative imports only so exported add-on bundles stay self-contained.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronLeft, ChevronRight, Download, Minus, Plus, X } from 'lucide-vue-next'
import { containModalTab } from './modal-focus'
import {
  IMAGE_GALLERY_MAX_ZOOM,
  IMAGE_GALLERY_MIN_ZOOM,
  IMAGE_GALLERY_ZOOM_STEP,
  clampGalleryIndex,
  reconcileGallerySelection,
  safeDownloadFilename,
  sanitizeGalleryImageURL,
  shouldIgnoreGalleryBackdropClick,
  shouldIgnoreGalleryDoubleClickZoom,
  stepGalleryZoom,
  type ImageGalleryItem,
} from './imageGallery'

const props = withDefaults(defineProps<{
  open: boolean
  images: readonly ImageGalleryItem[]
  initialIndex?: number
  teleportTo?: string | false
}>(), {
  initialIndex: 0,
  teleportTo: 'body',
})

const emit = defineEmits<{
  close: []
}>()

const dialogRef = ref<HTMLDialogElement | null>(null)
const closeBtnEl = ref<HTMLButtonElement | null>(null)
const filmstripRef = ref<HTMLElement | null>(null)
const currentIndex = ref(0)
const zoom = ref(1)
const panX = ref(0)
const panY = ref(0)
const isPanning = ref(false)
const imageError = ref(false)
const objectUrlVersion = ref(0)

let previousFocus: HTMLElement | null = null
let activeImageID: string | null = null
let sawPrimaryImageClick = false
let panStartX = 0
let panStartY = 0
let panOriginX = 0
let panOriginY = 0

const objectUrlByFile = new Map<File, string>()

const activeImage = computed<ImageGalleryItem | null>(() => {
  if (!props.images.length) return null
  const idx = clampGalleryIndex(currentIndex.value, props.images.length)
  return props.images[idx] ?? null
})

const isVisible = computed(() => props.open && Boolean(activeImage.value))
const canPrev = computed(() => props.images.length > 1 && currentIndex.value > 0)
const canNext = computed(() => props.images.length > 1 && currentIndex.value < props.images.length - 1)
const zoomPercent = computed(() => `${Math.round(zoom.value * 100)}%`)

const dialogAriaLabel = computed(() => {
  const item = activeImage.value
  if (!item) return 'Image viewer'
  return item.filename || item.alt || item.caption || 'Image viewer'
})

// Pure read-only lookup; object URL lifecycle is managed inside syncObjectUrls().
function urlForItem(item: ImageGalleryItem | null | undefined): string {
  objectUrlVersion.value
  if (!item) return ''
  if (item.file) return objectUrlByFile.get(item.file) ?? ''
  return item.src ? (sanitizeGalleryImageURL(item.src) ?? '') : ''
}

const resolvedSrc = computed(() => urlForItem(activeImage.value))

const activeCaption = computed(() => {
  const item = activeImage.value
  if (!item) return ''
  const caption = (item.caption || '').trim()
  if (!caption) return ''
  if (item.filename && caption === item.filename) return ''
  return caption
})

function revokeObjectUrls(): void {
  if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    for (const url of objectUrlByFile.values()) {
      try {
        URL.revokeObjectURL(url)
      } catch {
        // ignore revoke failures
      }
    }
  }
  objectUrlByFile.clear()
  objectUrlVersion.value += 1
}

function syncObjectUrls(): void {
  if (!isVisible.value) {
    if (objectUrlByFile.size > 0) revokeObjectUrls()
    return
  }
  if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') return
  const activeFiles = new Set<File>()
  let changed = false
  for (const item of props.images) {
    if (!item.file) continue
    activeFiles.add(item.file)
    if (!objectUrlByFile.has(item.file)) {
      objectUrlByFile.set(item.file, URL.createObjectURL(item.file))
      changed = true
    }
  }
  for (const [file, url] of Array.from(objectUrlByFile.entries())) {
    if (activeFiles.has(file)) continue
    if (typeof URL.revokeObjectURL === 'function') {
      try {
        URL.revokeObjectURL(url)
      } catch {
        // ignore revoke failures
      }
    }
    objectUrlByFile.delete(file)
    changed = true
  }
  if (changed) objectUrlVersion.value += 1
}

function resetTransform(): void {
  zoom.value = 1
  panX.value = 0
  panY.value = 0
}

function handleClose(): void {
  emit('close')
}

function handleBackdropClick(event: MouseEvent): void {
  if (shouldIgnoreGalleryBackdropClick(event.detail)) return
  handleClose()
}

function handleStageImageClick(event: MouseEvent): void {
  if (event.detail === 1) {
    sawPrimaryImageClick = true
  }
}

function onCancel(event: Event): void {
  event.preventDefault()
  handleClose()
}

function goPrev(): void {
  if (!canPrev.value) return
  currentIndex.value -= 1
  activeImageID = props.images[currentIndex.value]?.id ?? null
  sawPrimaryImageClick = false
  imageError.value = false
  resetTransform()
}

function goNext(): void {
  if (!canNext.value) return
  currentIndex.value += 1
  activeImageID = props.images[currentIndex.value]?.id ?? null
  sawPrimaryImageClick = false
  imageError.value = false
  resetTransform()
}

function goTo(index: number): void {
  const next = clampGalleryIndex(index, props.images.length)
  if (next === currentIndex.value) return
  currentIndex.value = next
  activeImageID = props.images[next]?.id ?? null
  sawPrimaryImageClick = false
  imageError.value = false
  resetTransform()
}

function zoomBy(delta: number): void {
  const next = stepGalleryZoom(zoom.value, delta)
  zoom.value = next
  if (next <= 1) {
    panX.value = 0
    panY.value = 0
  }
}

function toggleDoubleClickZoom(event: MouseEvent): void {
  if (shouldIgnoreGalleryDoubleClickZoom(event.detail, sawPrimaryImageClick)) return
  if (zoom.value > 1) {
    resetTransform()
  } else {
    zoom.value = 2
  }
}

function handleWheel(event: WheelEvent): void {
  if (event.ctrlKey || event.metaKey) {
    event.preventDefault()
    zoomBy(event.deltaY < 0 ? IMAGE_GALLERY_ZOOM_STEP : -IMAGE_GALLERY_ZOOM_STEP)
  }
}

function handlePanMove(event: PointerEvent): void {
  if (!isPanning.value) return
  panX.value = panOriginX + (event.clientX - panStartX)
  panY.value = panOriginY + (event.clientY - panStartY)
}

function handlePanEnd(): void {
  isPanning.value = false
  if (typeof window === 'undefined') return
  window.removeEventListener('pointermove', handlePanMove)
  window.removeEventListener('pointerup', handlePanEnd)
  window.removeEventListener('pointercancel', handlePanEnd)
}

function handlePanStart(event: PointerEvent): void {
  if (zoom.value <= 1 || event.button !== 0) return
  event.preventDefault()
  isPanning.value = true
  panStartX = event.clientX
  panStartY = event.clientY
  panOriginX = panX.value
  panOriginY = panY.value
  window.addEventListener('pointermove', handlePanMove)
  window.addEventListener('pointerup', handlePanEnd)
  window.addEventListener('pointercancel', handlePanEnd)
}

function triggerBlobDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(new Blob([blob], { type: 'application/octet-stream' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  anchor.rel = 'noopener'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

async function handleDownload(): Promise<void> {
  const item = activeImage.value
  if (!item) return
  try {
    if (item.file) {
      const ext = item.file.type.split('/')[1]?.split(';')[0] || 'png'
      triggerBlobDownload(item.file, safeDownloadFilename(item, ext))
      return
    }
    const src = resolvedSrc.value
    if (!src) return
    if (/^(?:blob|data):/i.test(src)) {
      const response = await fetch(src)
      const blob = await response.blob()
      const ext = blob.type.split('/')[1]?.split(';')[0] || 'png'
      triggerBlobDownload(blob, safeDownloadFilename(item, ext))
      return
    }
    const anchor = document.createElement('a')
    anchor.href = src
    anchor.download = safeDownloadFilename(item)
    anchor.rel = 'noopener noreferrer'
    anchor.target = '_blank'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } catch {
    // Keep the gallery open if download fails silently.
  }
}

function handleGlobalKeydown(event: KeyboardEvent): void {
  if (!isVisible.value || event.isComposing || event.keyCode === 229) return
  const hasNavModifier = event.altKey || event.ctrlKey || event.metaKey
  switch (event.key) {
    case 'Escape':
      event.preventDefault()
      event.stopPropagation()
      handleClose()
      break
    case 'ArrowRight':
    case 'ArrowDown':
      if (hasNavModifier) return
      event.preventDefault()
      event.stopPropagation()
      goNext()
      break
    case 'ArrowLeft':
    case 'ArrowUp':
      if (hasNavModifier) return
      event.preventDefault()
      event.stopPropagation()
      goPrev()
      break
    case 'Home':
      if (hasNavModifier) return
      event.preventDefault()
      event.stopPropagation()
      goTo(0)
      break
    case 'End':
      if (hasNavModifier) return
      event.preventDefault()
      event.stopPropagation()
      goTo(props.images.length - 1)
      break
    case '+':
    case '=':
      event.preventDefault()
      event.stopPropagation()
      zoomBy(IMAGE_GALLERY_ZOOM_STEP)
      break
    case '-':
    case '_':
      event.preventDefault()
      event.stopPropagation()
      zoomBy(-IMAGE_GALLERY_ZOOM_STEP)
      break
    case '0':
      event.preventDefault()
      event.stopPropagation()
      resetTransform()
      break
  }
}

function restoreFocus(): void {
  const restore = previousFocus
  previousFocus = null
  if (restore && restore.isConnected) {
    restore.focus({ preventScroll: true })
  }
}

watch(
  isVisible,
  async (visible, wasVisible) => {
    if (visible && !wasVisible) {
      previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null
      currentIndex.value = clampGalleryIndex(props.initialIndex, props.images.length)
      activeImageID = props.images[currentIndex.value]?.id ?? null
      sawPrimaryImageClick = false
      imageError.value = false
      resetTransform()
      syncObjectUrls()
      if (typeof window !== 'undefined') {
        window.addEventListener('keydown', handleGlobalKeydown, true)
      }
      await nextTick()
      if (!isVisible.value) return
      if (dialogRef.value && !dialogRef.value.open && typeof dialogRef.value.showModal === 'function') {
        dialogRef.value.showModal()
      }
      closeBtnEl.value?.focus({ preventScroll: true })
    } else if (!visible && wasVisible) {
      if (typeof window !== 'undefined') {
        window.removeEventListener('keydown', handleGlobalKeydown, true)
      }
      handlePanEnd()
      if (dialogRef.value?.open && typeof dialogRef.value.close === 'function') {
        dialogRef.value.close()
      }
      activeImageID = null
      sawPrimaryImageClick = false
      revokeObjectUrls()
      imageError.value = false
      restoreFocus()
    }
  },
  { immediate: true },
)

watch([isVisible, () => props.images], syncObjectUrls, { immediate: true })

watch(
  [isVisible, currentIndex],
  async ([visible]) => {
    if (!visible) return
    await nextTick()
    const activeThumb = filmstripRef.value?.querySelector<HTMLElement>('.k-image-gallery__thumb.is-active')
    activeThumb?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  },
)

watch(
  () => props.images,
  (next) => {
    if (!props.open) return
    const result = reconcileGallerySelection(next, currentIndex.value, activeImageID)
    if (result.empty) {
      handleClose()
      return
    }
    currentIndex.value = result.index
    activeImageID = result.activeID
    if (!result.preserved) {
      sawPrimaryImageClick = false
      imageError.value = false
      resetTransform()
    }
  },
)

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', handleGlobalKeydown, true)
  }
  handlePanEnd()
  if (dialogRef.value?.open && typeof dialogRef.value.close === 'function') {
    dialogRef.value.close()
  }
  activeImageID = null
  sawPrimaryImageClick = false
  revokeObjectUrls()
  if (isVisible.value) restoreFocus()
})
</script>

<template>
  <Teleport :to="teleportTo || 'body'" :disabled="teleportTo === false">
    <dialog
      v-if="isVisible && activeImage"
      ref="dialogRef"
      class="k-image-gallery"
      data-image-gallery-viewer
      role="dialog"
      aria-modal="true"
      :aria-label="dialogAriaLabel"
      @cancel="onCancel"
      @keydown="containModalTab"
      @click.self="handleBackdropClick"
      @wheel="handleWheel"
    >
      <div class="k-image-gallery__header">
        <span v-if="activeImage.sourceLabel" class="k-badge k-badge--muted k-image-gallery__source">
          {{ activeImage.sourceLabel }}
        </span>
        <span v-if="activeImage.filename || activeImage.alt" class="k-image-gallery__filename">
          {{ activeImage.filename || activeImage.alt }}
        </span>
        <span v-if="activeImage.meta" class="k-image-gallery__meta">
          {{ activeImage.meta }}
        </span>
      </div>

      <div class="k-image-gallery__top-actions">
        <button
          type="button"
          class="k-image-gallery__btn"
          :disabled="!resolvedSrc || imageError"
          aria-label="Download image"
          title="Download image"
          @click="void handleDownload()"
        >
          <Download :size="18" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          ref="closeBtnEl"
          type="button"
          class="k-image-gallery__btn"
          aria-label="Close image viewer"
          title="Close (Esc)"
          @click="handleClose"
        >
          <X :size="18" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>

      <button
        v-if="images.length > 1"
        type="button"
        class="k-image-gallery__btn k-image-gallery__nav k-image-gallery__nav--prev"
        :disabled="!canPrev"
        aria-label="Previous image"
        title="Previous image (←)"
        @click.stop="goPrev"
      >
        <ChevronLeft :size="20" :stroke-width="1.75" aria-hidden="true" />
      </button>

      <button
        v-if="images.length > 1"
        type="button"
        class="k-image-gallery__btn k-image-gallery__nav k-image-gallery__nav--next"
        :disabled="!canNext"
        aria-label="Next image"
        title="Next image (→)"
        @click.stop="goNext"
      >
        <ChevronRight :size="20" :stroke-width="1.75" aria-hidden="true" />
      </button>

      <div class="k-image-gallery__stage" @click.self="handleBackdropClick">
        <div v-if="imageError || !resolvedSrc" class="k-image-gallery__status" role="alert">
          Image preview unavailable
        </div>
        <img
          v-else
          :src="resolvedSrc"
          :alt="activeImage.alt || activeImage.filename || 'Image'"
          class="k-image-gallery__img"
          :class="{ 'is-zoomed': zoom > 1, 'is-panning': isPanning }"
          :style="{ transform: `translate(${panX}px, ${panY}px) scale(${zoom})` }"
          draggable="false"
          @click="handleStageImageClick"
          @dblclick.stop="toggleDoubleClickZoom"
          @pointerdown="handlePanStart"
          @error="imageError = true"
        />
        <p v-if="activeCaption" class="k-image-gallery__caption">
          {{ activeCaption }}
        </p>
      </div>

      <div class="k-image-gallery__bottom">
        <div
          v-if="images.length > 1"
          ref="filmstripRef"
          class="k-image-gallery__filmstrip"
          role="tablist"
          aria-label="Gallery thumbnails"
        >
          <button
            v-for="(item, idx) in images"
            :key="item.id"
            type="button"
            class="k-image-gallery__thumb"
            :class="{ 'is-active': idx === currentIndex }"
            role="tab"
            :aria-selected="idx === currentIndex"
            :aria-label="`View ${item.filename || item.alt || `image ${idx + 1}`}`"
            :title="item.filename || item.alt || `Image ${idx + 1}`"
            @click.stop="goTo(idx)"
          >
            <img :src="urlForItem(item)" alt="" class="k-image-gallery__thumb-img" draggable="false" />
          </button>
        </div>

        <div class="k-image-gallery__bar">
          <div class="k-image-gallery__zoom-pill" role="group" aria-label="Image zoom controls">
            <button
              type="button"
              class="k-image-gallery__zoom-btn"
              :disabled="zoom <= IMAGE_GALLERY_MIN_ZOOM"
              aria-label="Zoom out"
              title="Zoom out (-)"
              @click="zoomBy(-IMAGE_GALLERY_ZOOM_STEP)"
            >
              <Minus :size="15" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="k-image-gallery__zoom-readout"
              title="Reset zoom (0)"
              @click="resetTransform"
            >
              {{ zoomPercent }}
            </button>
            <button
              type="button"
              class="k-image-gallery__zoom-btn"
              :disabled="zoom >= IMAGE_GALLERY_MAX_ZOOM"
              aria-label="Zoom in"
              title="Zoom in (+)"
              @click="zoomBy(IMAGE_GALLERY_ZOOM_STEP)"
            >
              <Plus :size="15" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
          <div class="k-image-gallery__counter" aria-live="polite">
            {{ currentIndex + 1 }} / {{ images.length }}
          </div>
        </div>
      </div>
    </dialog>
  </Teleport>
</template>
