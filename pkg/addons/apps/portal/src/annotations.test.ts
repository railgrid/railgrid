import { describe, expect, it } from 'vitest'
import {
  addAnnotation, annotationFromSelection, annotationKey, annotationLabel, annotationsOf, captured, capturesPending, emptyAnnotations,
  MAX_ANNOTATIONS, pagePathOf, projectAnnotations, removeAnnotation, setProjectAnnotations, turnInput, updateComment,
} from './annotations'
import { attachmentsOf, mergeOptimistic, project, emptyState, applyEvent } from './assistant/reducer'
import type { PreviewBridgeAnnotationSelection } from './previewBridge'

const selection: PreviewBridgeAnnotationSelection = {
  documentID: 'doc-1',
  pagePath: '/todos?filter=open#top',
  viewport: { width: 390.4, height: 700 },
  target: { tag: 'button', role: 'button', name: 'Add todo', text: 'Add', locator: '#add', locatorStrategy: 'css', ancestors: ['form', 'main'], rect: { x: 10, y: 20, width: 80, height: 32 } },
  anchor: { x: 0.5, y: 0.5 },
}

describe('an annotation of a selection', () => {
  it('keeps the element, the page path without its query, and the note', () => {
    const a = annotationFromSelection(selection, '  Make this green  ', 'ann-1')
    expect(a).toMatchObject({ id: 'ann-1', comment: 'Make this green', documentID: 'doc-1', pagePath: '/todos', viewport: { width: 390, height: 700 }, anchor: { x: 0.5, y: 0.5 } })
    expect(a.target.locator).toBe('#add')
    expect(annotationLabel(a)).toBe('button “Add todo” on /todos')
  })

  it('keeps no anchor without a rectangle to anchor it in', () => {
    const a = annotationFromSelection({ ...selection, target: { tag: 'p', text: 'Hello' } }, 'x', 'ann-2')
    expect(a.anchor).toBeUndefined()
    expect(annotationLabel(a)).toBe('p “Hello” on /todos')
  })

  it('refuses a page path a turn would refuse', () => {
    expect(pagePathOf('//evil.example/x')).toBe('/')
    expect(pagePathOf('/a/../b')).toBe('/')
    expect(pagePathOf('')).toBe('/')
  })
})

describe('the drafts', () => {
  it('wait for their picture, and go with it once taken', () => {
    let state = addAnnotation(emptyAnnotations(), annotationFromSelection(selection, 'one', 'a1'))
    state = addAnnotation(state, annotationFromSelection(selection, 'two', 'a2'))
    expect(capturesPending(state)).toBe(true)
    state = captured(state, 'a1', { attachmentID: 'att-1' })
    state = captured(state, 'a2', { error: 'no browser' })
    expect(capturesPending(state)).toBe(false)
    const input = turnInput(state)
    expect(input.attachments).toEqual(['att-1'])
    expect(input.annotations.map(a => [a.id, a.attachmentID])).toEqual([['a1', 'att-1'], ['a2', undefined]])
    expect(state.drafts[1].capture).toEqual({ state: 'failed', error: 'no browser' })
  })

  it('refuse a note-less, repeated or one-too-many annotation', () => {
    let state = emptyAnnotations()
    expect(addAnnotation(state, annotationFromSelection(selection, '   ', 'a0')).drafts).toHaveLength(0)
    for (let i = 0; i < MAX_ANNOTATIONS + 2; i++) state = addAnnotation(state, annotationFromSelection(selection, `n${i}`, `a${i}`))
    expect(state.drafts).toHaveLength(MAX_ANNOTATIONS)
    expect(addAnnotation(state, state.drafts[0].annotation)).toBe(state)
  })

  it('edit and remove; an emptied note removes the annotation', () => {
    let state = addAnnotation(emptyAnnotations(), annotationFromSelection(selection, 'one', 'a1'))
    state = updateComment(state, 'a1', 'changed')
    expect(state.drafts[0].annotation.comment).toBe('changed')
    expect(updateComment(state, 'a1', '  ').drafts).toHaveLength(0)
    expect(removeAnnotation(state, 'a1').drafts).toHaveLength(0)
  })

  it('are kept per project between the panes', () => {
    const key = annotationKey('c1', 'shop')
    setProjectAnnotations(key, addAnnotation(emptyAnnotations(), annotationFromSelection(selection, 'one', 'a1')))
    expect(projectAnnotations(key).drafts).toHaveLength(1)
    expect(projectAnnotations(annotationKey('c1', 'other')).drafts).toHaveLength(0)
    setProjectAnnotations(key, emptyAnnotations())
    expect(projectAnnotations(key).drafts).toHaveLength(0)
  })
})

describe('a sent message', () => {
  const sent = annotationFromSelection(selection, 'Make this green', 'a1')

  it('reads its annotations off the message data', () => {
    expect(annotationsOf({ annotations: [{ ...sent, attachmentID: 'att-1' }], attachments: ['att-1'] })).toHaveLength(1)
    expect(annotationsOf({ annotations: [{ id: 'x' }, 'nope'] })).toEqual([])
    expect(annotationsOf(null)).toEqual([])
  })

  it('shows them in the transcript, from the journal and while optimistic', () => {
    const state = emptyState('s1')
    const data = { annotations: [{ ...sent, attachmentID: 'att-1' }], attachments: ['att-1'] }
    applyEvent(state, { sessionID: 's1', seq: 1, type: 'turn.started', data: { turn: { id: 't1', sessionID: 's1', actor: 'alice', status: 'queued', createdAt: 'x' } }, createdAt: 'x', turnID: 't1' })
    const item = { sessionID: 's1', seq: 1, id: 'in-t1', turnID: 't1', type: 'user_message', status: 'completed', content: 'Please fix', data, createdAt: 'x', updatedAt: 'x' }
    applyEvent(state, { sessionID: 's1', seq: 2, type: 'item.completed', data: { item }, createdAt: 'x', turnID: 't1', itemID: 'in-t1' })
    expect(attachmentsOf(item)).toEqual(['att-1'])
    const user = project(state).find(m => m.role === 'user')
    expect(user?.annotations?.[0]).toMatchObject({ id: 'a1', comment: 'Make this green', attachmentID: 'att-1' })

    const optimistic = mergeOptimistic([], [{ id: 'o1', content: 'Please fix', createdAt: 'x', annotations: [sent] }])
    expect(optimistic[0].annotations?.[0].id).toBe('a1')
  })
})
