// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Hydrates sanitized assistant Markdown images referencing
// `img[data-railgrid-attachment]` through an authenticated loader (ctx.fetch)
// into verified raster blob: URLs, with retryable fallback placeholders and
// deterministic lifecycle cleanup.

import { isValidAssistantAttachmentID } from './markdown'

export type AttachmentImageLoader = (attachmentID: string, signal: AbortSignal) => Promise<Blob>

const ALLOWED_RASTER_MIME = new Set([
  'image/png',
  'image/jpeg',
  'image/jpg',
  'image/webp',
  'image/gif',
])

const PLACEHOLDER_ATTR = 'data-railgrid-attachment-placeholder'

type CacheEntry = {
  status: 'loading' | 'ready' | 'error'
  url?: string
  error?: string
  naturalWidth?: number
  naturalHeight?: number
}

export interface AttachmentImageHydrator {
  sync(root: ParentNode | null | undefined, loader: AttachmentImageLoader | undefined): void
  dispose(): void
}

export interface AttachmentImageHydratorOptions {
  onImageReady?: (root: ParentNode) => void
}

function normalizedBlobMIME(blob: Blob | null | undefined): string {
  if (!blob || typeof blob.type !== 'string') return ''
  return blob.type.split(';')[0]?.trim().toLowerCase() ?? ''
}

function placeholderAnchor(img: HTMLImageElement): Element {
  const frame = img.closest?.('.k-ai-markdown-image-frame')
  return frame || img
}

function findPlaceholderSibling(anchor: Element, id: string): Element | null {
  const next = anchor.nextElementSibling
  if (!next) return null
  if (next.getAttribute?.(PLACEHOLDER_ATTR) === id) return next
  return null
}

function removePlaceholder(img: HTMLImageElement, id: string): void {
  const existing = findPlaceholderSibling(placeholderAnchor(img), id)
  existing?.remove()
}

function upsertPlaceholder(
  img: HTMLImageElement,
  id: string,
  state: 'loading' | 'error',
  text: string,
  onRetry?: () => void,
): void {
  const anchor = placeholderAnchor(img)
  const existing = findPlaceholderSibling(anchor, id)
  const doc = img.ownerDocument || document
  const el = doc.createElement('span')
  el.className = `k-ai-markdown-image-placeholder is-${state}`
  el.setAttribute(PLACEHOLDER_ATTR, id)
  el.setAttribute('role', 'status')

  const label = doc.createElement('span')
  label.className = 'k-ai-markdown-image-placeholder__label'
  label.textContent = text
  el.appendChild(label)

  if (state === 'error' && onRetry) {
    const btn = doc.createElement('button')
    btn.type = 'button'
    btn.className = 'k-ai-markdown-image-retry'
    btn.textContent = 'Retry'
    const altLabel = (img.getAttribute('alt') || 'image').trim()
    btn.setAttribute('aria-label', `Retry loading ${altLabel}`)
    btn.addEventListener('click', (event) => {
      event.preventDefault()
      event.stopPropagation()
      onRetry()
    })
    el.appendChild(btn)
  }

  if (existing) {
    existing.replaceWith(el)
  } else {
    anchor.after(el)
  }
}

export function createAttachmentImageHydrator(
  options: AttachmentImageHydratorOptions = {},
): AttachmentImageHydrator {
  const cache = new Map<string, CacheEntry>()
  const controllers = new Map<string, AbortController>()
  let currentLoader: AttachmentImageLoader | undefined
  let lastRoot: ParentNode | null = null
  let disposed = false

  function revokeURL(url: string | undefined): void {
    if (url && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(url)
    }
  }

  function clearCache(): void {
    for (const controller of controllers.values()) {
      controller.abort()
    }
    controllers.clear()
    for (const entry of cache.values()) {
      revokeURL(entry.url)
    }
    cache.clear()
  }

  function captureImageDimensions(img: HTMLImageElement, entry: CacheEntry): void {
    if (img.naturalWidth > 0 && img.naturalHeight > 0) {
      entry.naturalWidth = img.naturalWidth
      entry.naturalHeight = img.naturalHeight
      return
    }
    if (!img.dataset.railgridDimsBound && typeof img.addEventListener === 'function') {
      img.dataset.railgridDimsBound = '1'
      img.addEventListener('load', () => {
        if (disposed) return
        if (img.naturalWidth > 0 && img.naturalHeight > 0) {
          entry.naturalWidth = img.naturalWidth
          entry.naturalHeight = img.naturalHeight
        }
      }, { once: true })
    }
  }

  function applySingle(img: HTMLImageElement, loader: AttachmentImageLoader | undefined): void {
    const id = img.getAttribute('data-railgrid-attachment') || ''
    if (!isValidAssistantAttachmentID(id)) {
      img.removeAttribute('src')
      img.setAttribute('data-railgrid-attachment-state', 'error')
      upsertPlaceholder(img, id || 'invalid', 'error', 'Image unavailable')
      return
    }
    if (!loader) {
      img.removeAttribute('src')
      img.setAttribute('data-railgrid-attachment-state', 'error')
      upsertPlaceholder(img, id, 'error', 'Image unavailable')
      return
    }

    const entry = cache.get(id)
    if (entry?.status === 'ready' && entry.url) {
      removePlaceholder(img, id)
      if (img.getAttribute('src') !== entry.url) {
        img.setAttribute('src', entry.url)
      }
      img.setAttribute('data-railgrid-attachment-state', 'ready')
      if (entry.naturalWidth && entry.naturalHeight && !img.getAttribute('width') && !img.getAttribute('height')) {
        img.setAttribute('width', String(entry.naturalWidth))
        img.setAttribute('height', String(entry.naturalHeight))
      }
      if (!img.dataset.kGalleryFilename) {
        img.dataset.kGalleryFilename = (img.getAttribute('alt') || id).trim()
      }
      captureImageDimensions(img, entry)
      return
    }

    if (entry?.status === 'error') {
      img.removeAttribute('src')
      img.setAttribute('data-railgrid-attachment-state', 'error')
      const label = (img.getAttribute('alt') || 'Image').trim()
      upsertPlaceholder(img, id, 'error', `${label} · ${entry.error || 'Image unavailable'}`, () => {
        if (disposed || currentLoader !== loader) return
        cache.delete(id)
        if (lastRoot) sync(lastRoot, loader)
      })
      return
    }

    img.removeAttribute('src')
    img.setAttribute('data-railgrid-attachment-state', 'loading')
    upsertPlaceholder(img, id, 'loading', `Loading ${(img.getAttribute('alt') || 'image').trim()}…`)
    if (entry?.status === 'loading' || controllers.has(id)) return

    const controller = new AbortController()
    controllers.set(id, controller)
    cache.set(id, { status: 'loading' })

    void loader(id, controller.signal).then((blob) => {
      if (disposed || controller.signal.aborted || controllers.get(id) !== controller) return
      controllers.delete(id)
      const mime = normalizedBlobMIME(blob)
      if (!ALLOWED_RASTER_MIME.has(mime)) {
        cache.set(id, { status: 'error', error: 'Unsupported image format' })
        if (lastRoot) applyAll(lastRoot, loader)
        return
      }
      const url = URL.createObjectURL(blob)
      cache.set(id, { status: 'ready', url })
      if (lastRoot) {
        applyAll(lastRoot, loader)
        options.onImageReady?.(lastRoot)
      }
    }).catch((err: unknown) => {
      if (disposed || controller.signal.aborted || controllers.get(id) !== controller) return
      controllers.delete(id)
      const message = err instanceof Error && err.message.trim()
        ? err.message.trim()
        : 'Image unavailable'
      cache.set(id, { status: 'error', error: message })
      if (lastRoot) applyAll(lastRoot, loader)
    })
  }

  function applyAll(root: ParentNode, loader: AttachmentImageLoader | undefined): void {
    const imgs = root.querySelectorAll<HTMLImageElement>('img[data-railgrid-attachment]')
    imgs.forEach((img) => applySingle(img, loader))
  }

  function sync(root: ParentNode | null | undefined, loader: AttachmentImageLoader | undefined): void {
    if (disposed || !root) return
    if (loader !== currentLoader) {
      clearCache()
      currentLoader = loader
    }
    lastRoot = root
    applyAll(root, loader)
  }

  function dispose(): void {
    disposed = true
    lastRoot = null
    currentLoader = undefined
    clearCache()
  }

  return { sync, dispose }
}
