// The project workspace's conversation / workbench split, v1's arithmetic.

export const SPLIT_MIN_PERCENT = 32
export const SPLIT_MAX_PERCENT = 68
export const SPLIT_DEFAULT_PERCENT = 38
export const CONVERSATION_BASE_MIN_WIDTH = 360

export function splitMinimumPercentForWidth(width: number, minimumWidth = CONVERSATION_BASE_MIN_WIDTH): number {
  if (!Number.isFinite(width) || width <= 0) return SPLIT_MIN_PERCENT
  return Math.min(SPLIT_MAX_PERCENT, Math.max(SPLIT_MIN_PERCENT, (minimumWidth / width) * 100))
}

export function clampSplitPercentForWidth(value: number, width: number, minimumWidth = CONVERSATION_BASE_MIN_WIDTH): number {
  const minimum = splitMinimumPercentForWidth(width, minimumWidth)
  const safeValue = Number.isFinite(value) ? value : SPLIT_DEFAULT_PERCENT
  return Math.min(SPLIT_MAX_PERCENT, Math.max(minimum, safeValue))
}

export function splitPercentFromPointer(clientX: number, rect: { left: number; width: number }, minimumWidth = 0): number | null {
  if (!Number.isFinite(clientX) || !Number.isFinite(rect.left) || !Number.isFinite(rect.width) || rect.width <= 0) return null
  const pct = ((clientX - rect.left) / rect.width) * 100
  const minimumPercent = Number.isFinite(minimumWidth) && minimumWidth > 0
    ? Math.min(SPLIT_MAX_PERCENT, Math.max(SPLIT_MIN_PERCENT, (minimumWidth / rect.width) * 100))
    : SPLIT_MIN_PERCENT
  return Math.min(SPLIT_MAX_PERCENT, Math.max(minimumPercent, pct))
}

export function parseSplitPercent(raw: string | null): number {
  const value = raw === null ? NaN : Number(raw)
  return Number.isFinite(value) ? Math.min(SPLIT_MAX_PERCENT, Math.max(SPLIT_MIN_PERCENT, value)) : SPLIT_DEFAULT_PERCENT
}
