export interface HoverDetailCardRect {
  top: number
  bottom: number
  left: number
  right?: number
}

export interface HoverDetailCardViewport {
  width: number
  height: number
}

export interface HoverDetailCardOptions {
  width?: number
  margin?: number
  gap?: number
  estimatedHeight?: number
  maxHeight?: number
  preferredPlacement?: 'top' | 'bottom'
}

/**
 * Compute fixed viewport coordinates for a floating hover detail card anchored
 * above (or below when space is tight) its trigger element.
 */
export function computeHoverDetailCardStyle(
  anchorRect: HoverDetailCardRect,
  viewport: HoverDetailCardViewport,
  options: HoverDetailCardOptions = {},
): Record<string, string> {
  const width = options.width ?? 340
  const margin = options.margin ?? 10
  const gap = options.gap ?? 8
  const estimatedHeight = options.estimatedHeight ?? 160
  const maxHeight = options.maxHeight ?? 320
  const preferredPlacement = options.preferredPlacement ?? 'top'

  const safeWidth = Math.max(1, viewport.width)
  const safeHeight = Math.max(1, viewport.height)
  const cardWidth = Math.min(width, Math.max(200, safeWidth - margin * 2))
  const left = Math.max(margin, Math.min(anchorRect.left, safeWidth - cardWidth - margin))

  const roomAbove = anchorRect.top - margin
  const roomBelow = safeHeight - anchorRect.bottom - margin
  const placeAbove = preferredPlacement === 'top'
    ? roomAbove >= estimatedHeight + gap || roomAbove >= roomBelow
    : roomBelow < estimatedHeight + gap && roomAbove > roomBelow
  const availableHeight = (placeAbove ? roomAbove : roomBelow) - gap
  const boundedMaxHeight = Math.max(48, Math.min(maxHeight, Math.floor(availableHeight)))

  if (placeAbove) {
    const bottom = Math.max(margin, safeHeight - anchorRect.top + gap)
    return {
      left: `${Math.round(left)}px`,
      bottom: `${Math.round(bottom)}px`,
      width: `${Math.round(cardWidth)}px`,
      maxWidth: `calc(100vw - ${margin * 2}px)`,
      maxHeight: `${boundedMaxHeight}px`,
    }
  }

  const top = Math.max(margin, Math.min(anchorRect.bottom + gap, safeHeight - margin - 48))
  return {
    left: `${Math.round(left)}px`,
    top: `${Math.round(top)}px`,
    width: `${Math.round(cardWidth)}px`,
    maxWidth: `calc(100vw - ${margin * 2}px)`,
    maxHeight: `${boundedMaxHeight}px`,
  }
}

const MAX_HOVER_TABLE_ROWS = 25
const MAX_HOVER_TABLE_COLS = 12

/**
 * Parse tab-separated preview text (such as spreadsheet range selections)
 * into a bounded rectangular matrix of cells for display in AIHoverDetailCard.
 * Returns null for ordinary prose, indented code, or single-column text.
 */
export function parseHoverDetailTable(text: string): string[][] | null {
  if (!text || !text.includes('\t')) return null
  const lines = text.split(/\r?\n/).filter((line) => line.length > 0)
  if (!lines.length) return null
  const isTabularLine = (line: string) => line.includes('\t') && !/^\t+[^\t]*$/.test(line)
  if (lines.length === 1) {
    if (!isTabularLine(lines[0])) return null
  } else if (lines.filter(isTabularLine).length < Math.ceil(lines.length / 2)) {
    return null
  }
  const parsed = lines.slice(0, MAX_HOVER_TABLE_ROWS).map((line) => line.split('\t').slice(0, MAX_HOVER_TABLE_COLS))
  let maxCols = 0
  for (const row of parsed) {
    if (row.length > maxCols) maxCols = row.length
  }
  if (maxCols < 2) return null
  return parsed.map((row) => {
    if (row.length >= maxCols) return row
    return [...row, ...Array<string>(maxCols - row.length).fill('')]
  })
}
