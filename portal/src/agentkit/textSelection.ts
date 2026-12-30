import { MAX_AGENTKIT_QUOTE_CHARS } from './composer'

export interface SelectionRect {
  left: number
  top: number
  right: number
  bottom: number
  width: number
  height: number
}

const DEFAULT_SOURCE_SELECTOR = '[data-quote-source="assistant"]'
const EXCLUDED_SELECTION_SELECTOR = 'button, input, textarea, select, [contenteditable="true"], .agents-code-copy, .k-ai-code-header, .k-ai-mermaid__header'

export function isMacPlatform(nav?: {
  platform?: string
  userAgent?: string
  userAgentData?: { platform?: string }
}): boolean {
  const target = nav ?? (typeof navigator !== 'undefined' ? navigator as Navigator & { userAgentData?: { platform?: string } } : undefined)
  if (!target) return false
  const platform = (target.userAgentData?.platform || target.platform || target.userAgent || '').toLowerCase()
  return /mac|iphone|ipad|ipod/.test(platform)
}

export function selectionShortcutLabel(key: 'L' | 'E', mac: boolean): string {
  return mac ? `⌘${key}` : `Ctrl+${key}`
}

function elementForNode(node: Node | null): Element | null {
  if (!node) return null
  return node.nodeType === 1 ? (node as Element) : node.parentElement
}

function normalizeRect(rect: { left: number; top: number; right?: number; bottom?: number; width: number; height: number } | null | undefined): SelectionRect | null {
  if (!rect) return null
  const width = Number.isFinite(rect.width) ? rect.width : 0
  const height = Number.isFinite(rect.height) ? rect.height : 0
  if (width <= 0 && height <= 0) return null
  const left = Number.isFinite(rect.left) ? rect.left : 0
  const top = Number.isFinite(rect.top) ? rect.top : 0
  const right = Number.isFinite(rect.right) ? rect.right! : left + width
  const bottom = Number.isFinite(rect.bottom) ? rect.bottom! : top + height
  return { left, top, right, bottom, width, height }
}

function anchorRectFromRange(range: Range): SelectionRect | null {
  if (typeof range.getClientRects === 'function') {
    const list = range.getClientRects()
    for (let i = list.length - 1; i >= 0; i--) {
      const normalized = normalizeRect(list[i])
      if (normalized && normalized.width > 0 && normalized.height > 0) return normalized
    }
  }
  if (typeof range.getBoundingClientRect === 'function') {
    return normalizeRect(range.getBoundingClientRect())
  }
  return null
}

function extractRangeText(selection: Selection, range: Range, sourceEl: Element): string {
  const excluded = typeof sourceEl.querySelectorAll === 'function'
    ? Array.from(sourceEl.querySelectorAll('button, .agents-code-copy, .agents-code-copy-feedback, .k-ai-code-header, .k-ai-mermaid__header'))
    : []
  const intersectsExcluded = typeof range.intersectsNode === 'function'
    && excluded.some((el) => {
      try {
        return range.intersectsNode(el)
      } catch {
        return false
      }
    })
  if (!intersectsExcluded) {
    return selection.toString()
  }
  if (typeof range.cloneContents === 'function') {
    const fragment = range.cloneContents()
    if (fragment && typeof fragment.querySelectorAll === 'function') {
      for (const el of Array.from(fragment.querySelectorAll('button, .agents-code-copy, .agents-code-copy-feedback, .k-ai-code-header, .k-ai-mermaid__header, [aria-hidden="true"]'))) {
        el.parentNode?.removeChild(el)
      }
      return fragment.textContent || ''
    }
  }
  return selection.toString()
}

export function extractSelectedQuoteText(
  selection: Selection | null,
  container: HTMLElement | null,
  sourceSelector = DEFAULT_SOURCE_SELECTOR,
): { text: string; rect: SelectionRect } | null {
  if (!selection || selection.isCollapsed || selection.rangeCount === 0 || !container) return null
  const range = selection.getRangeAt(0)
  const startEl = elementForNode(range.startContainer)
  const endEl = elementForNode(range.endContainer)
  if (!startEl || !endEl) return null
  if (!container.contains(startEl) || !container.contains(endEl)) return null
  if (startEl.closest(EXCLUDED_SELECTION_SELECTOR) || endEl.closest(EXCLUDED_SELECTION_SELECTOR)) return null

  const startSource = startEl.closest(sourceSelector)
  const endSource = endEl.closest(sourceSelector)
  if (!startSource || !endSource || startSource !== endSource) return null

  const rawText = extractRangeText(selection, range, startSource)
  const trimmed = rawText.trim()
  if (!trimmed) return null
  const text = Array.from(trimmed).slice(0, MAX_AGENTKIT_QUOTE_CHARS).join('').trim()
  if (!text) return null

  const rect = anchorRectFromRange(range)
  if (!rect) return null
  return { text, rect }
}

export function computeSelectionMenuPosition(
  anchor: SelectionRect,
  menuSize: { width: number; height: number },
  viewport: { width: number; height: number },
  bounds?: SelectionRect | null,
): { left: number; top: number; visible: boolean } {
  if (bounds) {
    if (
      anchor.bottom < bounds.top
      || anchor.top > bounds.bottom
      || anchor.right < bounds.left
      || anchor.left > bounds.right
    ) {
      return { left: 0, top: 0, visible: false }
    }
  }

  const MARGIN = 10
  const GAP = 8
  const width = Math.max(1, menuSize.width)
  const height = Math.max(1, menuSize.height)
  const centeredLeft = (anchor.left + anchor.right) / 2 - width / 2
  const maxLeft = Math.max(MARGIN, viewport.width - width - MARGIN)
  const left = Math.round(Math.max(MARGIN, Math.min(centeredLeft, maxLeft)))

  const bottomLimit = Math.min(viewport.height, bounds?.bottom ?? viewport.height) - MARGIN
  const belowTop = anchor.bottom + GAP
  const aboveTop = anchor.top - GAP - height

  let top: number
  if (belowTop + height <= bottomLimit) {
    top = belowTop
  } else if (aboveTop >= MARGIN) {
    top = aboveTop
  } else {
    const maxTop = Math.max(MARGIN, viewport.height - height - MARGIN)
    top = Math.max(MARGIN, Math.min(belowTop, maxTop))
  }

  return { left, top: Math.round(top), visible: true }
}

export interface SelectionKeyboardEventLike {
  key: string
  metaKey?: boolean
  ctrlKey?: boolean
  altKey?: boolean
  shiftKey?: boolean
}

export type SelectionMenuShortcutAction = 'dismiss' | 'quote' | 'side-question'

/** Map keydown events to selection toolbar actions only while a selection menu is active. */
export function selectionMenuShortcutAction(
  event: SelectionKeyboardEventLike,
  options: { active: boolean; canQuote: boolean; canSideQuestion: boolean },
): SelectionMenuShortcutAction | null {
  if (!options.active) return null
  if (event.key === 'Escape') return 'dismiss'
  if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return null
  const key = event.key.toLowerCase()
  if (key === 'l' && options.canQuote) return 'quote'
  if (key === 'e' && options.canSideQuestion) return 'side-question'
  return null
}

/** Determine whether a keyup event may have changed the active text selection. */
export function shouldRefreshSelectionOnKeyUp(event: SelectionKeyboardEventLike): boolean {
  if (event.key === 'Escape') return false
  return Boolean(
    event.shiftKey
    || event.key === 'Shift'
    || ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === 'a'),
  )
}
