<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AITranscript is the centered, readable column inside a caller-owned scroll
  root. It coordinates whole-thread image gallery viewing via event delegation
  across user attachment receipts and assistant reply markdown images.
-->
<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { ensureAgentUIStyles } from '../agentkit/styles'
import ImageGalleryViewer from '../portalkit/ImageGalleryViewer.vue'
import { collectTranscriptGalleryItems, type ImageGalleryItem } from '../portalkit/imageGallery'

ensureAgentUIStyles()

const rootRef = ref<HTMLElement | null>(null)
const galleryOpen = ref(false)
const galleryImages = ref<ImageGalleryItem[]>([])
const galleryIndex = ref(0)

const GALLERY_TRIGGER_SELECTOR = '.k-ai-attachment-receipt[data-k-gallery-ready="true"], .k-ai-markdown-image-frame:not([data-gallery-state="error"])'

let observer: MutationObserver | null = null

function stopObserving(): void {
  observer?.disconnect()
  observer = null
}

function syncGalleryImages(): void {
  if (!galleryOpen.value || !rootRef.value) return
  const collected = collectTranscriptGalleryItems(rootRef.value)
  if (!collected.length) {
    galleryOpen.value = false
    galleryImages.value = []
    return
  }
  galleryImages.value = collected.map((entry) => entry.item)
}

function startObserving(): void {
  stopObserving()
  if (typeof MutationObserver === 'undefined' || !rootRef.value) return
  observer = new MutationObserver(syncGalleryImages)
  observer.observe(rootRef.value, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['src', 'data-k-gallery-image', 'data-k-gallery-ready', 'data-gallery-state'],
  })
}

watch(galleryOpen, (open) => {
  if (open) startObserving()
  else stopObserving()
})

onBeforeUnmount(stopObserving)

function openGalleryForTarget(container: Element | null): void {
  if (!container || !rootRef.value) return
  const targetImg = container.querySelector<HTMLImageElement>('img[data-k-gallery-image]')
  if (!targetImg) return
  const collected = collectTranscriptGalleryItems(rootRef.value)
  const index = collected.findIndex((entry) => entry.img === targetImg)
  if (index < 0) return
  galleryImages.value = collected.map((entry) => entry.item)
  galleryIndex.value = index
  galleryOpen.value = true
}

function onDblClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  if (event.target.closest('.k-ai-image-expand, .k-ai-attachment-receipt__retry')) return
  const container = event.target.closest(GALLERY_TRIGGER_SELECTOR)
  if (!container) return
  event.preventDefault()
  openGalleryForTarget(container)
}

function onClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  const expandBtn = event.target.closest('.k-ai-image-expand')
  if (!expandBtn) return
  const container = expandBtn.closest(GALLERY_TRIGGER_SELECTOR)
  if (!container) return
  event.preventDefault()
  event.stopPropagation()
  openGalleryForTarget(container)
}
</script>

<template>
  <div
    ref="rootRef"
    class="k-ai-transcript"
    @dblclick="onDblClick"
    @click="onClick"
  >
    <slot />
    <ImageGalleryViewer
      :open="galleryOpen"
      :images="galleryImages"
      :initial-index="galleryIndex"
      @close="galleryOpen = false"
    />
  </div>
</template>
