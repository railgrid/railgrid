// Shared helpers and types for PortalKit's fullscreen ImageGalleryViewer.
// Uses zero @/ alias imports so exported add-on bundles stay self-contained.

export interface ImageGalleryItem {
  id: string
  src?: string
  file?: File
  alt?: string
  caption?: string
  filename?: string
  meta?: string
  sourceLabel?: string
  downloadFilename?: string
}

export const IMAGE_GALLERY_MIN_ZOOM = 0.25
export const IMAGE_GALLERY_MAX_ZOOM = 3
export const IMAGE_GALLERY_ZOOM_STEP = 0.25

export function clampGalleryIndex(index: number, length: number): number {
  if (!Number.isFinite(length) || length <= 0) return 0
  if (!Number.isFinite(index)) return 0
  return Math.max(0, Math.min(length - 1, Math.trunc(index)))
}

// Ignore backdrop clicks belonging to a multi-click sequence (e.g. a user
// double-clicking a thumbnail out of habit): click 1 opens the modal and
// click 2 (detail >= 2) lands on the newly opened backdrop.
export function shouldIgnoreGalleryBackdropClick(detail: number): boolean {
  return Number.isFinite(detail) && detail > 1
}

// Ignore an image double-click zoom if the viewer never observed a primary
// click (detail === 1) on the stage image since opening or navigating — which
// happens when click 1 opened the viewer from a thumbnail and click 2 landed
// on the enlarged image at the same screen coordinates.
export function shouldIgnoreGalleryDoubleClickZoom(detail: number, sawPrimaryImageClick: boolean): boolean {
  return Number.isFinite(detail) && detail > 1 && !sawPrimaryImageClick
}

function fnv1aHex(input: string): string {
  let hash = 0x811c9dc5
  for (let i = 0; i < input.length; i += 1) {
    hash ^= input.charCodeAt(i)
    hash = Math.imul(hash, 0x01000193)
  }
  return (hash >>> 0).toString(16).padStart(8, '0')
}

export function stableMarkdownImageID(scopeKey: string, src: string, occurrence: number): string {
  return `md-img-${fnv1aHex(`${scopeKey}\0${src}`)}-${occurrence}`
}

export function galleryItemsSignature(items: readonly ImageGalleryItem[]): string {
  return items
    .map((item) => `${item.id}\0${item.src ?? ''}\0${item.filename ?? ''}\0${item.caption ?? ''}\0${item.sourceLabel ?? ''}`)
    .join('\u0001')
}

export interface GallerySelectionResult {
  index: number
  activeID: string | null
  preserved: boolean
  empty: boolean
}

export function reconcileGallerySelection(
  images: readonly ImageGalleryItem[],
  currentIndex: number,
  activeID: string | null,
): GallerySelectionResult {
  if (!images.length) {
    return { index: 0, activeID: null, preserved: false, empty: true }
  }
  if (activeID !== null) {
    const preservedIdx = images.findIndex((item) => item.id === activeID)
    if (preservedIdx >= 0) {
      return { index: preservedIdx, activeID, preserved: true, empty: false }
    }
  }
  const clamped = clampGalleryIndex(currentIndex, images.length)
  return {
    index: clamped,
    activeID: images[clamped]?.id ?? null,
    preserved: false,
    empty: false,
  }
}

export function stepGalleryZoom(current: number, delta: number): number {
  const base = Number.isFinite(current) ? current : 1
  const next = Math.round((base + delta) * 100) / 100
  return Math.max(IMAGE_GALLERY_MIN_ZOOM, Math.min(IMAGE_GALLERY_MAX_ZOOM, next))
}

const SAFE_RASTER_DATA_URI_RE = /^data:image\/(?:png|jpeg|jpg|webp|gif);base64,[A-Za-z0-9+/=\s]+$/i

export function sanitizeGalleryImageURL(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (/^blob:/i.test(trimmed)) return trimmed
  if (/^https?:\/\//i.test(trimmed)) return trimmed
  if (/^\/(?!\/|\\)/.test(trimmed)) return trimmed
  if (SAFE_RASTER_DATA_URI_RE.test(trimmed)) return trimmed
  return null
}

function deriveFilenameFromURL(raw: string): string {
  if (!raw || /^blob:/i.test(raw) || /^data:/i.test(raw)) return 'Image'
  try {
    const base = raw.split('#')[0]?.split('?')[0] ?? ''
    const segment = base.split('/').filter(Boolean).pop() ?? ''
    if (!segment) return 'Image'
    return decodeURIComponent(segment)
  } catch {
    return 'Image'
  }
}

export function safeDownloadFilename(
  item: Pick<ImageGalleryItem, 'downloadFilename' | 'filename' | 'alt' | 'caption'>,
  fallbackExt = 'png',
): string {
  const raw = (item.downloadFilename || item.filename || item.alt || item.caption || 'image').trim()
  const cleaned = raw
    .replace(/\.{2,}[/\\]+/g, '')
    .replace(/[/\\]+/g, '-')
    .replace(/[^A-Za-z0-9._-]+/g, '-')
    .replace(/^[.-]+|[.-]+$/g, '')
  const base = cleaned || 'image'
  if (/\.[A-Za-z0-9]{2,5}$/.test(base)) return base
  const ext = fallbackExt.replace(/[^A-Za-z0-9]/g, '').toLowerCase() || 'png'
  return `${base}.${ext}`
}

export interface CollectedTranscriptGalleryItem {
  img: HTMLImageElement
  item: ImageGalleryItem
}

export function collectTranscriptGalleryItems(root: ParentNode): CollectedTranscriptGalleryItem[] {
  const nodes = Array.from(root.querySelectorAll<HTMLImageElement>('img[data-k-gallery-image]'))
  const out: CollectedTranscriptGalleryItem[] = []
  nodes.forEach((img, index) => {
    if (img.closest('.agents-trace-commentary, .agents-trace-reasoning')) return
    if (img.closest('[data-gallery-state="error"]')) return
    if (img.complete && img.naturalWidth === 0) return
    const rawSrc = img.currentSrc || img.getAttribute('src') || ''
    const src = sanitizeGalleryImageURL(rawSrc)
    if (!src) return
    const kind = img.dataset.kGalleryImage
    const filename = (img.dataset.kGalleryFilename || img.alt || '').trim() || deriveFilenameFromURL(src)
    const meta = (img.dataset.kGalleryMeta || '').trim()
    const alt = (img.alt || img.dataset.kGalleryFilename || 'Image').trim()
    const caption = (
      img.dataset.kGalleryCaption
      || img.title
      || (kind === 'assistant' ? img.alt : '')
      || ''
    ).trim()
    out.push({
      img,
      item: {
        id: img.dataset.kGalleryId || `transcript-img-${index}`,
        src,
        sourceLabel: kind === 'user' ? 'User attachment' : 'Assistant image',
        filename,
        meta: meta || undefined,
        alt,
        caption: caption || undefined,
        downloadFilename: img.dataset.kGalleryFilename || img.alt || 'image',
      },
    })
  })
  return out
}
