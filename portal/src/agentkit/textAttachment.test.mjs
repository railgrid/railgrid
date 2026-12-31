import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file, deps = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (name in deps) return deps[name]
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const composerAttachments = await loadTS('composerAttachments.ts')
const textAttachment = await loadTS('textAttachment.ts', { './composerAttachments': composerAttachments })

test('isPastedTextAttachment and attachmentDisplayLabel label pasted-text.txt cleanly', () => {
  assert.equal(textAttachment.isPastedTextAttachment({ filename: 'pasted-text.txt', contentType: 'text/plain' }), true)
  assert.equal(textAttachment.isPastedTextAttachment({ filename: 'PASTED-TEXT.TXT', contentType: 'text/plain' }), true)
  assert.equal(textAttachment.isPastedTextAttachment({ filename: 'notes.txt', contentType: 'text/plain' }), false)
  assert.equal(textAttachment.isPastedTextAttachment({ filename: 'pasted-text.txt', contentType: 'application/octet-stream' }), false)

  assert.equal(textAttachment.attachmentDisplayLabel({ filename: 'pasted-text.txt', contentType: 'text/plain' }), 'Pasted text')
  assert.equal(textAttachment.attachmentDisplayLabel({ filename: 'scheduler.go', contentType: 'text/plain' }), 'scheduler.go')
})

test('isMarkdownTextAttachment detects markdown by extension first, then MIME type', () => {
  assert.equal(textAttachment.isMarkdownTextAttachment('README.md', 'text/plain'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('NOTES.MD', 'application/octet-stream'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('guide.markdown', 'text/plain'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('doc.mdown', 'text/plain'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('doc.mkd', 'text/plain'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('doc.mkdn', 'text/plain'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('notes', 'text/markdown'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('notes', 'text/x-markdown'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('notes', 'text/markdown; charset=utf-8'), true)
  assert.equal(textAttachment.isMarkdownTextAttachment('notes.txt', 'text/plain'), false)
  assert.equal(textAttachment.isMarkdownTextAttachment('notes.txt', 'text/markdown'), false)
  assert.equal(textAttachment.isMarkdownTextAttachment('scheduler.go', 'text/plain'), false)
  assert.equal(textAttachment.isMarkdownTextAttachment('pasted-text.txt', 'text/plain'), false)
  assert.equal(textAttachment.isMonospaceTextAttachment('doc.mkdn', 'text/plain'), false)
  assert.equal(textAttachment.isMarkdownTextAttachment('v1.2/README', 'text/markdown; charset=utf-8'), true)
  assert.equal(textAttachment.isMonospaceTextAttachment('v1.2/README', 'text/markdown; charset=utf-8'), false)
})

test('slugifyMarkdownHeading and findMarkdownHeadingByAnchor match GitHub anchors including duplicates and underscores', () => {
  assert.equal(textAttachment.slugifyMarkdownHeading('Railframe Blueprint & Add-on'), 'railframe-blueprint--add-on')
  assert.equal(textAttachment.slugifyMarkdownHeading('Phase 2: API / SDK'), 'phase-2-api--sdk')
  assert.equal(textAttachment.slugifyMarkdownHeading('render_ui & addon_backend'), 'render_ui--addon_backend')

  const headings = ['Overview', 'Railframe Blueprint & Add-on', 'Phase 2', 'Phase 2', 'Phase 2', 'render_ui & addon_backend']
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#overview'), 0)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#railframe-blueprint--add-on'), 1)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#railframe-blueprint-add-on'), 1)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#phase-2'), 2)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#phase-2-1'), 3)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#Phase%202-2'), -1)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#phase-2-2'), 4)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#render_ui--addon_backend'), 5)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#missing'), -1)
  assert.equal(textAttachment.findMarkdownHeadingByAnchor(headings, '#'), -1)
})

test('isMonospaceTextAttachment distinguishes prose documents from code and logs', () => {
  assert.equal(textAttachment.isMonospaceTextAttachment('pasted-text.txt', 'text/plain'), false)
  assert.equal(textAttachment.isMonospaceTextAttachment('README.md', 'text/markdown'), false)
  assert.equal(textAttachment.isMonospaceTextAttachment('scheduler.go', 'text/plain'), true)
  assert.equal(textAttachment.isMonospaceTextAttachment('config.json', 'application/json'), true)
  assert.equal(textAttachment.isMonospaceTextAttachment('cluster.log', 'text/plain'), true)
  assert.equal(textAttachment.isMonospaceTextAttachment('Dockerfile', 'text/plain'), true)
})

test('formatLineCountLabel and formatAttachmentReaderStats produce tabular-ready labels', () => {
  assert.equal(textAttachment.formatLineCountLabel(1), '1 line')
  assert.equal(textAttachment.formatLineCountLabel(1234), '1,234 lines')
  assert.equal(textAttachment.formatAttachmentReaderStats(13312, 214, 1942), '13.0 KiB · 214 lines · 1,942 words')
  assert.equal(textAttachment.formatAttachmentReaderStats(512, undefined, undefined), '512 B')
})

test('splitTextAttachmentLines and summarizeTextAttachment handle POSIX trailing newlines', () => {
  assert.deepEqual(textAttachment.splitTextAttachmentLines(''), [])
  assert.deepEqual(textAttachment.splitTextAttachmentLines('single'), ['single'])
  assert.deepEqual(textAttachment.splitTextAttachmentLines('a\nb\n'), ['a', 'b'])
  assert.deepEqual(textAttachment.splitTextAttachmentLines('a\r\nb\r\n'), ['a', 'b'])
  assert.deepEqual(textAttachment.splitTextAttachmentLines('a\nb\n\n'), ['a', 'b', ''])

  const empty = textAttachment.summarizeTextAttachment('')
  assert.deepEqual(empty, {
    lineCount: 0,
    wordCount: 0,
    excerpt: 'Empty text file',
    truncated: false,
  })

  const trailing = textAttachment.summarizeTextAttachment('first line\nsecond line\n')
  assert.equal(trailing.lineCount, 2)
  assert.equal(trailing.wordCount, 4)

  const sample = '# Title\r\n\r\nFirst line here.\nSecond line.\nThird line.\nFourth line.\nFifth line.'
  const summary = textAttachment.summarizeTextAttachment(sample, 4, 280)
  assert.equal(summary.lineCount, 7)
  assert.equal(summary.wordCount, 13)
  assert.equal(summary.truncated, true)
  assert.equal(summary.excerpt, '# Title\nFirst line here.\nSecond line.\nThird line.')
})

test('splitLineByMatches and findTextMatches match case-insensitively with cap enforcement', () => {
  const segments = textAttachment.splitLineByMatches('Hello foo and FOO!', 'foo')
  assert.deepEqual(segments, [
    { text: 'Hello ', match: false },
    { text: 'foo', match: true },
    { text: ' and ', match: false },
    { text: 'FOO', match: true },
    { text: '!', match: false },
  ])

  const found = textAttachment.findTextMatches(['a a a', 'b a'], 'a', 3)
  assert.equal(found.capped, true)
  assert.equal(found.matches.length, 3)
  assert.deepEqual(found.matches[0], { lineIndex: 0, start: 0, end: 1 })
})

test('saveBlobAsDownload forces opaque MIME type, rel=noopener, fallback filename, and try/finally cleanup', () => {
  const prevURL = globalThis.URL
  const prevDocument = globalThis.document
  const prevWindow = globalThis.window
  const createdBlobs = []
  const revokedUrls = []
  const scheduled = []
  const appended = []
  const anchors = []

  try {
    let nextId = 0
    globalThis.URL = {
      createObjectURL(blob) {
        createdBlobs.push(blob)
        nextId += 1
        return `blob:opaque-${nextId}`
      },
      revokeObjectURL(url) {
        revokedUrls.push(url)
      },
    }
    globalThis.window = {
      setTimeout(fn, delay) {
        scheduled.push({ fn, delay })
        return scheduled.length
      },
    }
    globalThis.document = {
      body: {
        append(node) {
          appended.push(node)
        },
      },
      createElement(tag) {
        assert.equal(tag, 'a')
        const anchor = {
          href: '',
          download: '',
          rel: '',
          clicked: 0,
          removed: 0,
          click() {
            this.clicked += 1
          },
          remove() {
            this.removed += 1
          },
        }
        anchors.push(anchor)
        return anchor
      },
    }

    textAttachment.saveBlobAsDownload(new Blob(['<script>alert(1)</script>'], { type: 'text/html' }), 'report.html')
    assert.equal(createdBlobs.length, 1)
    assert.equal(createdBlobs[0].type, 'application/octet-stream')
    assert.equal(anchors[0].href, 'blob:opaque-1')
    assert.equal(anchors[0].download, 'report.html')
    assert.equal(anchors[0].rel, 'noopener')
    assert.equal(anchors[0].clicked, 1)
    assert.equal(anchors[0].removed, 1)
    assert.equal(appended.length, 1)
    assert.equal(scheduled.length, 1)
    assert.equal(scheduled[0].delay, 30_000)

    // Empty filename falls back to 'attachment' and cleanup still runs when click() throws.
    globalThis.document.createElement = () => {
      const anchor = {
        href: '',
        download: '',
        rel: '',
        removed: 0,
        click() {
          throw new Error('blocked by browser')
        },
        remove() {
          this.removed += 1
        },
      }
      anchors.push(anchor)
      return anchor
    }

    assert.throws(
      () => textAttachment.saveBlobAsDownload(new Blob(['hello'], { type: 'text/plain' }), ''),
      /blocked by browser/,
    )
    assert.equal(anchors[1].download, 'attachment')
    assert.equal(anchors[1].rel, 'noopener')
    assert.equal(anchors[1].removed, 1)
    assert.equal(scheduled.length, 2)
    assert.equal(scheduled[1].delay, 30_000)

    for (const item of scheduled) item.fn()
    assert.deepEqual(revokedUrls, ['blob:opaque-1', 'blob:opaque-2'])
  } finally {
    globalThis.URL = prevURL
    globalThis.document = prevDocument
    globalThis.window = prevWindow
  }
})

test('AIAttachmentReceipts, AITextAttachmentReader, and AIHoverDetailCard preserve safety, layout, and review fixes', async () => {
  const receiptsSrc = await readFile(path.join(here, 'AIAttachmentReceipts.vue'), 'utf8')
  const readerSrc = await readFile(path.join(here, 'AITextAttachmentReader.vue'), 'utf8')
  const hoverCardSrc = await readFile(path.join(here, 'AIHoverDetailCard.vue'), 'utf8')
  const cssSrc = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

  assert.doesNotMatch(receiptsSrc, /v-html/)
  assert.equal((readerSrc.match(/v-html/g) ?? []).length, 1, 'AITextAttachmentReader must have exactly one v-html binding')
  assert.match(readerSrc, /v-html="renderedMarkdown"/)
  assert.match(readerSrc, /sanitizedDocumentMarkdown\(/)
  assert.match(readerSrc, /createRichMarkdownHydrator\(\)/)
  assert.match(readerSrc, /richMarkdownHydrator\.sync\(markdownRef\.value\)/)
  assert.match(readerSrc, /richMarkdownHydrator\.dispose\(\)/)
  assert.match(readerSrc, /attachCodeCopy\(markdownRef\.value, '\.k-ai-markdown pre'\)/)
  assert.match(readerSrc, /<Tabs[\s\S]*?:tabs="viewModeTabs"[\s\S]*?:active="viewMode"/)
  assert.match(readerSrc, /:role="isMarkdown && !loading && !error \? 'tabpanel' : 'region'"/)
  assert.match(readerSrc, /@click="onMarkdownClick"/)
  assert.match(readerSrc, /label: 'Formatted'/)
  assert.match(readerSrc, /label: 'Raw'/)
  assert.match(readerSrc, /'k-ai-text-reader__body--mono': !isFormattedMarkdown && \(isMono \|\| showLines\)/)
  assert.match(readerSrc, /'k-ai-text-reader__body--nowrap': !isFormattedMarkdown && !softWrap/)
  assert.match(readerSrc, /'k-ai-text-reader__body--markdown': isFormattedMarkdown/)
  assert.match(cssSrc, /\.k-ai-text-reader__mode-tabs\.k-tabs--secondary \.k-tab\s*\{/)
  assert.match(cssSrc, /\.k-ai-text-reader__body--markdown\s*\{[^}]*background:\s*var\(--color-surface-raised/)
  assert.match(cssSrc, /\.k-ai-text-reader__markdown\s*\{/)
  assert.match(cssSrc, /\.k-ai-prose del\s*\{/)
  assert.doesNotMatch(receiptsSrc, /:role="[^"]*\?\s*'button'/)
  assert.match(receiptsSrc, /ensureAgentUIStyles\(\)/)
  assert.match(receiptsSrc, /class="k-ai-attachment-receipt-file__trigger"/)
  assert.match(receiptsSrc, /class="k-ai-attachment-receipt-file__action"/)
  assert.match(receiptsSrc, /<AIHoverDetailCard/)
  assert.match(receiptsSrc, /:mono="Boolean\(hoveredFileCard\?\.mono\)"/)
  assert.doesNotMatch(receiptsSrc, /tabular:\s*isMonospaceTextAttachment/)
  assert.match(receiptsSrc, /!props\.loadAttachment\s*\?\s*'Preview unavailable'/)
  assert.match(receiptsSrc, /\(existing\.status === 'ready' \|\| existing\.status === 'loading'\)/)
  assert.match(receiptsSrc, /copyController\?\.abort\(\)/)
  assert.match(receiptsSrc, /downloadController\?\.abort\(\)/)
  assert.match(receiptsSrc, /k-ai-attachment-receipt-file--has-actions/)
  assert.match(receiptsSrc, /if \(actionError\.value && !allIDs\.has\(actionError\.value\.receipt\.id\)\)/)
  assert.match(receiptsSrc, /if \(hover\.state\.value && !allIDs\.has\(hover\.state\.value\.payload\.id\)\)/)
  assert.match(receiptsSrc, /receipt\.sizeBytes > MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES/)
  assert.match(receiptsSrc, /saveBlobAsDownload\(blob, receipt\.filename\)/)

  assert.match(readerSrc, /splitTextAttachmentLines/)
  assert.match(readerSrc, /MAX_TEXT_ATTACHMENT_READER_BYTES/)
  assert.match(readerSrc, /loadedBlob\.value \? await loadedBlob\.value\.text\(\) : textContent\.value/)
  assert.match(readerSrc, /const startOffset = lineMatchOffsets\.value\.get\(lineIndex\)[\s\S]*splitLineByMatches/)
  assert.match(readerSrc, /queryDebounceTimer = setTimeout\(/)
  assert.match(readerSrc, /clearTimers\(\)\s*copying\.value = false\s*downloading\.value = false/)
  assert.match(readerSrc, /copyController\?\.abort\(\)/)
  assert.match(readerSrc, /downloadController\?\.abort\(\)/)
  assert.match(readerSrc, /tabindex="0"/)
  assert.match(readerSrc, /copyTextToClipboard/)
  assert.match(readerSrc, /saveBlobAsDownload\(blob, props\.receipt\.filename\)/)
  assert.match(readerSrc, /aria-pressed="showLines"/)
  assert.match(readerSrc, /aria-pressed="softWrap"/)

  assert.match(hoverCardSrc, /mono\?: boolean/)
  assert.match(hoverCardSrc, /k-ai-hover-detail-card__desc--mono/)
  assert.match(cssSrc, /\.k-ai-hover-detail-card__desc--mono\s*\{/)
  assert.match(cssSrc, /\.k-ai-attachment-receipt-file\s*\{[\s\S]*padding:\s*4px 10px;/)
  assert.match(cssSrc, /\.k-ai-attachment-receipt-file--has-actions\s*\{\s*padding-right:\s*6px;/)
  assert.match(cssSrc, /\.k-ai-message--user \.k-ai-attachment-receipts\s*\{\s*justify-content:\s*flex-end;/)
  assert.match(cssSrc, /\.k-ai-message--user \.k-ai-attachment-receipts__error\s*\{\s*justify-content:\s*flex-end;/)
})
