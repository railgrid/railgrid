import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import source from './PreviewAnnotationsList.vue?raw'
import {
  annotationSelectorLabel,
  commentCountLabel,
  groupAnnotationsByProject,
  type DraftAnnotation,
} from '../annotations'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { PreviewAnnotation as ThreadPreviewAnnotation } from '@portal/agentkit/thread/types'

function extractScript(rawSFC: string): string {
  const raw = rawSFC.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  return raw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
}

function sampleDraft(id: string, projectName: string, attachmentID?: string): DraftAnnotation {
  const receipt: AgentKitAttachmentReceipt = {
    id: attachmentID || `att-${id}`,
    filename: `annotation-${id}.png`,
    contentType: 'image/png',
    sizeBytes: 120,
    sha256: 'abc',
    createdAt: '2026-12-24T00:00:00Z',
  }
  return {
    annotation: {
      id,
      projectName,
      comment: `Note for ${id}`,
      documentID: 'doc-1',
      pagePath: '/',
      viewport: { width: 1280, height: 800 },
      target: { tag: 'button', locator: `#${id}`, locatorStrategy: 'css' },
      ...(attachmentID ? { attachmentID } : {}),
    },
    capture: attachmentID
      ? { state: 'ready', attachmentID, receipt }
      : { state: 'pending' },
  }
}

function sampleAnnotation(id: string, projectName: string, attachmentID?: string): ThreadPreviewAnnotation {
  return {
    id,
    projectName,
    comment: `Sent note ${id}`,
    documentID: 'doc-1',
    pagePath: '/',
    viewport: { width: 1280, height: 800 },
    target: { tag: 'button', locator: `#${id}`, locatorStrategy: 'css' },
    ...(attachmentID ? { attachmentID } : {}),
  }
}

describe('PreviewAnnotationsList', () => {
  const origDocument = globalThis.document
  const origCreateObjectURL = URL.createObjectURL
  const origRevokeObjectURL = URL.revokeObjectURL

  let documentListeners: Map<string, Array<{ cb: EventListener; capture: boolean }>>
  let createObjectURL: ReturnType<typeof vi.fn>
  let revokeObjectURL: ReturnType<typeof vi.fn>
  let urlSeq = 0

  beforeEach(() => {
    urlSeq = 0
    documentListeners = new Map()
    const mockDocument = {
      addEventListener: vi.fn((type: string, cb: EventListener, capture?: boolean | AddEventListenerOptions) => {
        const list = documentListeners.get(type) ?? []
        list.push({ cb, capture: Boolean(capture === true || (typeof capture === 'object' && capture?.capture)) })
        documentListeners.set(type, list)
      }),
      removeEventListener: vi.fn((type: string, cb: EventListener, capture?: boolean | EventListenerOptions) => {
        const isCapture = Boolean(capture === true || (typeof capture === 'object' && capture?.capture))
        const list = documentListeners.get(type) ?? []
        documentListeners.set(type, list.filter(entry => !(entry.cb === cb && entry.capture === isCapture)))
      }),
    }
    Object.defineProperty(globalThis, 'document', { value: mockDocument, configurable: true })
    createObjectURL = vi.fn(() => `blob:mock-${++urlSeq}`)
    revokeObjectURL = vi.fn()
    Object.defineProperty(URL, 'createObjectURL', { value: createObjectURL, configurable: true })
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeObjectURL, configurable: true })
  })

  afterEach(() => {
    Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
    Object.defineProperty(URL, 'createObjectURL', { value: origCreateObjectURL, configurable: true })
    Object.defineProperty(URL, 'revokeObjectURL', { value: origRevokeObjectURL, configurable: true })
  })

  function mountComponent(propsInput: {
    drafts?: readonly DraftAnnotation[]
    annotations?: readonly ThreadPreviewAnnotation[]
    attachmentReceipts?: readonly AgentKitAttachmentReceipt[]
    loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
    loadAttachmentByID?: (id: string, signal: AbortSignal) => Promise<Blob>
  }) {
    const props = reactive({ ...propsInput })
    const emitted: Array<{ event: string; args: unknown[] }> = []
    const cleanups: Array<() => void> = []
    const compiled = ts.transpileModule(extractScript(source), {
      compilerOptions: {
        target: ts.ScriptTarget.ES2022,
        module: ts.ModuleKind.CommonJS,
      },
    }).outputText

    const scope = effectScope()
    const api = scope.run(() => {
      const fn = new Function(
        'computed',
        'nextTick',
        'onBeforeUnmount',
        'reactive',
        'ref',
        'watch',
        'annotationSelectorLabel',
        'commentCountLabel',
        'groupAnnotationsByProject',
        'acquireShellMainInert',
        'focusFirstInContainer',
        'isEscapeDismissEvent',
        'restoreFocusTarget',
        'trapTabInContainer',
        'defineProps',
        'defineEmits',
        `${compiled}
        return {
          isDraftMode,
          itemCount,
          countLabel,
          draftGroups,
          sentGroups,
          popoverOpen,
          modalOpen,
          pillTriggerRef,
          modalCloseRef,
          thumbURLs,
          thumbFailed,
          thumbForbidden,
          togglePopover,
          closePopover,
          openModal,
          closeModal,
        }`,
      )
      return fn(
        computed,
        nextTick,
        (cb: () => void) => cleanups.push(cb),
        reactive,
        ref,
        watch,
        annotationSelectorLabel,
        commentCountLabel,
        groupAnnotationsByProject,
        () => () => {},
        () => {},
        (e: KeyboardEvent) => e.key === 'Escape' && !e.defaultPrevented && !e.isComposing && e.keyCode !== 229,
        (target: HTMLElement | null) => { target?.focus?.() },
        () => {},
        () => props,
        () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
      )
    })!

    return {
      props,
      api,
      emitted,
      unmount() {
        for (const cb of cleanups) cb()
        scope.stop()
      },
    }
  }

  function dispatchKey(key: string) {
    const stopPropagation = vi.fn()
    for (const entry of [...(documentListeners.get('keydown') ?? [])]) {
      entry.cb({ key, stopPropagation } as unknown as KeyboardEvent)
    }
    return stopPropagation
  }

  it('keeps template wording, icons, and 403 author copy consistent', () => {
    expect(source).toContain('Picture only visible to its author')
    expect(source).toContain('Preview comments attached to this message')
    expect(source.match(/<Layers :size="12"/g)?.length).toBe(2)
  })

  it('composer mode lazily loads thumbnails, retries on reopen, revokes removed URLs, and closes on capture-phase Escape', async () => {
    let shouldFail = true
    const loadAttachment = vi.fn(async () => {
      if (shouldFail) throw new Error('transient')
      return new Blob(['png'], { type: 'image/png' })
    })
    const m = mountComponent({
      drafts: [sampleDraft('d1', 'app-a', 'att-1'), sampleDraft('d2', 'app-b', 'att-2')],
      loadAttachment,
    })

    expect(m.api.countLabel.value).toBe('2 Comments')
    expect(m.api.draftGroups.value.map((g: { projectName: string }) => g.projectName)).toEqual(['app-a', 'app-b'])
    expect(loadAttachment).not.toHaveBeenCalled()

    // First open fails transiently.
    m.api.togglePopover()
    await nextTick()
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(m.api.popoverOpen.value).toBe(true)
    expect(loadAttachment).toHaveBeenCalledTimes(2)
    expect(m.api.thumbFailed['att-1']).toBe(true)

    // Keydown listener is registered in capture phase and Escape closes popover.
    expect(documentListeners.get('keydown')?.some(e => e.capture)).toBe(true)
    const stop = dispatchKey('Escape')
    expect(stop).toHaveBeenCalled()
    expect(m.api.popoverOpen.value).toBe(false)
    await nextTick()

    // Reopening clears transient failure and retries cleanly.
    shouldFail = false
    m.api.togglePopover()
    await nextTick()
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(m.api.thumbFailed['att-1']).toBeUndefined()
    expect(m.api.thumbURLs['att-1']).toBe('blob:mock-1')
    expect(m.api.thumbURLs['att-2']).toBe('blob:mock-2')

    // Removing one draft revokes its object URL immediately without waiting for unmount.
    m.props.drafts = [sampleDraft('d1', 'app-a', 'att-1')]
    await nextTick()
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-2')
    expect(m.api.thumbURLs['att-2']).toBeUndefined()

    // Unmounting revokes remaining object URLs.
    m.unmount()
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-1')
  })

  it('sent modal manages focus, handles 403 author-only images, and closes on Escape', async () => {
    const loadAttachmentByID = vi.fn(async () => {
      throw Object.assign(new Error('forbidden'), { status: 403 })
    })
    const m = mountComponent({
      annotations: [sampleAnnotation('a1', 'app-a', 'att-foreign')],
      loadAttachmentByID,
    })

    const pillFocus = vi.fn()
    const closeFocus = vi.fn()
    m.api.pillTriggerRef.value = { focus: pillFocus }
    m.api.modalCloseRef.value = { focus: closeFocus }

    expect(m.api.countLabel.value).toBe('1 Comment')
    m.api.openModal()
    await nextTick()
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(m.api.modalOpen.value).toBe(true)
    expect(closeFocus).toHaveBeenCalled()
    expect(m.api.thumbForbidden['att-foreign']).toBe(true)
    expect(m.api.thumbFailed['att-foreign']).toBeUndefined()

    dispatchKey('Escape')
    await nextTick()
    expect(m.api.modalOpen.value).toBe(false)
    expect(pillFocus).toHaveBeenCalled()

    m.unmount()
  })
})
