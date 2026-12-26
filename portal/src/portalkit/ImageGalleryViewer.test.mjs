import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.dirname(new URL(import.meta.url).pathname)

async function loadHelper() {
  const source = await readFile(path.join(here, 'imageGallery.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

test('imageGallery helpers clamp indices, step zoom, and sanitize URLs safely', async () => {
  const g = await loadHelper()

  assert.equal(g.clampGalleryIndex(-3, 4), 0)
  assert.equal(g.clampGalleryIndex(2, 4), 2)
  assert.equal(g.clampGalleryIndex(9, 4), 3)
  assert.equal(g.clampGalleryIndex(1, 0), 0)

  assert.equal(g.stepGalleryZoom(1, 0.25), 1.25)
  assert.equal(g.stepGalleryZoom(3, 0.25), 3)
  assert.equal(g.stepGalleryZoom(0.25, -0.25), 0.25)
  assert.equal(g.stepGalleryZoom(1.1, 0.25), 1.35)

  assert.equal(g.sanitizeGalleryImageURL('blob:https://app.railgrid.ai/123'), 'blob:https://app.railgrid.ai/123')
  assert.equal(g.sanitizeGalleryImageURL('https://example.com/a.png'), 'https://example.com/a.png')
  assert.equal(g.sanitizeGalleryImageURL('/assets/shot.webp'), '/assets/shot.webp')
  assert.equal(g.sanitizeGalleryImageURL('data:image/png;base64,AQI='), 'data:image/png;base64,AQI=')

  // Reject unsafe schemes, protocol-relative URLs, and active SVG data URIs.
  assert.equal(g.sanitizeGalleryImageURL('javascript:alert(1)'), null)
  assert.equal(g.sanitizeGalleryImageURL('vbscript:msgbox(1)'), null)
  assert.equal(g.sanitizeGalleryImageURL('//evil.example/a.png'), null)
  assert.equal(g.sanitizeGalleryImageURL('/\\evil.example/a.png'), null)
  assert.equal(g.sanitizeGalleryImageURL('data:text/html;base64,PHNjcmlwdD4='), null)
  assert.equal(g.sanitizeGalleryImageURL('data:image/svg+xml;base64,PHN2Zz4='), null)

  assert.equal(g.safeDownloadFilename({ filename: 'trace screenshot' }, 'png'), 'trace-screenshot.png')
  assert.equal(g.safeDownloadFilename({ filename: '../secret/diagram.webp' }, 'png'), 'secret-diagram.webp')
  assert.equal(g.safeDownloadFilename({ alt: '' }, 'jpeg'), 'image.jpeg')
})

test('collectTranscriptGalleryItems excludes trace commentary, reasoning, errors, and unsafe URLs', async () => {
  const g = await loadHelper()
  const makeImg = ({ src, alt = '', dataset = {}, complete = true, naturalWidth = 100, excluded = false, errorFrame = false }) => ({
    currentSrc: src,
    getAttribute: (name) => (name === 'src' ? src : null),
    alt,
    title: '',
    dataset,
    complete,
    naturalWidth,
    closest: (selector) => {
      if (selector.includes('agents-trace-commentary') && excluded) return {}
      if (selector.includes('data-gallery-state="error"') && errorFrame) return {}
      return null
    },
  })

  const imgs = [
    makeImg({ src: 'blob:http://localhost/u1', alt: 'shot.png', dataset: { kGalleryImage: 'user', kGalleryId: 'u1', kGalleryFilename: 'shot.png', kGalleryMeta: 'PNG · 1 KB' } }),
    makeImg({ src: 'https://example.com/trace.png', alt: 'trace', dataset: { kGalleryImage: 'assistant' }, excluded: true }),
    makeImg({ src: 'https://example.com/broken.png', alt: 'broken', dataset: { kGalleryImage: 'assistant' }, errorFrame: true }),
    makeImg({ src: 'javascript:alert(1)', alt: 'xss', dataset: { kGalleryImage: 'assistant' } }),
    makeImg({ src: 'https://example.com/reply.png', alt: 'Architecture chart', dataset: { kGalleryImage: 'assistant', kGalleryId: 'a1' } }),
  ]

  const collected = g.collectTranscriptGalleryItems({ querySelectorAll: () => imgs })
  assert.equal(collected.length, 2)
  assert.equal(collected[0].item.id, 'u1')
  assert.equal('sourceLabel' in collected[0].item, false)
  assert.equal(collected[0].item.meta, 'PNG · 1 KB')
  assert.equal(collected[1].item.id, 'a1')
  assert.equal('sourceLabel' in collected[1].item, false)
  assert.equal(collected[1].item.caption, 'Architecture chart')
})

test('stableMarkdownImageID, galleryItemsSignature, and reconcileGallerySelection preserve open selection', async () => {
  const g = await loadHelper()

  // Deterministic across repeated calls and distinct by scope, src, and occurrence.
  const idA0 = g.stableMarkdownImageID('msg-1', 'https://example.com/a.png', 0)
  const idA0Again = g.stableMarkdownImageID('msg-1', 'https://example.com/a.png', 0)
  const idA1 = g.stableMarkdownImageID('msg-1', 'https://example.com/a.png', 1)
  const idOtherMsg = g.stableMarkdownImageID('msg-2', 'https://example.com/a.png', 0)
  assert.equal(idA0, idA0Again)
  assert.notEqual(idA0, idA1)
  assert.notEqual(idA0, idOtherMsg)

  const items = [
    { id: 'u1', src: 'blob:http://localhost/u1', filename: 'u1.png' },
    { id: idA0, src: 'https://example.com/a.png', filename: 'a.png' },
    { id: idA1, src: 'https://example.com/a.png', filename: 'a.png' },
  ]
  assert.equal(g.galleryItemsSignature(items), g.galleryItemsSignature([...items]))
  assert.notEqual(
    g.galleryItemsSignature(items),
    g.galleryItemsSignature([...items, { id: 'a2', src: 'https://example.com/b.png' }]),
  )

  // Streaming update keeps same IDs -> preserved at same index (zoom/pan kept).
  assert.deepEqual(g.reconcileGallerySelection(items, 1, idA0), {
    index: 1,
    activeID: idA0,
    preserved: true,
    empty: false,
  })

  // Earlier image inserted -> index shifts to follow activeID.
  const withPrepended = [{ id: 'u0', src: 'blob:http://localhost/u0' }, ...items]
  assert.deepEqual(g.reconcileGallerySelection(withPrepended, 1, idA0), {
    index: 2,
    activeID: idA0,
    preserved: true,
    empty: false,
  })

  // Later image removed -> activeID remains at same index.
  assert.deepEqual(g.reconcileGallerySelection(items.slice(0, 2), 1, idA0), {
    index: 1,
    activeID: idA0,
    preserved: true,
    empty: false,
  })

  // Active image removed -> clamps and sets preserved: false so viewer resets zoom/pan.
  assert.deepEqual(g.reconcileGallerySelection([items[0], items[2]], 2, idA0), {
    index: 1,
    activeID: idA1,
    preserved: false,
    empty: false,
  })

  // Empty list -> empty: true so viewer closes cleanly.
  assert.deepEqual(g.reconcileGallerySelection([], 0, idA0), {
    index: 0,
    activeID: null,
    preserved: false,
    empty: true,
  })
})

test('shouldIgnoreGalleryBackdropClick and shouldIgnoreGalleryDoubleClickZoom suppress stray opening multi-clicks', async () => {
  const g = await loadHelper()

  assert.equal(g.shouldIgnoreGalleryBackdropClick(2), true)
  assert.equal(g.shouldIgnoreGalleryBackdropClick(3), true)
  assert.equal(g.shouldIgnoreGalleryBackdropClick(1), false)
  assert.equal(g.shouldIgnoreGalleryBackdropClick(0), false)
  assert.equal(g.shouldIgnoreGalleryBackdropClick(Number.NaN), false)

  assert.equal(g.shouldIgnoreGalleryDoubleClickZoom(2, false), true)
  assert.equal(g.shouldIgnoreGalleryDoubleClickZoom(2, true), false)
  assert.equal(g.shouldIgnoreGalleryDoubleClickZoom(1, false), false)
  assert.equal(g.shouldIgnoreGalleryDoubleClickZoom(0, false), false)
})

test('ImageGalleryViewer is read-only with Worksuite parity, filmstrip, and canonical CSS version 79', async () => {
  const viewerSrc = await readFile(path.join(here, 'ImageGalleryViewer.vue'), 'utf8')
  const uiCSS = await readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8')

  assert.match(viewerSrc, /data-image-gallery-viewer/)
  assert.match(viewerSrc, /containModalTab/)
  assert.match(viewerSrc, /k-image-gallery__filmstrip/)
  assert.match(viewerSrc, /k-image-gallery__zoom-pill/)
  assert.match(viewerSrc, /k-image-gallery__counter/)
  assert.match(viewerSrc, /aria-label="Download image"/)
  assert.match(viewerSrc, /aria-label="Close image viewer"/)
  assert.match(viewerSrc, /const isVisible = computed\(\(\) => props\.open && Boolean\(activeImage\.value\)\)/)
  assert.match(viewerSrc, /function syncObjectUrls\(\): void/)
  assert.match(viewerSrc, /reconcileGallerySelection\(next, currentIndex\.value, activeImageID\)/)
  assert.match(viewerSrc, /shouldIgnoreGalleryBackdropClick/)
  assert.match(viewerSrc, /shouldIgnoreGalleryDoubleClickZoom/)
  assert.match(viewerSrc, /handleBackdropClick/)
  assert.match(viewerSrc, /handleStageImageClick/)
  assert.match(viewerSrc, /@click\.self="handleBackdropClick"/)
  assert.match(viewerSrc, /case 'Home':/)
  assert.match(viewerSrc, /case 'End':/)
  assert.match(viewerSrc, /event\.altKey \|\| event\.ctrlKey \|\| event\.metaKey/)
  assert.match(viewerSrc, /\^\(\?:blob\|data\):/i)
  assert.match(viewerSrc, /scrollIntoView/)
  assert.doesNotMatch(viewerSrc, /Remove.*draft|Trash/i, 'gallery viewer must stay read-only')
  assert.doesNotMatch(viewerSrc, /@\/|backdrop-blur/)
  assert.doesNotMatch(viewerSrc, /k-image-gallery__source|sourceLabel/)

  assert.match(uiCSS, /--railgrid-ui-core-version:\s*80;/)
  assert.match(uiCSS, /\.k-image-gallery\s*\{[\s\S]*?width:\s*100%;[\s\S]*?height:\s*100%;/)
  assert.doesNotMatch(uiCSS, /\.k-image-gallery\s*\{[^}]*100vw/)
  assert.match(uiCSS, /dialog\.k-image-gallery::backdrop\s*\{/)
  assert.match(uiCSS, /\.k-image-gallery__filmstrip\s*\{/)
  assert.match(uiCSS, /\.k-image-gallery__thumb\.is-active\s*\{/)
  assert.doesNotMatch(uiCSS, /\.k-image-gallery__source\b/)
})
