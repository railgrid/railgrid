// Shared types and URL display helpers for PortalKit's standardized Share
// surfaces (ShareDialog and aligned ThreadVisibilityControl popover).

export type ShareIconName = 'lock' | 'globe' | 'users'
export type ShareTagTone = 'success' | 'warning' | 'accent'
export type ShareNoticeTone = 'info' | 'warning' | 'danger'

export interface ShareDialogLink {
  id: string
  label: string
  url: string
  tag?: string
  tagTone?: ShareTagTone
  subtext?: string
  openable?: boolean
  copyDisabled?: boolean
  resettable?: boolean
  resetLabel?: string
  resetConfirmMessage?: string
  resetConfirmLabel?: string
}

export interface ShareAccessSummary {
  title: string
  description: string
  icon?: ShareIconName
}

export interface ShareAccessConfirm {
  message: string
  extra?: string
  confirmLabel: string
  cancelLabel?: string
}

export interface ShareAccessOption {
  value: string
  title: string
  description: string
  icon?: ShareIconName
  confirm?: ShareAccessConfirm
}

export interface ShareNotice {
  tone: ShareNoticeTone
  message: string
}

export interface ShareFooterStatus {
  text: string
  icon?: ShareIconName
  tone?: 'default' | 'warning'
  tag?: string
  tagTone?: ShareTagTone
}

/**
 * Middle-truncates a URL for compact input display so the trailing slug,
 * document UID, or query parameter remains visible while preserving the full
 * URL in title/aria-label/clipboard output.
 */
export function middleTruncateUrl(url: string, maxLen = 34): string {
  const value = String(url ?? '')
  if (value.length <= maxLen) return value
  const keepEnd = Math.min(24, Math.max(12, Math.floor(maxLen * 0.6)))
  const keepStart = Math.max(6, maxLen - keepEnd - 1)
  return `${value.slice(0, keepStart)}…${value.slice(-keepEnd)}`
}
