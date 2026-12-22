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
  assert.equal(collected[0].item.sourceLabel, 'User attachment')
  assert.equal(collected[0].item.meta, 'PNG · 1 KB')
  assert.equal(collected[1].item.id, 'a1')
  assert.equal(collected[1].item.sourceLabel, 'Assistant image')
  assert.equal(collected[1].item.caption, 'Architecture chart')
})

test('ImageGalleryViewer is read-only with Worksuite parity, filmstrip, and canonical CSS version 76', async () => {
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
  assert.match(viewerSrc, /next\.findIndex\(\(item\) => item\.id === activeImageID\)/)
  assert.match(viewerSrc, /case 'Home':/)
  assert.match(viewerSrc, /case 'End':/)
  assert.match(viewerSrc, /event\.altKey \|\| event\.ctrlKey \|\| event\.metaKey/)
  assert.match(viewerSrc, /\^\(\?:blob\|data\):/i)
  assert.match(viewerSrc, /scrollIntoView/)
  assert.doesNotMatch(viewerSrc, /Remove.*draft|Trash/i, 'gallery viewer must stay read-only')
  assert.doesNotMatch(viewerSrc, /@\/|backdrop-blur/)

  assert.match(uiCSS, /--railgrid-ui-core-version:\s*76;/)
  assert.match(uiCSS, /\.k-image-gallery\s*\{[\s\S]*?width:\s*100%;[\s\S]*?height:\s*100%;/)
  assert.doesNotMatch(uiCSS, /\.k-image-gallery\s*\{[^}]*100vw/)
  assert.match(uiCSS, /dialog\.k-image-gallery::backdrop\s*\{/)
  assert.match(uiCSS, /\.k-image-gallery__filmstrip\s*\{/)
  assert.match(uiCSS, /\.k-image-gallery__thumb\.is-active\s*\{/)
})
