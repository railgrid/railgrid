// Preview annotations in Railgrid V2: a person points at an element of a
// project's running preview (the injected preview bridge, previewBridge.ts),
// writes a note, and the annotation waits in the thread's composer while the
// server takes a cropped PNG picture of the element (annotation-capture).
//
// Pending drafts are scoped per thread (cluster + agent + thread/draftScope)
// so annotations never leak across threads sharing a project and stay in the
// composer when switching workbench tabs.

import { reactive } from 'vue'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { PreviewAnnotation as ThreadPreviewAnnotation } from '@portal/agentkit/thread/types'
import type { PreviewBridgeAnnotationSelection } from './previewBridge'

export const MAX_ANNOTATIONS = 8
export const MAX_ANNOTATION_COMMENT = 2048
export const ANNOTATION_FALLBACK_PROMPT = 'Address my preview annotations.'

export interface PreviewAnnotation extends ThreadPreviewAnnotation {
  projectName: string
}

// Progress of the server-side cropped element screenshot.
export type AnnotationCapture =
  | { state: 'pending' }
  | { state: 'ready'; attachmentID: string; receipt: AgentKitAttachmentReceipt }
  | { state: 'failed'; error: string }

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

// newAnnotationID mints an opaque id with no spaces, slashes, ? or #.
export function newAnnotationID(): string {
  const random = typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID().replace(/-/g, '').slice(0, 12)
    : Math.random().toString(36).slice(2, 14)
  serial += 1
  return `ann-${random}${serial}`
}

// pagePathOf normalizes a selection path to a same-origin path.
export function pagePathOf(raw: string): string {
  const path = (raw || '/').split(/[?#]/)[0] || '/'
  if (!path.startsWith('/') || path.startsWith('//')) return '/'
  return path.split('/').some(segment => segment === '..') ? '/' : path
}

export function annotationFromSelection(
  selection: PreviewBridgeAnnotationSelection,
  comment: string,
  projectName: string,
  id = newAnnotationID(),
): PreviewAnnotation {
  const out: PreviewAnnotation = {
    id,
    projectName: projectName.trim(),
    comment: comment.trim().slice(0, MAX_ANNOTATION_COMMENT),
    documentID: selection.documentID,
    pagePath: pagePathOf(selection.pagePath),
    viewport: { width: Math.round(selection.viewport.width), height: Math.round(selection.viewport.height) },
    target: { ...selection.target, ...(selection.target.ancestors ? { ancestors: [...selection.target.ancestors] } : {}) },
  }
  if (selection.anchor && selection.target.rect && selection.target.rect.width > 0 && selection.target.rect.height > 0) {
    out.anchor = { ...selection.anchor }
  }
  return out
}

export function addAnnotation(state: AnnotationState, annotation: PreviewAnnotation): AnnotationState {
  if (!annotation.comment || state.drafts.length >= MAX_ANNOTATIONS) return state
  if (state.drafts.some(draft => draft.annotation.id === annotation.id)) return state
  return { drafts: [...state.drafts, { annotation, capture: { state: 'pending' } }] }
}

export function captured(
  state: AnnotationState,
  id: string,
  result: { attachmentID: string; receipt: AgentKitAttachmentReceipt } | { error: string },
): AnnotationState {
  return {
    drafts: state.drafts.map(draft => {
      if (draft.annotation.id !== id) return draft
      return 'attachmentID' in result
        ? {
            annotation: { ...draft.annotation, attachmentID: result.attachmentID },
            capture: { state: 'ready', attachmentID: result.attachmentID, receipt: result.receipt },
          }
        : {
            annotation: { ...draft.annotation, attachmentID: undefined },
            capture: { state: 'failed', error: result.error },
          }
    }),
  }
}

export function updateComment(state: AnnotationState, id: string, comment: string): AnnotationState {
  const text = comment.trim().slice(0, MAX_ANNOTATION_COMMENT)
  if (!text) return removeAnnotation(state, id)
  return {
    drafts: state.drafts.map(draft =>
      draft.annotation.id === id ? { ...draft, annotation: { ...draft.annotation, comment: text } } : draft,
    ),
  }
}

export function removeAnnotation(state: AnnotationState, id: string): AnnotationState {
  return { drafts: state.drafts.filter(draft => draft.annotation.id !== id) }
}

export function clearAnnotations(): AnnotationState {
  return emptyAnnotations()
}

export function capturesPending(state: AnnotationState): boolean {
  return state.drafts.some(draft => draft.capture.state === 'pending')
}

export function turnInput(state: AnnotationState): {
  annotations: PreviewAnnotation[]
  attachmentIDs: string[]
  receipts: AgentKitAttachmentReceipt[]
} {
  const annotations: PreviewAnnotation[] = []
  const attachmentIDs: string[] = []
  const receipts: AgentKitAttachmentReceipt[] = []
  const seenAttachments = new Set<string>()
  for (const draft of state.drafts) {
    const { attachmentID, ...rest } = draft.annotation
    if (draft.capture.state === 'ready' && attachmentID) {
      annotations.push({ ...rest, attachmentID })
      if (!seenAttachments.has(attachmentID)) {
        seenAttachments.add(attachmentID)
        attachmentIDs.push(attachmentID)
        receipts.push(draft.capture.receipt)
      }
    } else {
      annotations.push(rest)
    }
  }
  return { annotations, attachmentIDs, receipts }
}

export function annotationLabel(annotation: Pick<ThreadPreviewAnnotation, 'target' | 'pagePath'>): string {
  const target = annotation.target
  const kind = target.role || target.tag || 'element'
  const name = (target.name || target.text || '').replace(/\s+/g, ' ').trim()
  const short = name.length > 40 ? `${name.slice(0, 39)}…` : name
  return `${kind}${short ? ` “${short}”` : ''} on ${annotation.pagePath || '/'}`
}

export function commentCountLabel(count: number): string {
  return count === 1 ? '1 Comment' : `${count} Comments`
}

export function annotationSelectorLabel(annotation: Pick<ThreadPreviewAnnotation, 'target' | 'pagePath'>): string {
  const locator = annotation.target.locator?.trim()
  if (locator) return locator
  return annotationLabel(annotation)
}

export function groupAnnotationsByProject<T extends { projectName?: string }>(
  items: readonly T[],
): Array<{ projectName: string; items: T[] }> {
  const byProject = new Map<string, T[]>()
  for (const item of items) {
    const name = item.projectName?.trim() || 'Preview'
    const bucket = byProject.get(name)
    if (bucket) bucket.push(item)
    else byProject.set(name, [item])
  }
  return Array.from(byProject.entries(), ([projectName, list]) => ({ projectName, items: list }))
}

// Per-thread reactive draft store shared between ProjectPreviewPane and AgentChat.
const store = reactive(new Map<string, AnnotationState>())
const captureControllers = new Map<string, AbortController>()

function captureKey(scope: string, id: string): string {
  return `${scope}\0${id}`
}

export function threadAnnotations(key: string): AnnotationState {
  if (!key) return emptyAnnotations()
  return store.get(key) ?? emptyAnnotations()
}

export function setThreadAnnotations(key: string, state: AnnotationState): void {
  if (!key) return
  if (state.drafts.length) store.set(key, state)
  else store.delete(key)
}

export function hasThreadAnnotation(key: string, id: string): boolean {
  if (!key || !id) return false
  return threadAnnotations(key).drafts.some(draft => draft.annotation.id === id)
}

export function beginAnnotationCapture(scope: string, id: string): AbortController {
  const key = captureKey(scope, id)
  captureControllers.get(key)?.abort()
  const controller = new AbortController()
  captureControllers.set(key, controller)
  return controller
}

export function endAnnotationCapture(scope: string, id: string, controller: AbortController): void {
  const key = captureKey(scope, id)
  if (captureControllers.get(key) === controller) {
    captureControllers.delete(key)
  }
}

export function removeDraftAnnotationAndCleanup(
  key: string,
  id: string,
  onDeleteAttachment?: (attachmentID: string) => void,
): boolean {
  if (!key || !id) return false
  const cKey = captureKey(key, id)
  const controller = captureControllers.get(cKey)
  if (controller) {
    captureControllers.delete(cKey)
    controller.abort()
  }
  const current = threadAnnotations(key)
  const existing = current.drafts.find(draft => draft.annotation.id === id)
  if (!existing) return false
  setThreadAnnotations(key, removeAnnotation(current, id))
  if (existing.capture.state === 'ready') {
    onDeleteAttachment?.(existing.capture.attachmentID)
  }
  return true
}

export function annotationKey(
  cluster: string | undefined,
  agent: string | undefined,
  threadScope: string | undefined,
): string {
  const scope = (threadScope ?? '').trim()
  const owner = (agent ?? '').trim()
  if (!scope || !owner) return ''
  return `${cluster ?? ''}/${owner}/${scope}`
}
