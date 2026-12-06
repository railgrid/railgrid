import { describe, expect, it } from 'vitest'
import { imageURL, previewKind, safeLink, screenshotsOf, sha256Hex, textOf, verifiedBytes } from './run-artifacts'
import type { RunArtifactReceipt } from './types'

const encode = (s: string) => new TextEncoder().encode(s)
const b64 = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes))

async function receiptOf(name: string, text: string, mediaType = 'text/markdown'): Promise<RunArtifactReceipt> {
  const bytes = encode(text)
  return { name, mediaType, size: bytes.length, digest: (await sha256Hex(bytes))! }
}

describe('verifiedBytes', () => {
  it('takes bytes that hash to the receipt', async () => {
    const receipt = await receiptOf('report', '# report\n')
    const bytes = await verifiedBytes(receipt, { ...receipt, data: b64(encode('# report\n')) })
    expect(bytes && new TextDecoder().decode(bytes)).toBe('# report\n')
  })

  it('refuses bytes that do not, whatever the answer says of them', async () => {
    const receipt = await receiptOf('report', '# report\n')
    const swapped = encode('# evil!!\n')
    expect(await verifiedBytes(receipt, { ...receipt, data: b64(swapped) })).toBeNull()
    // an answer for another name, or one that claims another digest
    expect(await verifiedBytes(receipt, { ...receipt, name: 'other', data: b64(encode('# report\n')) })).toBeNull()
    expect(await verifiedBytes(receipt, { ...receipt, digest: 'ab', data: b64(encode('# report\n')) })).toBeNull()
    expect(await verifiedBytes(receipt, { ...receipt, data: '%%%' })).toBeNull()
  })
})

describe('previewKind', () => {
  it('previews text, JSON and raster images, never markup or the bundle', () => {
    expect(previewKind({ name: 'report', mediaType: 'text/markdown' })).toBe('text')
    expect(previewKind({ name: 'git-result.json', mediaType: 'application/json' })).toBe('json')
    expect(previewKind({ name: 'shot', mediaType: 'image/png' })).toBe('image')
    expect(previewKind({ name: 'screenshots.json', mediaType: 'application/json' })).toBe('screenshots')
    expect(previewKind({ name: 'page', mediaType: 'text/html' })).toBe('none')
    expect(previewKind({ name: 'logo', mediaType: 'image/svg+xml' })).toBe('none')
    expect(previewKind({ name: 'git-result.bundle', mediaType: 'application/x-git-bundle' })).toBe('none')
  })
})

describe('screenshotsOf', () => {
  it('keeps raster images only', () => {
    const png = b64(new Uint8Array([0x89, 0x50, 0x4e, 0x47]))
    const doc = JSON.stringify([
      { path: 'a.png', mediaType: 'image/png', data: png },
      { path: 'b.svg', mediaType: 'image/svg+xml', data: png },
      { path: 'c.png', mediaType: 'image/png', data: 42 },
    ])
    expect(screenshotsOf(encode(doc))).toEqual([{ path: 'a.png', url: `data:image/png;base64,${png}` }])
    expect(screenshotsOf(encode('not json'))).toEqual([])
  })
})

describe('the rest', () => {
  it('pretty-prints JSON and bounds text', () => {
    expect(textOf(encode('{"a":1}'), 'json').text).toBe('{\n  "a": 1\n}')
    expect(textOf(new Uint8Array(300 * 1024), 'text').truncated).toBe(true)
  })

  it('makes image URLs of raster types only, and links https only', () => {
    expect(imageURL(new Uint8Array([1, 2]), 'image/jpeg')).toBe('data:image/jpeg;base64,AQI=')
    expect(imageURL(new Uint8Array([1, 2]), 'image/svg+xml')).toBeNull()
    expect(safeLink('https://github.com/o/r/pull/7')).toBe('https://github.com/o/r/pull/7')
    expect(safeLink('javascript:alert(1)')).toBeNull()
  })
})
