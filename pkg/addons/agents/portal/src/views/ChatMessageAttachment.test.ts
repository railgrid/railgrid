import { afterEach, describe, expect, it, vi } from 'vitest'
import { computed, effectScope, nextTick, onMounted, reactive, ref, watch } from 'vue'
import ts from 'typescript'

const { sanitizeSpy } = vi.hoisted(() => ({
  sanitizeSpy: vi.fn((html: string, _cfg?: unknown) =>
    html
      .replace(/<script[\s\S]*?<\/script>/gi, '')
      .replace(/\son\w+="[^"]*"/gi, ''),
  ),
}))

vi.mock('dompurify', () => ({
  default: {
    addHook: vi.fn(),
    sanitize: sanitizeSpy,
  },
}))
import {
  assistantAttachmentContentTypeKind,
  assistantAttachmentMetaLabel,
  assistantAttachmentSizeLabel,
  assistantAttachmentTypeLabel,
} from '@portal/agentkit/composerAttachments'
import {
  attachmentDisplayLabel,
  findMarkdownHeadingByAnchor,
  findTextMatches,
  formatAttachmentReaderStats,
  formatLineCountLabel,
  isMarkdownTextAttachment,
  isMonospaceTextAttachment,
  isPastedTextAttachment,
  MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES,
  MAX_TEXT_ATTACHMENT_HOVER_BYTES,
  MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES,
  MAX_TEXT_ATTACHMENT_READER_BYTES,
  saveBlobAsDownload,
  splitLineByMatches,
  splitTextAttachmentLines,
  summarizeTextAttachment,
} from '@portal/agentkit/textAttachment'
import { sanitizedDocumentMarkdown } from '@portal/agentkit/markdown'
import { useHoverDetailCard } from '@portal/agentkit/useHoverDetailCard'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import receiptsSource from '@portal/agentkit/AIAttachmentReceipts.vue?raw'
import readerSource from '@portal/agentkit/AITextAttachmentReader.vue?raw'
import threadsWorkspaceSource from './ThreadsWorkspace.vue?raw'
import agentDetailSource from './AgentDetail.vue?raw'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

function extractScriptSetup(sfc: string): string {
  const match = sfc.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)
  if (!match) throw new Error('missing <script setup lang="ts">')
  let src = match[1].replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*$/gm, '')
  const emitMarker = 'const emit = defineEmits<'
  const propsMarker = 'const props = withDefaults(defineProps<'
  const propsIdx = src.indexOf(propsMarker)
  if (propsIdx >= 0) {
    const endIdx = src.indexOf('\n})', propsIdx)
    if (endIdx < 0) throw new Error('could not locate end of props declaration')
    src = `${src.slice(0, propsIdx)}const props = __injectedProps${src.slice(endIdx + 3)}`
  }
  const emitIdx = src.indexOf(emitMarker)
  if (emitIdx >= 0) {
    const endIdx = src.indexOf('}>()', emitIdx)
    if (endIdx < 0) throw new Error('could not locate end of emit declaration')
    src = `${src.slice(0, emitIdx)}const emit = __injectedEmit${src.slice(endIdx + 4)}`
  }
  return src
}

function createReceiptsHarness(opts: {
  attachments: AgentKitAttachmentReceipt[]
  loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  copyTextToClipboard?: (text: string) => Promise<boolean>
}) {
  const scope = effectScope()
  const unmountCallbacks: Array<() => void> = []
  const body = extractScriptSetup(receiptsSource)
  const { outputText } = ts.transpileModule(body, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const props = reactive({
    attachments: opts.attachments,
    loadAttachment: opts.loadAttachment,
    gallerySource: 'user' as const,
    variant: 'compact' as const,
    canOpenText: true,
    downloadable: true,
  })
  const emit = vi.fn()
  const state = scope.run(() => {
    const fn = new Function(
      '__injectedProps', '__injectedEmit', 'computed', 'ref', 'watch', 'onBeforeUnmount',
      'AlertCircle', 'Check', 'ClipboardType', 'Copy', 'Download', 'FileIcon', 'FileCode2', 'FileText', 'Image', 'Loader2', 'Maximize2', 'RotateCcw',
      'AIHoverDetailCard', 'useHoverDetailCard', 'ensureAgentUIStyles', 'copyTextToClipboard',
      'assistantAttachmentContentTypeKind', 'assistantAttachmentMetaLabel', 'assistantAttachmentSizeLabel', 'assistantAttachmentTypeLabel',
      'attachmentDisplayLabel', 'formatLineCountLabel', 'isMonospaceTextAttachment', 'isPastedTextAttachment',
      'MAX_TEXT_ATTACHMENT_HOVER_BYTES', 'MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES', 'saveBlobAsDownload', 'summarizeTextAttachment',
      `${outputText}\nreturn { ensureHoverPreview, hover, hoverPreviews, hoveredFileCard, copyReceipt, downloadReceipt, actionError, copiedId, downloadedId }`,
    )
    return fn(
      props, emit, computed, ref, watch, (cb: () => void) => { unmountCallbacks.push(cb) },
      {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
      {}, useHoverDetailCard, () => {}, opts.copyTextToClipboard ?? (async () => true),
      assistantAttachmentContentTypeKind, assistantAttachmentMetaLabel, assistantAttachmentSizeLabel, assistantAttachmentTypeLabel,
      attachmentDisplayLabel, formatLineCountLabel, isMonospaceTextAttachment, isPastedTextAttachment,
      MAX_TEXT_ATTACHMENT_HOVER_BYTES, MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES, saveBlobAsDownload, summarizeTextAttachment,
    )
  }) as {
    ensureHoverPreview: (r: AgentKitAttachmentReceipt) => Promise<void>
    hover: { openNow: (payload: AgentKitAttachmentReceipt, el: unknown) => void }
    hoverPreviews: { value: Record<string, { status: string; excerpt?: string }> }
    hoveredFileCard: { value: { description: string; tabular: boolean; mono: boolean; actionLabel?: string } | null }
    copyReceipt: (r: AgentKitAttachmentReceipt) => Promise<void>
    downloadReceipt: (r: AgentKitAttachmentReceipt) => Promise<void>
    actionError: { value: { message: string } | null }
    copiedId: { value: string }
    downloadedId: { value: string }
  }
  return {
    props,
    state,
    emit,
    unmount: () => {
      for (const cb of unmountCallbacks) cb()
      scope.stop()
    },
  }
}

function createReaderHarness(opts: {
  receipt: AgentKitAttachmentReceipt
  loadAttachment: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  copyTextToClipboard: (text: string) => Promise<boolean>
  attachCodeCopy?: (root: ParentNode, selector?: string) => void
  richMarkdownHydrator?: { sync: (root: ParentNode) => void; dispose: () => void }
}) {
  const scope = effectScope()
  const unmountCallbacks: Array<() => void> = []
  const body = extractScriptSetup(readerSource)
  const { outputText } = ts.transpileModule(body, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const props = reactive({
    receipt: opts.receipt,
    loadAttachment: opts.loadAttachment,
    variant: 'modal' as const,
  })
  const emit = vi.fn()
  const hydrator = opts.richMarkdownHydrator ?? { sync: () => {}, dispose: () => {} }
  const state = scope.run(() => {
    const fn = new Function(
      '__injectedProps', '__injectedEmit', 'computed', 'nextTick', 'onMounted', 'ref', 'useId', 'watch', 'onBeforeUnmount',
      'AlertCircle', 'Check', 'ChevronDown', 'ChevronUp', 'ClipboardType', 'Copy', 'Download', 'FileCode2', 'FileText', 'Hash', 'Loader2', 'RotateCcw', 'Search', 'WrapText', 'X',
      'Tabs', 'assistantAttachmentSizeLabel', 'attachCodeCopy', 'sanitizedDocumentMarkdown', 'createRichMarkdownHydrator', 'ensureAgentUIStyles', 'copyTextToClipboard',
      'attachmentDisplayLabel', 'findMarkdownHeadingByAnchor', 'findTextMatches', 'formatAttachmentReaderStats', 'isMarkdownTextAttachment', 'isMonospaceTextAttachment', 'isPastedTextAttachment',
      'MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES', 'MAX_TEXT_ATTACHMENT_READER_BYTES', 'saveBlobAsDownload', 'splitLineByMatches', 'splitTextAttachmentLines', 'summarizeTextAttachment',
      `${outputText}\nreturn { loading, textContent, loadedBlob, truncatedToLimit, copied, actionError, query, effectiveQuery, copying, downloading, copyAll, downloadFile, lines, statsLabel, isMarkdown, viewMode, isFormattedMarkdown, renderedMarkdown, selectViewMode, markdownRef, onMarkdownClick, syncMarkdownEnhancements }`,
    )
    return fn(
      props, emit, computed, nextTick, onMounted, ref, () => 'reader-test-id', watch, (cb: () => void) => { unmountCallbacks.push(cb) },
      {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
      {}, assistantAttachmentSizeLabel, opts.attachCodeCopy ?? (() => {}), sanitizedDocumentMarkdown, () => hydrator, () => {}, opts.copyTextToClipboard,
      attachmentDisplayLabel, findMarkdownHeadingByAnchor, findTextMatches, formatAttachmentReaderStats, isMarkdownTextAttachment, isMonospaceTextAttachment, isPastedTextAttachment,
      MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES, MAX_TEXT_ATTACHMENT_READER_BYTES, saveBlobAsDownload, splitLineByMatches, splitTextAttachmentLines, summarizeTextAttachment,
    )
  }) as {
    loading: { value: boolean }
    textContent: { value: string }
    loadedBlob: { value: Blob | null }
    truncatedToLimit: { value: boolean }
    copied: { value: boolean }
    actionError: { value: string }
    query: { value: string }
    effectiveQuery: { value: string }
    copying: { value: boolean }
    downloading: { value: boolean }
    copyAll: () => Promise<void>
    downloadFile: () => Promise<void>
    lines: { value: string[] }
    statsLabel: { value: string }
    isMarkdown: { value: boolean }
    viewMode: { value: 'formatted' | 'raw' }
    isFormattedMarkdown: { value: boolean }
    renderedMarkdown: { value: string }
    selectViewMode: (id: string) => void
    markdownRef: { value: HTMLElement | null }
    onMarkdownClick: (event: MouseEvent) => void
    syncMarkdownEnhancements: () => void
  }
  return {
    props,
    state,
    unmount: () => {
      for (const cb of unmountCallbacks) cb()
      scope.stop()
    },
  }
}

const sampleReceipt: AgentKitAttachmentReceipt = {
  id: 'att-1',
  filename: 'scheduler.go',
  contentType: 'text/plain',
  sizeBytes: 128,
  sha256: 'a'.repeat(64),
  createdAt: '2026-12-29T00:00:00Z',
}

afterEach(() => {
  sanitizeSpy.mockClear()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('ChatMessage attachment review fixes', () => {
  it('scopes modal padding/overflow reset to .k-modal.agents-attachment-modal > .k-modal__body and caches workbench loaders', () => {
    expect(styleSource).toMatch(/\.k-modal\.agents-attachment-modal > \.k-modal__body\s*\{[\s\S]*padding:\s*0;[\s\S]*overflow:\s*hidden;/)
    expect(threadsWorkspaceSource).not.toContain('makeAttachmentLoader(')
    expect(agentDetailSource).not.toContain('makeAttachmentLoader(')
    expect(threadsWorkspaceSource).toContain('activeThreadAttachmentsById')
    expect(agentDetailSource).toContain('activeThreadAttachmentsById')
    expect(threadsWorkspaceSource).toContain('activeSessionID.value || payload.sessionID')
    expect(agentDetailSource).toContain('activeSessionID.value || payload.sessionID')
    expect(threadsWorkspaceSource).toContain('activeThreadAttachments.value.filter(entry => entry.sessionID === nextSessionID && entry.agent === nextAgent)')
    expect(agentDetailSource).toContain('activeThreadAttachments.value.filter(entry => entry.sessionID === info.id)')
  })

  it('aborts in-flight download on unmount and revokes object URL even when click throws', async () => {
    vi.useFakeTimers()
    let resolveFetch!: (blob: Blob) => void
    let capturedSignal!: AbortSignal
    const click = vi.fn()
    const remove = vi.fn()
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { createObjectURL: () => 'blob:test', revokeObjectURL })
    vi.stubGlobal('document', {
      createElement: () => ({ click, remove, href: '', download: '', rel: '' }),
      body: { append: vi.fn() },
    })

    const h1 = createReceiptsHarness({
      attachments: [sampleReceipt],
      loadAttachment: (_r, signal) => {
        capturedSignal = signal
        return new Promise<Blob>((resolve) => { resolveFetch = resolve })
      },
    })
    const pending = h1.state.downloadReceipt(sampleReceipt)
    h1.unmount()
    expect(capturedSignal.aborted).toBe(true)
    resolveFetch(new Blob(['hello']))
    await pending
    expect(click).not.toHaveBeenCalled()

    const clickThrows = vi.fn(() => { throw new Error('blocked') })
    const remove2 = vi.fn()
    vi.stubGlobal('document', {
      createElement: () => ({ click: clickThrows, remove: remove2, href: '', download: '', rel: '' }),
      body: { append: vi.fn() },
    })
    vi.stubGlobal('window', { setTimeout: globalThis.setTimeout })
    const h2 = createReceiptsHarness({
      attachments: [sampleReceipt],
      loadAttachment: async () => new Blob(['hello']),
    })
    await h2.state.downloadReceipt(sampleReceipt)
    expect(remove2).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(30_000)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:test')
    h2.unmount()
  })

  it('retries hover preview after transient error, falls back without loadAttachment, and uses mono instead of tabular for Go code', async () => {
    let calls = 0
    const fakeAnchor = {
      isConnected: true,
      getBoundingClientRect: () => ({ top: 100, bottom: 120, left: 40, right: 180 }),
    }
    const h = createReceiptsHarness({
      attachments: [sampleReceipt],
      loadAttachment: async () => {
        calls++
        if (calls === 1) throw new Error('temporary network error')
        return new Blob(['type Lease struct {\n\tID string\n}\n'])
      },
    })

    h.state.hover.openNow(sampleReceipt, fakeAnchor)
    await h.state.ensureHoverPreview(sampleReceipt)
    expect(h.state.hoverPreviews.value[sampleReceipt.id]?.status).toBe('error')

    await h.state.ensureHoverPreview(sampleReceipt)
    expect(calls).toBe(2)
    expect(h.state.hoverPreviews.value[sampleReceipt.id]?.status).toBe('ready')
    expect(h.state.hoveredFileCard.value?.mono).toBe(true)
    expect(h.state.hoveredFileCard.value?.tabular).toBe(false)
    h.unmount()

    const noLoader = createReceiptsHarness({ attachments: [sampleReceipt] })
    noLoader.state.hover.openNow(sampleReceipt, fakeAnchor)
    await noLoader.state.ensureHoverPreview(sampleReceipt)
    expect(noLoader.state.hoveredFileCard.value?.description).toBe('Preview unavailable')
    noLoader.unmount()
  })

  it('copies the full blob when the reader preview is truncated at 1 MiB', async () => {
    const fullText = 'x'.repeat(MAX_TEXT_ATTACHMENT_READER_BYTES + 25)
    const copiedTexts: string[] = []
    const h = createReaderHarness({
      receipt: { ...sampleReceipt, sizeBytes: fullText.length },
      loadAttachment: async () => new Blob([fullText], { type: 'text/plain' }),
      copyTextToClipboard: async (text) => {
        copiedTexts.push(text)
        return true
      },
    })
    await vi.waitFor(() => {
      expect(h.state.loading.value).toBe(false)
    })
    expect(h.state.truncatedToLimit.value).toBe(true)
    expect(h.state.textContent.value.length).toBe(MAX_TEXT_ATTACHMENT_READER_BYTES)

    await h.state.copyAll()
    expect(copiedTexts).toHaveLength(1)
    expect(copiedTexts[0].length).toBe(fullText.length)
    expect(h.state.copied.value).toBe(true)
    h.unmount()
  })

  it('cancels pending debounced search when switching receipts and clears stale actionError/hover when receipts leave', async () => {
    vi.useFakeTimers()
    const bigText = Array.from({ length: 600 }, (_, i) => `line ${i}`).join('\n')
    const receiptB: AgentKitAttachmentReceipt = { ...sampleReceipt, id: 'att-2', sha256: 'b'.repeat(64) }
    const h = createReaderHarness({
      receipt: sampleReceipt,
      loadAttachment: async () => new Blob([bigText], { type: 'text/plain' }),
      copyTextToClipboard: async () => true,
    })
    await nextTick()
    await vi.runAllTimersAsync()
    expect(h.state.loading.value).toBe(false)

    h.state.query.value = 'line 42'
    await nextTick()
    expect(h.state.effectiveQuery.value).toBe('')

    h.props.receipt = receiptB
    await nextTick()
    await vi.advanceTimersByTime(100)
    expect(h.state.effectiveQuery.value).toBe('')
    h.unmount()

    const fakeAnchor = {
      isConnected: true,
      getBoundingClientRect: () => ({ top: 100, bottom: 120, left: 40, right: 180 }),
    }
    const r = createReceiptsHarness({
      attachments: [sampleReceipt],
      loadAttachment: async () => { throw new Error('boom') },
    })
    r.state.hover.openNow(sampleReceipt, fakeAnchor)
    await r.state.downloadReceipt(sampleReceipt)
    expect(r.state.actionError.value?.message).toContain('boom')

    r.props.attachments = [receiptB]
    await nextTick()
    expect(r.state.actionError.value).toBeNull()
    expect(r.state.hoveredFileCard.value).toBeNull()
    r.unmount()
  })

  it('skips hover fetch for large text attachments and reuses cached small blobs across copy and download', async () => {
    vi.useFakeTimers()
    const fakeAnchor = {
      isConnected: true,
      getBoundingClientRect: () => ({ top: 100, bottom: 120, left: 40, right: 180 }),
    }

    // (a) Large text receipt (> 256 KiB): 0 loadAttachment calls on hover, shows large-file message.
    const largeReceipt: AgentKitAttachmentReceipt = {
      ...sampleReceipt,
      id: 'att-large',
      filename: 'huge-dump.log',
      sizeBytes: MAX_TEXT_ATTACHMENT_HOVER_FULL_COUNT_BYTES + 1,
    }
    const largeLoader = vi.fn(async () => new Blob(['should not fetch']))
    const hLarge = createReceiptsHarness({
      attachments: [largeReceipt],
      loadAttachment: largeLoader,
    })
    hLarge.state.hover.openNow(largeReceipt, fakeAnchor)
    await hLarge.state.ensureHoverPreview(largeReceipt)
    expect(largeLoader).not.toHaveBeenCalled()
    expect(hLarge.state.hoveredFileCard.value?.description).toBe('Large text file — open in reader or download to inspect.')
    expect(hLarge.state.hoveredFileCard.value?.actionLabel).toBe('Open attachment')
    expect(hLarge.state.hoveredFileCard.value?.mono).toBe(false)
    expect(hLarge.state.hoveredFileCard.value?.tabular).toBe(false)
    hLarge.unmount()

    // (b) Small text receipt (<= 256 KiB): hover fetches once; copyReceipt and downloadReceipt reuse cached blob.
    const copiedTexts: string[] = []
    const click = vi.fn()
    const remove = vi.fn()
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { createObjectURL: () => 'blob:cached', revokeObjectURL })
    vi.stubGlobal('document', {
      createElement: () => ({ click, remove, href: '', download: '', rel: '' }),
      body: { append: vi.fn() },
    })
    vi.stubGlobal('window', { setTimeout: globalThis.setTimeout })

    const smallLoader = vi.fn(async () => new Blob(['cached body\n'], { type: 'text/plain' }))
    const hSmall = createReceiptsHarness({
      attachments: [sampleReceipt],
      loadAttachment: smallLoader,
      copyTextToClipboard: async (text) => {
        copiedTexts.push(text)
        return true
      },
    })
    hSmall.state.hover.openNow(sampleReceipt, fakeAnchor)
    await hSmall.state.ensureHoverPreview(sampleReceipt)
    expect(smallLoader).toHaveBeenCalledTimes(1)

    await hSmall.state.copyReceipt(sampleReceipt)
    expect(copiedTexts).toEqual(['cached body\n'])
    expect(smallLoader).toHaveBeenCalledTimes(1)

    await hSmall.state.downloadReceipt(sampleReceipt)
    expect(click).toHaveBeenCalledTimes(1)
    expect(remove).toHaveBeenCalledTimes(1)
    expect(smallLoader).toHaveBeenCalledTimes(1)

    vi.advanceTimersByTime(30_000)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:cached')
    hSmall.unmount()
  })

  it('defaults markdown attachments to formatted GFM, supports raw toggle and raw copy, and resets view mode across receipt switches', async () => {
    const mdSource = [
      '# Blueprint',
      '',
      '**Railframe** uses `addon-backend`.',
      '',
      '- [x] Done task',
      '- [ ] Open task',
      '',
      '| File | Role |',
      '| --- | --- |',
      '| `main.go` | Entry |',
      '',
      '```mermaid',
      'flowchart LR',
      '  A --> B',
      '```',
      '',
      '<script>alert(1)</script><img src="x" onerror="alert(2)">',
    ].join('\n')
    const mdReceipt: AgentKitAttachmentReceipt = {
      ...sampleReceipt,
      id: 'att-md',
      filename: 'railframe_blueprint.md',
      contentType: 'text/markdown',
      sizeBytes: mdSource.length,
      sha256: 'c'.repeat(64),
    }
    const copiedTexts: string[] = []
    const h = createReaderHarness({
      receipt: mdReceipt,
      loadAttachment: async () => new Blob([mdSource], { type: 'text/markdown' }),
      copyTextToClipboard: async (text) => {
        copiedTexts.push(text)
        return true
      },
    })
    await vi.waitFor(() => {
      expect(h.state.loading.value).toBe(false)
    })

    expect(h.state.isMarkdown.value).toBe(true)
    expect(h.state.viewMode.value).toBe('formatted')
    expect(h.state.isFormattedMarkdown.value).toBe(true)

    const html = h.state.renderedMarkdown.value
    expect(html).toContain('<h1>Blueprint</h1>')
    expect(html).toContain('<strong>Railframe</strong>')
    expect(html).toContain('<code>addon-backend</code>')
    expect(html).toContain('<table>')
    expect(html).toContain('<thead>')
    expect(html).toContain('<tbody>')
    expect(html).toContain('type="checkbox"')
    expect(html).toContain('class="language-mermaid"')
    expect(html).not.toContain('<script')
    expect(html).not.toContain('onerror')
    expect(sanitizeSpy).toHaveBeenCalledWith(expect.any(String), { USE_PROFILES: { html: true } })

    h.state.selectViewMode('raw')
    expect(h.state.viewMode.value).toBe('raw')
    expect(h.state.isFormattedMarkdown.value).toBe(false)

    await h.state.copyAll()
    expect(copiedTexts).toEqual([mdSource])

    h.state.selectViewMode('formatted')
    expect(h.state.viewMode.value).toBe('formatted')
    expect(h.state.isFormattedMarkdown.value).toBe(true)

    // Switching to a non-markdown receipt resets viewMode to 'raw'; switching back resets to 'formatted'.
    h.props.receipt = sampleReceipt
    await nextTick()
    expect(h.state.isMarkdown.value).toBe(false)
    expect(h.state.viewMode.value).toBe('raw')

    h.props.receipt = mdReceipt
    await nextTick()
    expect(h.state.isMarkdown.value).toBe(true)
    expect(h.state.viewMode.value).toBe('formatted')
    h.unmount()
  })

  it('wires attachCodeCopy and richMarkdownHydrator when mounted, disposes on unmount, and scrolls in-document heading anchors', async () => {
    const attachCodeCopy = vi.fn()
    const hydrator = { sync: vi.fn(), dispose: vi.fn() }
    const scrollA = vi.fn()
    const scrollB = vi.fn()
    const headingA = { textContent: 'Phase 2', scrollIntoView: scrollA }
    const headingB = { textContent: 'Phase 2', scrollIntoView: scrollB }
    const fakeContainer = {
      querySelectorAll: vi.fn(() => [headingA, headingB]),
    } as unknown as HTMLElement

    class FakeElement {}
    vi.stubGlobal('Element', FakeElement)
    const mdReceipt: AgentKitAttachmentReceipt = {
      ...sampleReceipt,
      id: 'att-md-2',
      filename: 'guide.md',
      contentType: 'text/markdown',
      sizeBytes: 32,
      sha256: 'd'.repeat(64),
    }

    const h = createReaderHarness({
      receipt: mdReceipt,
      loadAttachment: async () => new Blob(['# Phase 2\n\n## Phase 2\n'], { type: 'text/markdown' }),
      copyTextToClipboard: async () => true,
      attachCodeCopy,
      richMarkdownHydrator: hydrator,
    })
    h.state.markdownRef.value = fakeContainer
    await vi.waitFor(() => {
      expect(h.state.loading.value).toBe(false)
    })
    await nextTick()
    expect(attachCodeCopy).toHaveBeenCalledWith(fakeContainer, '.k-ai-markdown pre')
    expect(hydrator.sync).toHaveBeenCalledWith(fakeContainer)

    // Hash anchor scrolls to the matching duplicate heading and prevents navigation.
    const preventHash = vi.fn()
    const hashAnchor = { getAttribute: (name: string) => (name === 'href' ? '#phase-2-1' : null) }
    const hashTarget = Object.assign(new FakeElement(), { closest: () => hashAnchor })
    h.state.onMarkdownClick({ target: hashTarget, preventDefault: preventHash } as unknown as MouseEvent)
    expect(preventHash).toHaveBeenCalledTimes(1)
    expect(scrollA).not.toHaveBeenCalled()
    expect(scrollB).toHaveBeenCalledWith({ block: 'start' })

    // External link click is not intercepted.
    const preventExt = vi.fn()
    const extAnchor = { getAttribute: (name: string) => (name === 'href' ? 'https://railgrid.ai' : null) }
    const extTarget = Object.assign(new FakeElement(), { closest: () => extAnchor })
    h.state.onMarkdownClick({ target: extTarget, preventDefault: preventExt } as unknown as MouseEvent)
    expect(preventExt).not.toHaveBeenCalled()

    // Toggling Raw -> Formatted re-runs attachCodeCopy and richMarkdownHydrator.sync.
    attachCodeCopy.mockClear()
    hydrator.sync.mockClear()
    h.state.selectViewMode('raw')
    await nextTick()
    h.state.selectViewMode('formatted')
    await nextTick()
    expect(attachCodeCopy).toHaveBeenCalledTimes(1)
    expect(attachCodeCopy).toHaveBeenCalledWith(fakeContainer, '.k-ai-markdown pre')
    expect(hydrator.sync).toHaveBeenCalledTimes(1)
    expect(hydrator.sync).toHaveBeenCalledWith(fakeContainer)

    // Unmount disposes hydrator and prevents post-unmount calls.
    attachCodeCopy.mockClear()
    hydrator.sync.mockClear()
    h.unmount()
    expect(hydrator.dispose).toHaveBeenCalledTimes(1)
    h.state.syncMarkdownEnhancements()
    expect(attachCodeCopy).not.toHaveBeenCalled()
    expect(hydrator.sync).not.toHaveBeenCalled()
  })
})
