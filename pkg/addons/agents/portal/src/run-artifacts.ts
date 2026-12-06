// What a repository run handed back, as the run page shows it (README,
// Repository runs). The add-on serves each artifact base64 in JSON, after
// checking it against its receipt; the page checks again, on the bytes it
// decoded, before it shows or saves anything: a preview of bytes that do not
// hash to the receipt is not shown. Only plain text, JSON and raster images
// (PNG, JPEG, WebP) are previewed, never markup: a harness wrote them.

import type { RunArtifactData, RunArtifactReceipt } from './types'

// The names the runner keeps for itself.
export const GIT_RESULT = 'git-result.json'
export const GIT_BUNDLE = 'git-result.bundle'
export const SCREENSHOTS = 'screenshots.json'

// Previews stop here; the download has the rest.
export const MAX_TEXT_PREVIEW = 256 * 1024

const IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/webp'])

export type PreviewKind = 'text' | 'json' | 'image' | 'screenshots' | 'none'

function baseType(mediaType: string | undefined): string {
  return (mediaType || '').split(';')[0]!.trim().toLowerCase()
}

/** How an artifact may be previewed: by its name and media type, never sniffed. */
export function previewKind(receipt: Pick<RunArtifactReceipt, 'name' | 'mediaType'>): PreviewKind {
  if (receipt.name === GIT_BUNDLE) return 'none'
  if (receipt.name === SCREENSHOTS) return 'screenshots'
  const type = baseType(receipt.mediaType)
  if (IMAGE_TYPES.has(type)) return 'image'
  if (type === 'application/json' || type.endsWith('+json') || receipt.name === GIT_RESULT) return 'json'
  if (type.startsWith('text/') && type !== 'text/html' && type !== 'text/xml') return 'text'
  if (/\.(md|txt|log|csv|diff|patch)$/i.test(receipt.name) && !type) return 'text'
  return 'none'
}

/** The bytes of a base64 string; null when it is not base64. */
export function decodeBase64(data: string): Uint8Array | null {
  try {
    const binary = atob(data)
    const out = new Uint8Array(binary.length)
    for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i)
    return out
  } catch {
    return null
  }
}

/** sha256 of bytes, lower-case hex; null where the browser offers no digest. */
export async function sha256Hex(bytes: Uint8Array): Promise<string | null> {
  const subtle = globalThis.crypto?.subtle
  if (!subtle) return null
  try {
    const digest = await subtle.digest('SHA-256', bytes as BufferSource)
    return Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, '0')).join('')
  } catch {
    return null
  }
}

/**
 * The artifact's bytes, when they are the receipt's: as long as it says,
 * hashing to its digest, and answered for the name that was asked and the
 * receipt the page holds. Null otherwise; nothing of it is shown.
 */
export async function verifiedBytes(expected: RunArtifactReceipt, got: RunArtifactData): Promise<Uint8Array | null> {
  if (got.name !== expected.name || got.digest !== expected.digest || got.size !== expected.size) return null
  const bytes = decodeBase64(got.data)
  if (!bytes || bytes.length !== expected.size) return null
  return await sha256Hex(bytes) === expected.digest ? bytes : null
}

/** Text of bytes, cut at the preview bound. */
export function textOf(bytes: Uint8Array, kind: PreviewKind): { text: string; truncated: boolean } {
  const truncated = bytes.length > MAX_TEXT_PREVIEW
  let text = new TextDecoder('utf-8', { fatal: false }).decode(truncated ? bytes.slice(0, MAX_TEXT_PREVIEW) : bytes)
  if (kind === 'json' && !truncated) {
    try { text = JSON.stringify(JSON.parse(text), null, 2) } catch { /* shown as it is */ }
  }
  return { text, truncated }
}

/** One screenshot from screenshots.json, ready to show. */
export interface Screenshot {
  path: string
  url: string
}

/**
 * The screenshots in screenshots.json ([{path, mediaType, data}], data
 * base64): only raster images, each as a data URL of its own media type.
 */
export function screenshotsOf(bytes: Uint8Array): Screenshot[] {
  let parsed: unknown
  try {
    parsed = JSON.parse(new TextDecoder().decode(bytes))
  } catch {
    return []
  }
  if (!Array.isArray(parsed)) return []
  const out: Screenshot[] = []
  for (const item of parsed.slice(0, 8)) {
    if (!item || typeof item !== 'object') continue
    const { path, mediaType, data } = item as { path?: unknown; mediaType?: unknown; data?: unknown }
    const type = baseType(typeof mediaType === 'string' ? mediaType : '')
    if (typeof path !== 'string' || typeof data !== 'string' || !IMAGE_TYPES.has(type) || !decodeBase64(data)) continue
    out.push({ path, url: `data:${type};base64,${data}` })
  }
  return out
}

/** A data URL of an image artifact's bytes, for a raster type only. */
export function imageURL(bytes: Uint8Array, mediaType: string | undefined): string | null {
  const type = baseType(mediaType)
  if (!IMAGE_TYPES.has(type)) return null
  let binary = ''
  for (let i = 0; i < bytes.length; i += 0x8000) binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return `data:${type};base64,${btoa(binary)}`
}

/** A pull request URL the page links to: https only. */
export function safeLink(url: string | undefined): string | null {
  if (!url) return null
  try {
    const parsed = new URL(url)
    return parsed.protocol === 'https:' ? parsed.toString() : null
  } catch {
    return null
  }
}

/** A human size. */
export function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`
  return `${(n / 1024 / 1024).toFixed(1)} MiB`
}
