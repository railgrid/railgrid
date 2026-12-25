import { describe, expect, it } from 'vitest'
import {
  addAnnotation,
  annotationFromSelection,
  annotationKey,
  annotationLabel,
  annotationSelectorLabel,
  beginAnnotationCapture,
  captured,
  capturesPending,
  commentCountLabel,
  emptyAnnotations,
  endAnnotationCapture,
  groupAnnotationsByProject,
  hasThreadAnnotation,
  MAX_ANNOTATIONS,
  removeAnnotation,
  removeDraftAnnotationAndCleanup,
  setThreadAnnotations,
  threadAnnotations,
  turnInput,
  updateComment,
} from './annotations'
import type { PreviewBridgeAnnotationSelection } from './previewBridge'

function sampleSelection(overrides: Partial<PreviewBridgeAnnotationSelection> = {}): PreviewBridgeAnnotationSelection {
  return {
    documentID: 'doc-1',
    pagePath: '/todos?tab=open#top',
    viewport: { width: 1280.4, height: 720.2 },
    target: {
      tag: 'button',
      role: 'button',
      name: 'Add todo',
      locator: '#add',
      locatorStrategy: 'css',
      ancestors: ['form', 'main'],
      rect: { x: 10, y: 20, width: 100, height: 40 },
    },
    anchor: { x: 0.5, y: 0.5 },
    ...overrides,
  }
}

describe('annotations store', () => {
  it('normalizes path, viewport, and projectName from bridge selection', () => {
    const ann = annotationFromSelection(sampleSelection(), '  Make it green  ', 'my-app', 'ann-1')
    expect(ann.id).toBe('ann-1')
    expect(ann.projectName).toBe('my-app')
    expect(ann.comment).toBe('Make it green')
    expect(ann.pagePath).toBe('/todos')
    expect(ann.viewport).toEqual({ width: 1280, height: 720 })
    expect(ann.anchor).toEqual({ x: 0.5, y: 0.5 })
    expect(annotationLabel(ann)).toContain('button “Add todo” on /todos')

    const traversal = annotationFromSelection(sampleSelection({ pagePath: '/a/../b' }), 'x', 'my-app', 'ann-2')
    expect(traversal.pagePath).toBe('/')
  })

  it('tracks capture lifecycle and builds turnInput payload', () => {
    let state = emptyAnnotations()
    const a1 = annotationFromSelection(sampleSelection(), 'First note', 'app-a', 'ann-1')
    const a2 = annotationFromSelection(sampleSelection(), 'Second note', 'app-b', 'ann-2')
    state = addAnnotation(state, a1)
    state = addAnnotation(state, a2)
    expect(capturesPending(state)).toBe(true)

    const receipt = {
      id: 'att-1',
      filename: 'annotation-ann-1.png',
      contentType: 'image/png',
      sizeBytes: 1234,
      sha256: 'abc123',
      createdAt: '2026-12-24T00:00:00Z',
    }
    state = captured(state, 'ann-1', { attachmentID: 'att-1', receipt })
    expect(capturesPending(state)).toBe(true)

    state = captured(state, 'ann-2', { error: 'browser offline' })
    expect(capturesPending(state)).toBe(false)

    const out = turnInput(state)
    expect(out.annotations).toHaveLength(2)
    expect(out.annotations[0].attachmentID).toBe('att-1')
    expect(out.annotations[1].attachmentID).toBeUndefined()
    expect(out.attachmentIDs).toEqual(['att-1'])
    expect(out.receipts).toEqual([receipt])

    state = updateComment(state, 'ann-1', 'Updated note')
    expect(state.drafts[0].annotation.comment).toBe('Updated note')
    state = removeAnnotation(state, 'ann-2')
    expect(state.drafts).toHaveLength(1)
  })

  it('enforces max annotations per turn and scopes drafts per thread', () => {
    let state = emptyAnnotations()
    for (let i = 0; i < MAX_ANNOTATIONS + 2; i += 1) {
      state = addAnnotation(state, annotationFromSelection(sampleSelection(), `Note ${i}`, 'app-a', `ann-${i}`))
    }
    expect(state.drafts).toHaveLength(MAX_ANNOTATIONS)

    const keyA = annotationKey('c1', 'builder', 'session-a')
    const keyB = annotationKey('c1', 'builder', 'session-b')
    expect(annotationKey('c1', 'builder', '')).toBe('')
    setThreadAnnotations(keyA, state)
    expect(threadAnnotations(keyA).drafts).toHaveLength(MAX_ANNOTATIONS)
    expect(threadAnnotations(keyB).drafts).toHaveLength(0)
    setThreadAnnotations(keyA, emptyAnnotations())
    expect(threadAnnotations(keyA).drafts).toHaveLength(0)
  })

  it('aborts in-flight captures and cleans up ready attachments on remove', () => {
    const key = annotationKey('c1', 'builder', 'session-cleanup')
    const pending = annotationFromSelection(sampleSelection(), 'Pending note', 'app-a', 'ann-p')
    const ready = annotationFromSelection(sampleSelection(), 'Ready note', 'app-a', 'ann-r')
    const receipt = {
      id: 'att-ready',
      filename: 'annotation-ann-r.png',
      contentType: 'image/png',
      sizeBytes: 100,
      sha256: 'abc',
      createdAt: '2026-12-24T00:00:00Z',
    }
    let state = emptyAnnotations()
    state = addAnnotation(state, pending)
    state = addAnnotation(state, ready)
    state = captured(state, 'ann-r', { attachmentID: 'att-ready', receipt })
    setThreadAnnotations(key, state)

    expect(hasThreadAnnotation(key, 'ann-p')).toBe(true)
    const controller = beginAnnotationCapture(key, 'ann-p')
    const deleted: string[] = []
    expect(removeDraftAnnotationAndCleanup(key, 'ann-p', id => deleted.push(id))).toBe(true)
    expect(controller.signal.aborted).toBe(true)
    expect(hasThreadAnnotation(key, 'ann-p')).toBe(false)
    expect(deleted).toEqual([])
    endAnnotationCapture(key, 'ann-p', controller)

    expect(removeDraftAnnotationAndCleanup(key, 'ann-r', id => deleted.push(id))).toBe(true)
    expect(deleted).toEqual(['att-ready'])
    expect(removeDraftAnnotationAndCleanup(key, 'missing', id => deleted.push(id))).toBe(false)
    expect(threadAnnotations(key).drafts).toHaveLength(0)
  })

  it('formats comment labels and groups items by project preserving order', () => {
    expect(commentCountLabel(1)).toBe('1 Comment')
    expect(commentCountLabel(2)).toBe('2 Comments')

    const withLocator = annotationFromSelection(sampleSelection(), 'Fix spacing', 'alpha', 'ann-l')
    expect(annotationSelectorLabel(withLocator)).toBe('#add')

    const withoutLocator = annotationFromSelection(
      sampleSelection({ target: { tag: 'button', name: 'Save' } }),
      'Rename',
      'beta',
      'ann-n',
    )
    expect(annotationSelectorLabel(withoutLocator)).toBe('button “Save” on /todos')

    const groups = groupAnnotationsByProject([
      { id: '1', projectName: 'alpha' },
      { id: '2', projectName: 'beta' },
      { id: '3', projectName: 'alpha' },
      { id: '4' },
    ])
    expect(groups).toEqual([
      { projectName: 'alpha', items: [{ id: '1', projectName: 'alpha' }, { id: '3', projectName: 'alpha' }] },
      { projectName: 'beta', items: [{ id: '2', projectName: 'beta' }] },
      { projectName: 'Preview', items: [{ id: '4' }] },
    ])
  })
})
