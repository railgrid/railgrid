// Preview annotations: a person points at an element of the running preview
// (the preview bridge, previewBridge.ts), writes a note, and the annotation
// goes with their next message to the assistant, as v1's did.
//
// v1 carried an annotation as a content part of the turn. v2's turn takes
// `annotations` (the element, the page and the note, kept on the message's
// data) and `attachments`: the picture of the element, which the add-on
// takes in the Studio's browser (annotation-capture) and keeps as an image
// attachment of the person's, is one of the message's attachments, named by
// the annotation's attachmentID. The model is shown the picture and told
// what the element is and what the note asks.
//
// The preview pane and the composer are two panes of the workbench: the
// pending annotations of a project are kept here, between them.

import { reactive } from 'vue'
import type { PreviewBridgeAnnotationSelection, PreviewBridgeAnnotationTarget } from './previewBridge'

export const MAX_ANNOTATIONS = 8
export const MAX_ANNOTATION_COMMENT = 2048

// PreviewAnnotation is one annotation as a turn carries it.
export interface PreviewAnnotation {
  id: string
  comment: string
  documentID: string
  pagePath: string
  viewport: { width: number; height: number }
  target: PreviewBridgeAnnotationTarget
  anchor?: { x: number; y: number }
  // attachmentID is the element's picture, an image attachment of the same
  // message; absent when none was taken.
  attachmentID?: string
}

// The picture's progress: being taken, taken, or not taken (the annotation
// still goes, without it).
export type AnnotationCapture =
  | { state: 'pending' }
  | { state: 'ready'; attachmentID: string }
  | { state: 'failed'; error: string }

// DraftAnnotation is one annotation waiting in the composer.
export interface DraftAnnotation {
  annotation: PreviewAnnotation
  capture: AnnotationCapture
}

export interface AnnotationState {
  drafts: DraftAnnotation[]
}

export function emptyAnnotations(): AnnotationState {
  return { drafts: [] }
}

let serial = 0

// newAnnotationID is an opaque id: no spaces, slashes, ? or #.
export function newAnnotationID(): string {
  const random = typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID().replace(/-/g, '').slice(0, 12)
    : Math.random().toString(36).slice(2, 14)
  serial += 1
  return `ann-${random}${serial}`
}

// pagePathOf is the selection's page as a same-origin path: the bridge
// reports the document's path, which never carries the query or fragment a
// turn refuses.
export function pagePathOf(raw: string): string {
  const path = (raw || '/').split(/[?#]/)[0] || '/'
  if (!path.startsWith('/') || path.startsWith('//')) return '/'
  return path.split('/').some(segment => segment === '..') ? '/' : path
}

// annotationFromSelection is the annotation of the bridge's selection, with
// the person's note.
export function annotationFromSelection(selection: PreviewBridgeAnnotationSelection, comment: string, id = newAnnotationID()): PreviewAnnotation {
  const out: PreviewAnnotation = {
    id,
    comment: comment.trim().slice(0, MAX_ANNOTATION_COMMENT),
    documentID: selection.documentID,
    pagePath: pagePathOf(selection.pagePath),
    viewport: { width: Math.round(selection.viewport.width), height: Math.round(selection.viewport.height) },
    target: { ...selection.target, ...(selection.target.ancestors ? { ancestors: [...selection.target.ancestors] } : {}) },
  }
  if (selection.anchor && selection.target.rect && selection.target.rect.width > 0 && selection.target.rect.height > 0) out.anchor = { ...selection.anchor }
  return out
}

// addAnnotation adds a draft, its picture pending. A full composer refuses.
export function addAnnotation(state: AnnotationState, annotation: PreviewAnnotation): AnnotationState {
  if (!annotation.comment || state.drafts.length >= MAX_ANNOTATIONS) return state
  if (state.drafts.some(draft => draft.annotation.id === annotation.id)) return state
  return { drafts: [...state.drafts, { annotation, capture: { state: 'pending' } }] }
}

// captured records how taking the picture of a draft went.
export function captured(state: AnnotationState, id: string, result: { attachmentID: string } | { error: string }): AnnotationState {
  return {
    drafts: state.drafts.map(draft => {
      if (draft.annotation.id !== id) return draft
      return 'attachmentID' in result
        ? { annotation: { ...draft.annotation, attachmentID: result.attachmentID }, capture: { state: 'ready', attachmentID: result.attachmentID } }
        : { annotation: { ...draft.annotation, attachmentID: undefined }, capture: { state: 'failed', error: result.error } }
    }),
  }
}

export function updateComment(state: AnnotationState, id: string, comment: string): AnnotationState {
  const text = comment.trim().slice(0, MAX_ANNOTATION_COMMENT)
  if (!text) return removeAnnotation(state, id)
  return { drafts: state.drafts.map(draft => draft.annotation.id === id ? { ...draft, annotation: { ...draft.annotation, comment: text } } : draft) }
}

export function removeAnnotation(state: AnnotationState, id: string): AnnotationState {
  return { drafts: state.drafts.filter(draft => draft.annotation.id !== id) }
}

// capturesPending is whether a picture is still being taken.
export function capturesPending(state: AnnotationState): boolean {
  return state.drafts.some(draft => draft.capture.state === 'pending')
}

// turnInput is what the next message carries of the drafts: the
// annotations, and the pictures among its attachments.
export function turnInput(state: AnnotationState): { annotations: PreviewAnnotation[]; attachments: string[] } {
  const annotations = state.drafts.map((draft): PreviewAnnotation => {
    const { attachmentID, ...rest } = draft.annotation
    return draft.capture.state === 'ready' && attachmentID ? { ...rest, attachmentID } : rest
  })
  const attachments = annotations.map(annotation => annotation.attachmentID).filter((id): id is string => !!id)
  return { annotations, attachments }
}

// annotationLabel names the element for a person: its role or tag, its
// accessible name or text, and the page.
export function annotationLabel(annotation: Pick<PreviewAnnotation, 'target' | 'pagePath'>): string {
  const target = annotation.target
  const kind = target.role || target.tag || 'element'
  const name = (target.name || target.text || '').replace(/\s+/g, ' ').trim()
  const short = name.length > 40 ? `${name.slice(0, 39)}…` : name
  return `${kind}${short ? ` “${short}”` : ''} on ${annotation.pagePath || '/'}`
}

// annotationsOf is the annotations a sent message carried: the turn's data
// keeps them under "annotations".
export function annotationsOf(data: unknown): PreviewAnnotation[] {
  if (!data || typeof data !== 'object') return []
  const list = (data as { annotations?: unknown }).annotations
  if (!Array.isArray(list)) return []
  return list.filter((item): item is PreviewAnnotation => {
    if (!item || typeof item !== 'object') return false
    const a = item as Partial<PreviewAnnotation>
    return typeof a.id === 'string' && typeof a.comment === 'string' && typeof a.pagePath === 'string' && !!a.target && typeof a.target === 'object'
  })
}

// The pending annotations of each project (cluster/project), shared by the
// preview pane and the composer.
const store = reactive(new Map<string, AnnotationState>())

export function projectAnnotations(key: string): AnnotationState {
  return store.get(key) ?? emptyAnnotations()
}

export function setProjectAnnotations(key: string, state: AnnotationState): void {
  if (state.drafts.length) store.set(key, state)
  else store.delete(key)
}

export function annotationKey(cluster: string | undefined, project: string): string {
  return `${cluster ?? ''}/${project}`
}
