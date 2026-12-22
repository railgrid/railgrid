// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Coalesced, streaming-safe MutationObserver sync for whole-thread gallery mode.
// Defers re-collection onto an animation frame and skips intermediate frames while
// freshly patched v-html markdown images have not yet been wired by attachMarkdownImages.

import {
  collectTranscriptGalleryItems,
  galleryItemsSignature,
  sanitizeGalleryImageURL,
  type ImageGalleryItem,
} from '../portalkit/imageGallery'
import { MARKDOWN_GALLERY_IMAGE_SELECTOR } from './markdown'

export function hasUnwiredMarkdownImage(root: ParentNode): boolean {
  const imgs = root.querySelectorAll<HTMLImageElement>(MARKDOWN_GALLERY_IMAGE_SELECTOR)
  for (const img of Array.from(imgs)) {
    if (img.dataset.galleryWired) continue
    if (img.closest('.agents-trace-commentary, .agents-trace-reasoning')) continue
    if (img.closest('a[href]')) continue
    if (img.closest('.k-ai-markdown-image-frame')) continue
    const rawSrc = img.getAttribute('src') || ''
    if (sanitizeGalleryImageURL(rawSrc)) return true
  }
  return false
}

export interface TranscriptGallerySyncOptions {
  getRoot: () => ParentNode | null
  isOpen: () => boolean
  onUpdate: (items: ImageGalleryItem[]) => void
  onEmpty: () => void
  schedule?: (callback: () => void) => number
  cancel?: (handle: number) => void
  maxUnwiredDefers?: number
}

export interface TranscriptGallerySync {
  notifyMutation: () => void
  setSignature: (signature: string) => void
  stop: () => void
}

function defaultSchedule(callback: () => void): number {
  if (typeof requestAnimationFrame === 'function') return requestAnimationFrame(callback)
  return setTimeout(callback, 16) as unknown as number
}

function defaultCancel(handle: number): void {
  if (typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(handle)
    return
  }
  clearTimeout(handle)
}

export function createTranscriptGallerySync(options: TranscriptGallerySyncOptions): TranscriptGallerySync {
  const schedule = options.schedule ?? defaultSchedule
  const cancel = options.cancel ?? defaultCancel
  const maxUnwiredDefers = options.maxUnwiredDefers ?? 2

  let pendingHandle: number | null = null
  let deferCount = 0
  let lastSignature = ''

  function flush(): void {
    pendingHandle = null
    if (!options.isOpen()) {
      deferCount = 0
      return
    }
    const root = options.getRoot()
    if (!root) {
      deferCount = 0
      return
    }
    if (hasUnwiredMarkdownImage(root) && deferCount < maxUnwiredDefers) {
      deferCount += 1
      pendingHandle = schedule(flush)
      return
    }
    deferCount = 0
    const collected = collectTranscriptGalleryItems(root)
    if (!collected.length) {
      lastSignature = ''
      options.onEmpty()
      return
    }
    const items = collected.map((entry) => entry.item)
    const nextSignature = galleryItemsSignature(items)
    if (nextSignature === lastSignature) return
    lastSignature = nextSignature
    options.onUpdate(items)
  }

  return {
    notifyMutation(): void {
      if (!options.isOpen() || pendingHandle !== null) return
      pendingHandle = schedule(flush)
    },
    setSignature(signature: string): void {
      lastSignature = signature
    },
    stop(): void {
      if (pendingHandle !== null) {
        cancel(pendingHandle)
        pendingHandle = null
      }
      deferCount = 0
    },
  }
}
